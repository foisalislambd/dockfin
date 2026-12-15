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
		return repo, nil
	}
	sec, err := p.Store.GetGitSourceSecrets(ctx, req.TeamID, *req.App.GitSourceID)
	if err != nil {
		return "", fmt.Errorf("git source: %w", err)
	}
	if sec.InstallationID == "" {
		return repo, nil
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
	tok, err := app.InstallationToken(sec.InstallationID)
	if err != nil {
		return "", fmt.Errorf("github installation token: %w", err)
	}
	repo = normalizeHTTPSRepo(repo, sec.HTMLURL)
	return githubapp.CloneURL(repo, tok), nil
}

func normalizeHTTPSRepo(repo, htmlURL string) string {
	repo = strings.TrimSpace(repo)
	if strings.HasPrefix(repo, "http://") || strings.HasPrefix(repo, "https://") || strings.HasPrefix(repo, "git@") {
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
			_, errOut, err = sshx.RunArgs(client, append(extraEnv, "git", "-c", "protocol.file.allow=never", "-c", "protocol.ext.allow=never", "-C", destDir, "submodule", "update", "--init", "--recursive")...)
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
			fetchArgs := []string{"git", "-C", destDir, "fetch"}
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
				_, errOut2, err2 := sshx.RunArgs(client, "git", "-c", "protocol.file.allow=never", "-c", "protocol.ext.allow=never", "-C", destDir, "fetch", "origin", "--", commit)
				if err2 != nil {
					return fmt.Errorf("git fetch commit: %s", redact.Join(err.Error(), errOut, err2.Error(), errOut2))
				}
			}
			_, errOut, err = sshx.RunArgs(client, "git", "-C", destDir, "checkout", "-f", commit)
			if err != nil {
				return fmt.Errorf("git checkout: %s", redact.Join(err.Error(), errOut))
			}
		}
		scrubRemoteCredentials(client, destDir, repo)
		if req.App.IsGitSubmodulesEnabled {
			p.log("fetch", "Updating git submodules")
			_, errOut, err = sshx.RunArgs(client, "git", "-c", "protocol.file.allow=never", "-c", "protocol.ext.allow=never", "-C", destDir, "submodule", "update", "--init", "--recursive")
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
		if err := sshx.WriteFile(client, keyPath, []byte(plain)); err != nil {
			return fmt.Errorf("write deploy key: %w", err)
		}
		if _, errOut, err := sshx.RunArgs(client, "chmod", "600", keyPath); err != nil {
			return fmt.Errorf("chmod deploy key: %v %s", err, strings.TrimSpace(errOut))
		}

		user := "git"
		if req.App.GitSourceID != nil {
			if sec, err := p.Store.GetGitSourceSecrets(ctx, req.TeamID, *req.App.GitSourceID); err == nil && sec.CustomUser != "" {
				user = sec.CustomUser
			}
		}
		if !git.ValidSSHUser(user) {
			return fmt.Errorf("invalid git ssh user")
		}
		repo := githubapp.ToSSHURL(req.App.GitRepository, user)
		_, _, _ = sshx.RunArgs(client, "mkdir", "-p", "/data/dockfin/.ssh")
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
	if err := runClone(nil, repo); err != nil {
		return err
	}
	return p.gitLFSPull(client, req, destDir)
}

func (p *Pipeline) gitLFSPull(client *ssh.Client, req Request, destDir string) error {
	if req.App == nil || !req.App.IsGitLFSEnabled {
		return nil
	}
	p.log("fetch", "git lfs pull")
	if _, errOut, err := sshx.RunArgs(client, "git", "-C", destDir, "lfs", "install"); err != nil {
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
