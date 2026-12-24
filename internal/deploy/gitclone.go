package deploy

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/dockfin/dockfin/internal/git"
	"github.com/dockfin/dockfin/internal/git/githubapp"
	"github.com/dockfin/dockfin/internal/redact"
	"github.com/dockfin/dockfin/internal/sshx"
	"golang.org/x/crypto/ssh"
)

func (p *Pipeline) cloneURL(ctx context.Context, req Request) (string, error) {
	repo := req.App.GitRepository
	// Deploy key takes precedence (Coolify deploymentType).
	if req.App.PrivateKeyID != nil {
		return repo, nil
	}
	if req.App.GitSourceID == nil || p.Store == nil {
		return normalizeHTTPSRepo(repo, ""), nil
	}
	sec, err := p.Store.GetGitSourceSecrets(ctx, req.TeamID, *req.App.GitSourceID)
	if err != nil {
		return "", fmt.Errorf("git source: %w", err)
	}
	if sec.InstallationID == "" {
		return normalizeHTTPSRepo(repo, sec.HTMLURL), nil
	}
	plain, err := p.Store.Box.DecryptString(sec.PrivateKeyEnc)
	if err != nil {
		return "", fmt.Errorf("decrypt git source key: %w", err)
	}
	app := githubapp.App{
		AppID:         sec.AppID,
		ClientID:      sec.ClientID,
		PrivateKeyPEM: plain,
		HTMLURL:       sec.HTMLURL,
		APIURL:        sec.APIURL,
		Name:          sec.Name,
	}
	repo = normalizeHTTPSRepo(repo, sec.HTMLURL)
	if err := repoHostMatchesSource(repo, sec.HTMLURL); err != nil {
		return "", err
	}
	tok, err := app.InstallationToken(sec.InstallationID)
	if err != nil {
		return "", fmt.Errorf("github installation token: %w", err)
	}
	return githubapp.CloneURL(repo, tok), nil
}

func normalizeHTTPSRepo(repo, htmlURL string) string {
	repo = strings.TrimSpace(repo)
	if strings.HasPrefix(repo, "http://") || strings.HasPrefix(repo, "https://") ||
		strings.HasPrefix(repo, "git@") || strings.HasPrefix(repo, "ssh://") ||
		strings.Contains(repo, "@") {
		return repo
	}
	base := strings.TrimRight(htmlURL, "/")
	if base == "" {
		base = "https://github.com"
	}
	repo = strings.TrimPrefix(repo, "/")
	repo = strings.TrimSuffix(repo, ".git")
	return base + "/" + repo + ".git"
}

// repoHostMatchesSource refuses to embed a GitHub App installation token
// into a clone URL for any host other than the git source's own host
// (mirrors compose-detect). Without this, a member could point
// git_repository at an attacker server and receive the token in the
// clone request. Plain http is allowed only when the source itself is
// configured over http (self-hosted GHES), never as a downgrade.
func repoHostMatchesSource(repo, htmlURL string) error {
	u, err := url.Parse(strings.TrimSpace(repo))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("git repository must be an https URL on the git source host")
	}
	want, wantScheme := "github.com", "https"
	if hu, err := url.Parse(strings.TrimSpace(htmlURL)); err == nil && hu.Host != "" {
		want = hu.Host
		if hu.Scheme != "" {
			wantScheme = hu.Scheme
		}
	}
	if u.Scheme != wantScheme {
		return fmt.Errorf("git repository scheme %q does not match the git source scheme %q", u.Scheme, wantScheme)
	}
	if !strings.EqualFold(u.Host, want) {
		return fmt.Errorf("git repository host %q does not match the git source host %q", u.Host, want)
	}
	return nil
}

