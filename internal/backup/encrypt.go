package backup

// Backup encryption at rest.
//
// Threat model: a backup file on a target host, in the panel data dir,
// or in an S3 bucket must not reveal tenant data to whoever reads the
// storage. The master key never leaves the control plane: dumps are
// created on the target host as before, then streamed over the existing
// SSH connection through the control plane, encrypted chunk-wise
// (crypto.Box.EncryptStream, bounded memory), and streamed back,
// replacing the plaintext file. Restores decrypt to a short-lived
// 0600 temp file on the target host and delete it afterwards; the
// restore itself only starts after the whole backup authenticated, so
// a wrong key or tampered backup cannot cause a partial restore.
//
// Legacy plaintext backups (no DFBK header) remain restorable. New
// backups are encrypted when an encryption box is configured via
// SetEncryptionBox (wired in cmd/dockfin from the master key). S3
// upload refuses plaintext when encryption is configured, so replicas
// only ever hold ciphertext.
//
// AAD contexts bind a backup to its kind; a database dump cannot be
// replayed as an instance/volume backup or vice versa.

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/dockfin/dockfin/internal/crypto"
	"github.com/dockfin/dockfin/internal/sshx"
	"golang.org/x/crypto/ssh"
)

const (
	aadDatabaseBackup = "dockfin-backup:database"
	aadVolumeBackup   = "dockfin-backup:volume"
	aadInstanceBackup = "dockfin-backup:instance"
)

var encryptionBox atomic.Pointer[crypto.Box]

// SetEncryptionBox enables backup encryption with the instance master
// key box (including any decrypt-only old keys for rotation). Call once
// at startup. Passing nil disables encryption (tests/dev only).
func SetEncryptionBox(box *crypto.Box) { encryptionBox.Store(box) }

// EncryptionEnabled reports whether new backups will be encrypted.
func EncryptionEnabled() bool { return encryptionBox.Load() != nil }

func box() *crypto.Box { return encryptionBox.Load() }

