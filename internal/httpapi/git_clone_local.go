package httpapi

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/git"
)

// cappedBuffer keeps at most limit bytes; a hostile git server must
// not OOM the panel with clone progress/error output.
type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.limit - c.buf.Len(); room > 0 {
		if len(p) > room {
			c.buf.Write(p[:room])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

// runLocalGitClone clones on the control plane. The remote and branch are
// validated first so a repository value cannot be a git option or ext:: helper.
//
// The subprocess gets a scrubbed environment: the panel process env
// holds the master key, database URL and updater token, and git (plus
// any transport/credential helper it invokes for a tenant-supplied
// remote) must never inherit them. Only PATH/HOME basics and the
// caller's explicit extraEnv (deploy-key GIT_SSH_COMMAND) pass.
func runLocalGitClone(ctx context.Context, branch, repo, dest string, extraEnv []string) ([]byte, error) {
	if err := git.ValidateRemote(repo); err != nil {
		return nil, err
	}
	if err := git.ValidateRef(branch); err != nil {
		return nil, err
	}
	args := []string{
		"-c", "protocol.file.allow=never",
		"-c", "protocol.ext.allow=never",
		"-c", "credential.helper=",
		"-c", "core.fsmonitor=",
		"clone", "--depth", "1", "--no-tags",
	}
	if branch != "" {
		args = append(args, "--branch", branch)
	}
	args = append(args, "--", repo, dest)
	// Bound the clone: a huge/slow repository must not pin the
	// request (and fill the panel disk) indefinitely.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.TempDir(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ASKPASS=/bin/true",
	}
	hasSSH := false
	for _, e := range extraEnv {
		if strings.HasPrefix(e, "GIT_SSH_COMMAND=") || strings.HasPrefix(e, "GIT_SSH=") {
			hasSSH = true
		}
	}
	if !hasSSH {
		// No deploy key: never offer the panel's own SSH keys/config
		// to a tenant-supplied git@ remote.
		env = append(env, "GIT_SSH_COMMAND=ssh -F /dev/null -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new")
	}
	cmd.Env = append(env, extraEnv...)
	out := &cappedBuffer{limit: 256 << 10}
	cmd.Stdout = out
	cmd.Stderr = out
	err := cmd.Run()
	return out.buf.Bytes(), err
}