func (p *Pipeline) gitClone(ctx context.Context, client *ssh.Client, req Request, destDir string) error {
	branch := req.GitBranch
	if branch == "" {
		branch = req.App.GitBranch
	}
	if branch == "" {
		branch = "main"
	}
	commit := strings.TrimSpace(req.CommitSHA)
	if commit == "HEAD" {
		commit = ""
	}
	p.log("fetch", "Cloning repository")
	preserve := req.App != nil && req.App.IsPreserveRepositoryEnabled
	hasGit := false
	if preserve {
		if _, _, err := sshx.RunArgs(client, "test", "-d", destDir+"/.git"); err == nil {
			hasGit = true
		}
	}
	if !hasGit {
		if _, errOut, err := sshx.RunArgs(client, "rm", "-rf", destDir); err != nil {
			return fmt.Errorf("clear workdir: %v %s", err, strings.TrimSpace(errOut))
		}
	} else {
		p.log("fetch", "Preserving existing repository — fetch + checkout")
	}

	runCheckoutExisting := func(extraEnv []string, repo string) error {
		if repo != "" {
			// Refresh origin: the stored URL may carry an expired token.
			_, _, _ = sshx.RunArgs(client, "git", "-C", destDir, "remote", "set-url", "origin", repo)
		}
		if err := git.ValidateRef(branch); err != nil {
			return err
		}
		args := append([]string{}, extraEnv...)
		args = append(args, "git", "-c", "protocol.file.allow=never", "-c", "protocol.ext.allow=never", "-C", destDir, "fetch", "origin", "--", branch)
		_, errOut, err := sshx.RunArgs(client, args...)
		if err != nil {
			return fmt.Errorf("git fetch: %s", redact.Join(err.Error(), errOut))
		}
		target := branch
		if commit != "" {
			if err := git.ValidateRef(commit); err != nil {
				return err
			}
			target = commit
			_, errOut, err = sshx.RunArgs(client, append(extraEnv, "git", "-c", "protocol.file.allow=never", "-c", "protocol.ext.allow=never", "-C", destDir, "fetch", "origin", "--", commit)...)
			if err != nil {
				return fmt.Errorf("git fetch commit: %s", redact.Join(err.Error(), errOut))
			}
		}
		// NB: "checkout -f -- <branch>" treats the branch as a pathspec and
		// always fails; ValidateRef above rejects leading-dash refs.
		_, errOut, err = sshx.RunArgs(client, append(extraEnv, "git", "-C", destDir, "checkout", "-f", target)...)
		if err != nil {
			return fmt.Errorf("git checkout: %s", redact.Join(err.Error(), errOut))
		}
		if req.App.IsGitSubmodulesEnabled {
			// Submodule URLs come from the repo: ssh submodules must not
			// silently use the host's own ~/.ssh keys. Only a deploy-key
			// clone (extraEnv carries GIT_SSH_COMMAND) may use ssh.
			subArgs := append([]string{}, extraEnv...)
			subArgs = append(subArgs, "git", "-c", "protocol.file.allow=never", "-c", "protocol.ext.allow=never")
			if !hasGitSSHCommand(extraEnv) {
				subArgs = append(subArgs, "-c", "protocol.ssh.allow=never")
			}
			subArgs = append(subArgs, "-C", destDir, "submodule", "update", "--init", "--recursive")
			_, errOut, err = sshx.RunArgs(client, subArgs...)
			if err != nil {
				return fmt.Errorf("git submodule: %s", redact.Join(err.Error(), errOut))
			}
		}
		return nil
	}

	runClone := func(extraEnv []string, repo string) error {
		if err := git.ValidateRemote(repo); err != nil {
			return err
		}
		if err := git.ValidateRef(branch); err != nil {
			return err
		}
		if hasGit {
			if err := runCheckoutExisting(extraEnv, repo); err != nil {
				return err
			}
			scrubRemoteCredentials(client, destDir, repo)
			return nil
		}
		args := append([]string{}, extraEnv...)
		args = append(args, "git", "-c", "protocol.file.allow=never", "-c", "protocol.ext.allow=never", "clone", "--branch", branch)
		shallow := req.App == nil || req.App.IsGitShallowCloneEnabled
		if shallow {
			args = append(args, "--depth", "1")
		}
		args = append(args, "--", repo, destDir)
		_, errOut, err := sshx.RunArgs(client, args...)
		if err != nil {
			return fmt.Errorf("git clone: %s", redact.Join(err.Error(), errOut))
		}
		if commit != "" {
			p.log("fetch", "Checking out commit "+commit)
			fetchArgs := append([]string{}, extraEnv...)
			fetchArgs = append(fetchArgs, "git", "-c", "protocol.file.allow=never", "-c", "protocol.ext.allow=never", "-C", destDir, "fetch")
			if shallow {
				fetchArgs = append(fetchArgs, "--depth", "1")
			}
			if err := git.ValidateRef(commit); err != nil {
				return err
			}
			fetchArgs = append(fetchArgs, "origin", "--", commit)
			_, errOut, err = sshx.RunArgs(client, fetchArgs...)
			if err != nil {
				// Fall back to unshallow fetch of the SHA (some remotes reject shallow fetch by SHA).
				_, errOut2, err2 := sshx.RunArgs(client, append(extraEnv, "git", "-c", "protocol.file.allow=never", "-c", "protocol.ext.allow=never", "-C", destDir, "fetch", "origin", "--", commit)...)
				if err2 != nil {
					return fmt.Errorf("git fetch commit: %s", redact.Join(err.Error(), errOut, err2.Error(), errOut2))
				}
			}
			_, errOut, err = sshx.RunArgs(client, append(extraEnv, "git", "-C", destDir, "checkout", "-f", commit)...)
			if err != nil {
				return fmt.Errorf("git checkout: %s", redact.Join(err.Error(), errOut))
			}
		}
		scrubRemoteCredentials(client, destDir, repo)
		if req.App.IsGitSubmodulesEnabled {
			p.log("fetch", "Updating git submodules")
			subArgs := append([]string{}, extraEnv...)
			subArgs = append(subArgs, "git", "-c", "protocol.file.allow=never", "-c", "protocol.ext.allow=never")
			if !hasGitSSHCommand(extraEnv) {
				subArgs = append(subArgs, "-c", "protocol.ssh.allow=never")
			}
			subArgs = append(subArgs, "-C", destDir, "submodule", "update", "--init", "--recursive")
			_, errOut, err = sshx.RunArgs(client, subArgs...)
			if err != nil {
				return fmt.Errorf("git submodule: %s", redact.Join(err.Error(), errOut))
			}
		}
		return nil
	}

	// Private deploy key path (SSH).
	if req.App.PrivateKeyID != nil && p.Store != nil {
		enc, err := p.Store.GetPrivateKeyMaterial(ctx, req.TeamID, *req.App.PrivateKeyID)
		if err != nil {
			return fmt.Errorf("deploy key: %w", err)
		}
		plain, err := p.Store.Box.DecryptString(enc)
		if err != nil {
			return fmt.Errorf("decrypt deploy key: %w", err)
		}
		// Unpredictable private dir: a fixed /tmp path can be pre-planted as
		// a symlink (overwrite another file) and races concurrent deploys
		// sharing the key. The key itself goes over stdin, not argv.
		dirOut, errOut, err := sshx.RunArgs(client, "mktemp", "-d", "/tmp/dockfin-deploy.XXXXXX")
		keyDir := strings.TrimSpace(dirOut)
		if err != nil || !strings.HasPrefix(keyDir, "/tmp/dockfin-deploy.") {
			return fmt.Errorf("create deploy key dir: %v %s", err, strings.TrimSpace(errOut))
		}
		defer func() { _, _, _ = sshx.RunArgs(client, "rm", "-rf", keyDir) }()
		keyPath := keyDir + "/key"
		if err := sshx.WriteFilePrivate(client, keyPath, []byte(plain)); err != nil {
			return fmt.Errorf("write deploy key: %w", err)
		}
		if _, errOut, err := sshx.RunArgs(client, "chmod", "600", keyPath); err != nil {
			return fmt.Errorf("chmod deploy key: %v %s", err, strings.TrimSpace(errOut))
		}

		user := "git"
		htmlURL := ""
		if req.App.GitSourceID != nil {
			if sec, err := p.Store.GetGitSourceSecrets(ctx, req.TeamID, *req.App.GitSourceID); err == nil {
				if sec.CustomUser != "" {
					user = sec.CustomUser
				}
				htmlURL = sec.HTMLURL
			}
		}
		if !git.ValidSSHUser(user) {
			return fmt.Errorf("invalid git ssh user")
		}
		repo := githubapp.ToSSHURL(normalizeHTTPSRepo(req.App.GitRepository, htmlURL), user)
		_, _, _ = sshx.RunArgs(client, "mkdir", "-p", "/data/dockfin/.ssh")
		_, _, _ = sshx.RunArgs(client, "chmod", "700", "/data/dockfin/.ssh")
		sshCmd := "ssh -i " + sshx.Quote(keyPath) + " -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=" + sshx.Quote("/data/dockfin/.ssh/known_hosts")
		if err := runClone([]string{"env", "GIT_SSH_COMMAND=" + sshCmd}, repo); err != nil {
			return fmt.Errorf("git clone (deploy key): %w", err)
		}
		return p.gitLFSPull(client, req, destDir)
	}

	repo, err := p.cloneURL(ctx, req)
	if err != nil {
		return err
	}
	// A token embedded in the clone URL would ride in git's argv (visible
	// via ps to every host user) and land in .git/config. Move it into a
	// 0600 askpass helper in a private temp dir instead.
	cleanRepo, credEnv, cleanup, err := prepareGitCredential(client, repo)
	if err != nil {
		return err
	}
	defer cleanup()
	if err := runClone(credEnv, cleanRepo); err != nil {
		return err
	}
	return p.gitLFSPull(client, req, destDir)
}

