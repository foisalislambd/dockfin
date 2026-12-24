package sshx

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"strings"

	"golang.org/x/crypto/ssh"
)

// ValidRemotePath reports whether p is a safe absolute path for remote file writes.
func ValidRemotePath(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" || !strings.HasPrefix(p, "/") {
		return false
	}
	if strings.Contains(p, "\x00") || strings.ContainsAny(p, "\n\r") {
		return false
	}
	if strings.Contains(p, "..") {
		return false
	}
	cleaned := path.Clean(p)
	if cleaned != p {
		return false
	}
	for _, r := range p {
		if r > 127 {
			return false
		}
	}
	return true
}

// WriteFile writes data to an absolute remote path without shell heredocs.
// Content is base64-encoded on stdin so large payloads do not hit ARG_MAX
// (the previous printf-in-command form broke multi‑MB backup imports).
// The mode of an existing file is preserved; a new file gets the remote
// umask default. Use WriteFilePrivate for anything secret-bearing.
func WriteFile(client *ssh.Client, remotePath string, data []byte) error {
	return writeFile(client, remotePath, data, "")
}

// WriteFilePrivate is WriteFile with mode 0600 enforced from creation:
// the temp file is created under umask 077 and chmodded before the rename,
// so secret content is never world-readable, not even briefly between a
// default-mode write and a follow-up chmod by the caller.
func WriteFilePrivate(client *ssh.Client, remotePath string, data []byte) error {
	return writeFile(client, remotePath, data, "600")
}

func writeFile(client *ssh.Client, remotePath string, data []byte, forceMode string) error {
	if client == nil {
		return fmt.Errorf("nil ssh client")
	}
	if !ValidRemotePath(remotePath) {
		return fmt.Errorf("invalid remote path")
	}
	session, err := client.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()

	stdin, err := session.StdinPipe()
	if err != nil {
		return err
	}
	var errBuf strings.Builder
	session.Stderr = &errBuf

	// Write to a temp file in the same directory and rename over the target:
	// readers (Traefik file provider) never see a partial file, a pre-planted
	// symlink at remotePath is replaced instead of followed, and a failed
	// write leaves the previous file intact. Mode of an existing file is kept.
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmpPath := remotePath + ".dockfin-tmp-" + hex.EncodeToString(suffix[:])
	var cmd string
	if forceMode != "" {
		// umask 077 so the temp file is 0600 from the first byte, then an
		// explicit chmod before rename (a pre-existing wider mode on the
		// target must not be inherited by secret content).
		cmd = fmt.Sprintf("umask 077; base64 -d > %s && chmod %s %s && mv -f %s %s",
			shellQuote(tmpPath), forceMode, shellQuote(tmpPath),
			shellQuote(tmpPath), shellQuote(remotePath))
	} else {
		cmd = fmt.Sprintf("base64 -d > %s && { chmod --reference=%s %s 2>/dev/null || true; } && mv -f %s %s",
			shellQuote(tmpPath), shellQuote(remotePath), shellQuote(tmpPath),
			shellQuote(tmpPath), shellQuote(remotePath))
	}
	if err := session.Start(cmd); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("write remote file: %v", err)
	}
	cleanup := func() {
		_, _, _ = RunArgs(client, "rm", "-f", tmpPath)
	}
	enc := base64.NewEncoder(base64.StdEncoding, stdin)
	if _, err := enc.Write(data); err != nil {
		_ = stdin.Close()
		_ = session.Wait()
		cleanup()
		return fmt.Errorf("write remote file: %v %s", err, errBuf.String())
	}
	if err := enc.Close(); err != nil {
		_ = stdin.Close()
		_ = session.Wait()
		cleanup()
		return fmt.Errorf("write remote file: %v %s", err, errBuf.String())
	}
	if err := stdin.Close(); err != nil {
		_ = session.Wait()
		cleanup()
		return fmt.Errorf("write remote file: %v %s", err, errBuf.String())
	}
	if err := session.Wait(); err != nil {
		cleanup()
		return fmt.Errorf("write remote file: %v %s", err, errBuf.String())
	}
	return nil
}

// WriteFileStreamPrivate streams r to a remote path (0600, temp file +
// rename, parent dir created) in bounded memory and returns the byte
// count. It refuses to write more than maxBytes (when > 0): the remote
// temp file is removed and an error returned, so an oversized upload
// never lands as a partial file at the target path. Unlike WriteFile
// there is no base64 inflation.
func WriteFileStreamPrivate(client *ssh.Client, remotePath string, r io.Reader, maxBytes int64) (int64, error) {
	if client == nil {
		return 0, fmt.Errorf("nil ssh client")
	}
	if !ValidRemotePath(remotePath) {
		return 0, fmt.Errorf("invalid remote path")
	}
	session, err := client.NewSession()
	if err != nil {
		return 0, err
	}
	defer session.Close()
	stdin, err := session.StdinPipe()
	if err != nil {
		return 0, err
	}
	var errBuf strings.Builder
	session.Stderr = &errBuf
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return 0, err
	}
	tmpPath := remotePath + ".dockfin-tmp-" + hex.EncodeToString(suffix[:])
	dir := path.Dir(remotePath)
	cmd := fmt.Sprintf("umask 077; mkdir -p %s && cat > %s && chmod 600 %s && mv -f %s %s",
		shellQuote(dir), shellQuote(tmpPath), shellQuote(tmpPath),
		shellQuote(tmpPath), shellQuote(remotePath))
	if err := session.Start(cmd); err != nil {
		_ = stdin.Close()
		return 0, fmt.Errorf("write remote file: %v", err)
	}
	cleanup := func() { _, _, _ = RunArgs(client, "rm", "-f", tmpPath) }
	var src io.Reader = r
	if maxBytes > 0 {
		src = io.LimitReader(r, maxBytes+1)
	}
	written, copyErr := io.Copy(stdin, src)
	_ = stdin.Close()
	waitErr := session.Wait()
	if maxBytes > 0 && written > maxBytes {
		// The rename may already have happened; remove the target too
		// rather than keep an oversized file the caller rejected.
		cleanup()
		_, _, _ = RunArgs(client, "rm", "-f", remotePath)
		return written, fmt.Errorf("file too large (max %d bytes)", maxBytes)
	}
	if copyErr != nil {
		cleanup()
		return written, fmt.Errorf("write remote file: %v %s", copyErr, errBuf.String())
	}
	if waitErr != nil {
		cleanup()
		return written, fmt.Errorf("write remote file: %v %s", waitErr, errBuf.String())
	}
	return written, nil
}