// remoteHead reads the first n bytes of a remote file.
func remoteHead(client *ssh.Client, path string, n int) ([]byte, error) {
	sess, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	defer sess.Close()
	var out bytes.Buffer
	sess.Stdout = &out
	if err := sess.Run(fmt.Sprintf("head -c %d %s", n, shellQuote(path))); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// remoteIsEncrypted reports whether the remote file carries the DFBK header.
func remoteIsEncrypted(client *ssh.Client, path string) (bool, error) {
	head, err := remoteHead(client, path, 4)
	if err != nil {
		return false, err
	}
	return crypto.IsEncryptedStream(head), nil
}

// streamRemoteThrough pipes remote srcPath through transform into remote
// dstPath (created 0600), streaming in bounded memory. dstPath must not
// equal srcPath; callers rename afterwards.
func streamRemoteThrough(client *ssh.Client, srcPath, dstPath string,
	transform func(dst io.Writer, src io.Reader) error) error {
	readSess, err := client.NewSession()
	if err != nil {
		return err
	}
	defer readSess.Close()
	stdout, err := readSess.StdoutPipe()
	if err != nil {
		return err
	}
	var readErr bytes.Buffer
	readSess.Stderr = &readErr
	if err := readSess.Start("cat " + shellQuote(srcPath)); err != nil {
		return err
	}

	writeSess, err := client.NewSession()
	if err != nil {
		return err
	}
	defer writeSess.Close()
	stdin, err := writeSess.StdinPipe()
	if err != nil {
		return err
	}
	var writeErr bytes.Buffer
	writeSess.Stderr = &writeErr
	// Remove any pre-planted file/symlink, then create with noclobber
	// (O_EXCL): a symlink planted at the predictable temp path must not
	// redirect decrypted/plaintext backup bytes to another file.
	writeCmd := fmt.Sprintf("rm -f %s && (set -C; umask 077; cat > %s) && chmod 600 %s",
		shellQuote(dstPath), shellQuote(dstPath), shellQuote(dstPath))
	if err := writeSess.Start(writeCmd); err != nil {
		return err
	}

	transformErr := transform(stdin, stdout)
	_ = stdin.Close()
	werr := writeSess.Wait()
	rerr := readSess.Wait()
	if transformErr != nil {
		return transformErr
	}
	if rerr != nil {
		return fmt.Errorf("read remote backup: %v %s", rerr, strings.TrimSpace(readErr.String()))
	}
	if werr != nil {
		return fmt.Errorf("write remote backup: %v %s", werr, strings.TrimSpace(writeErr.String()))
	}
	return nil
}

func remoteRemove(client *ssh.Client, paths ...string) {
	for _, p := range paths {
		_, _, _ = sshx.Run(client, "rm -f "+shellQuote(p))
	}
}

// encryptRemoteInPlace replaces a plaintext remote backup with its
// encrypted form. On failure the plaintext is deleted rather than left
// at rest, and the error is returned so the backup is marked failed.
// No-op when encryption is not configured or the file is already encrypted.
func encryptRemoteInPlace(client *ssh.Client, path, aad string) error {
	b := box()
	if b == nil || client == nil {
		return nil
	}
	enc, err := remoteIsEncrypted(client, path)
	if err != nil {
		return fmt.Errorf("check backup encryption state: %w", err)
	}
	if enc {
		return nil
	}
	tmp := path + ".enc-tmp"
	err = streamRemoteThrough(client, path, tmp, func(dst io.Writer, src io.Reader) error {
		return b.EncryptStream(dst, src, aad)
	})
	if err != nil {
		remoteRemove(client, tmp, path)
		return fmt.Errorf("encrypt backup (plaintext removed): %w", err)
	}
	if _, errOut, err := sshx.Run(client, fmt.Sprintf("mv %s %s && chmod 600 %s",
		shellQuote(tmp), shellQuote(path), shellQuote(path))); err != nil {
		remoteRemove(client, tmp, path)
		return fmt.Errorf("replace backup with encrypted form (plaintext removed): %v %s", err, errOut)
	}
	return nil
}

// restoreTempPath preserves the final extension (restore dispatch keys
// off .dump/.aof/.rdb suffixes) while marking the file as a temp.
func restoreTempPath(path string) string {
	ext := filepath.Ext(path)
	if ext == "" {
		return path + ".restore-tmp"
	}
	return strings.TrimSuffix(path, ext) + ".restore-tmp" + ext
}

// decryptRemoteForRestore returns the path restore should read. Legacy
// plaintext backups are returned as-is. Encrypted backups are fully
// decrypted+authenticated to a 0600 temp file first; cleanup removes it.
// A wrong key fails here, before any restore command runs.
func decryptRemoteForRestore(client *ssh.Client, path, aad string) (restorePath string, cleanup func(), err error) {
	noop := func() {}
	if client == nil {
		return "", noop, fmt.Errorf("ssh client is nil")
	}
	enc, herr := remoteIsEncrypted(client, path)
	if herr != nil {
		return "", noop, fmt.Errorf("check backup encryption state: %w", herr)
	}
	if !enc {
		return path, noop, nil // legacy plaintext backup
	}
	b := box()
	if b == nil {
		return "", noop, fmt.Errorf("backup is encrypted but no master key box is configured")
	}
	tmp := restoreTempPath(path)
	err = streamRemoteThrough(client, path, tmp, func(dst io.Writer, src io.Reader) error {
		return b.DecryptStream(dst, src, aad)
	})
	if err != nil {
		remoteRemove(client, tmp)
		return "", noop, fmt.Errorf("decrypt backup: %w", err)
	}
	return tmp, func() { remoteRemove(client, tmp) }, nil
}

// encryptLocalInPlace encrypts a local file (instance backup) via a
// temp file + rename, streaming. No-op without a configured box or if
// already encrypted. On failure the plaintext is removed.
func encryptLocalInPlace(path, aad string) (int64, error) {
	b := box()
	if b == nil {
		fi, err := os.Stat(path)
		if err != nil {
			return 0, err
		}
		return fi.Size(), nil
	}
	src, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	head := make([]byte, 4)
	n, _ := io.ReadFull(src, head)
	_, _ = src.Seek(0, io.SeekStart)
	if crypto.IsEncryptedStream(head[:n]) {
		_ = src.Close()
		fi, err := os.Stat(path)
		if err != nil {
			return 0, err
		}
		return fi.Size(), nil
	}
	tmp := path + ".enc-tmp"
	_ = os.Remove(tmp) // never follow a planted symlink at the temp path
	dst, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		_ = src.Close()
		return 0, err
	}
	encErr := b.EncryptStream(dst, src, aad)
	_ = src.Close()
	if cerr := dst.Close(); encErr == nil {
		encErr = cerr
	}
	if encErr != nil {
		_ = os.Remove(tmp)
		_ = os.Remove(path)
		return 0, fmt.Errorf("encrypt backup (plaintext removed): %w", encErr)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		_ = os.Remove(path)
		return 0, fmt.Errorf("replace backup with encrypted form (plaintext removed): %w", err)
	}
	_ = os.Chmod(path, 0o600)
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// decryptLocalForRestore mirrors decryptRemoteForRestore for local files.
func decryptLocalForRestore(path, aad string) (restorePath string, cleanup func(), err error) {
	noop := func() {}
	src, err := os.Open(path)
	if err != nil {
		return "", noop, err
	}
	head := make([]byte, 4)
	n, _ := io.ReadFull(src, head)
	if !crypto.IsEncryptedStream(head[:n]) {
		_ = src.Close()
		return path, noop, nil // legacy plaintext backup
	}
	b := box()
	if b == nil {
		_ = src.Close()
		return "", noop, fmt.Errorf("backup is encrypted but no master key box is configured")
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		_ = src.Close()
		return "", noop, err
	}
	tmp := restoreTempPath(path)
	_ = os.Remove(tmp) // never follow a planted symlink at the temp path
	dst, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		_ = src.Close()
		return "", noop, err
	}
	decErr := b.DecryptStream(dst, src, aad)
	_ = src.Close()
	if cerr := dst.Close(); decErr == nil {
		decErr = cerr
	}
	if decErr != nil {
		_ = os.Remove(tmp)
		return "", noop, fmt.Errorf("decrypt backup: %w", decErr)
	}
	return tmp, func() { _ = os.Remove(tmp) }, nil
}

// EncryptRemoteBackup encrypts an imported backup file at rest (kind
// "database" or "volume") when an encryption box is configured, so
// imports get the same at-rest protection — and S3-replication
// eligibility — as backups Dockfin creates itself. No-op when
// encryption is disabled or the file is already encrypted.
func EncryptRemoteBackup(client *ssh.Client, path, kind string) error {
	aad := aadVolumeBackup
	if kind == "database" {
		aad = aadDatabaseBackup
	}
	return encryptRemoteInPlace(client, path, aad)
}