// gitAskpassScript binds the credential to the exact scheme+host it
// was issued for: the same askpass env is inherited by submodule
// clones, and a malicious HTTPS submodule server prompting for
// credentials must not receive this token. Git prompts look like
// "Password for 'https://user@host':".
func gitAskpassScript(scheme, host, user, tokenPath string) string {
	return "#!/bin/sh\n" +
		"scheme=" + shellSingleQuote(scheme) + "\n" +
		"host=" + shellSingleQuote(host) + "\n" +
		"case \"$1\" in\n" +
		"*\"$scheme://$host'\"*|*\"$scheme://\"*\"@$host'\"*) ;;\n" +
		"*) exit 1 ;;\n" +
		"esac\n" +
		"case \"$1\" in\nUsername*) printf '%s' " + shellSingleQuote(user) + " ;;\n*) cat " + shellSingleQuote(tokenPath) + " ;;\nesac\n"
}

// prepareGitCredential strips a password/token from an http(s) clone URL
// and returns env args pointing git at an askpass script that reads the
// secret from a private file. URLs without a password pass through.
func prepareGitCredential(client *ssh.Client, repo string) (string, []string, func(), error) {
	noop := func() {}
	u, err := url.Parse(repo)
	if err != nil || u.User == nil {
		return repo, nil, noop, nil
	}
	pass, hasPass := u.User.Password()
	if !hasPass || pass == "" {
		return repo, nil, noop, nil
	}
	user := u.User.Username()
	u.User = url.User(user)
	clean := u.String()
	dirOut, errOut, err := sshx.RunArgs(client, "mktemp", "-d", "/tmp/dockfin-gitcred.XXXXXX")
	dir := strings.TrimSpace(dirOut)
	if err != nil || !strings.HasPrefix(dir, "/tmp/dockfin-gitcred.") {
		return "", nil, noop, fmt.Errorf("create git credential dir: %v %s", err, strings.TrimSpace(errOut))
	}
	cleanup := func() { _, _, _ = sshx.RunArgs(client, "rm", "-rf", dir) }
	tokenPath := dir + "/token"
	if err := sshx.WriteFilePrivate(client, tokenPath, []byte(pass)); err != nil {
		cleanup()
		return "", nil, noop, err
	}
	script := gitAskpassScript(u.Scheme, u.Host, user, tokenPath)
	scriptPath := dir + "/askpass.sh"
	if err := sshx.WriteFilePrivate(client, scriptPath, []byte(script)); err != nil {
		cleanup()
		return "", nil, noop, err
	}
	if _, errOut, err := sshx.RunArgs(client, "chmod", "700", scriptPath); err != nil {
		cleanup()
		return "", nil, noop, fmt.Errorf("chmod askpass: %v %s", err, strings.TrimSpace(errOut))
	}
	env := []string{"env", "GIT_ASKPASS=" + scriptPath, "GIT_TERMINAL_PROMPT=0"}
	return clean, env, cleanup, nil
}

func (p *Pipeline) gitLFSPull(client *ssh.Client, req Request, destDir string) error {
	if req.App == nil || !req.App.IsGitLFSEnabled {
		return nil
	}
	p.log("fetch", "git lfs pull")
	if _, errOut, err := sshx.RunArgs(client, "git", "-C", destDir, "lfs", "install", "--local"); err != nil {
		p.log("fetch", "Warning: git lfs install failed: "+redact.Join(err.Error(), errOut))
		return nil
	}
	if _, errOut, err := sshx.RunArgs(client, "git", "-C", destDir, "lfs", "pull"); err != nil {
		p.log("fetch", "Warning: git lfs pull failed: "+redact.Join(err.Error(), errOut))
	}
	return nil
}

// scrubRemoteCredentials rewrites origin without embedded credentials so an
// installation token is not left in .git/config on the server (readable by
// anything that can read the app workdir) after the clone finishes.
func scrubRemoteCredentials(client *ssh.Client, destDir, repo string) {
	clean := stripURLCredentials(repo)
	if clean == "" || clean == repo {
		return
	}
	_, _, _ = sshx.RunArgs(client, "git", "-C", destDir, "remote", "set-url", "origin", clean)
}

func stripURLCredentials(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = nil
	return u.String()
}

func hasGitSSHCommand(env []string) bool {
	for _, e := range env {
		if strings.HasPrefix(e, "GIT_SSH_COMMAND=") {
			return true
		}
	}
	return false
}
