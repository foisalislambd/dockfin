package backup

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dockfin/dockfin/internal/crypto"
)

const (
	backupKeyA = "this-is-a-32-byte-test-master-key!"
	backupKeyB = "another-32-byte-master-key-value!!"
)

func setBox(t *testing.T, key string, olds ...string) {
	t.Helper()
	box, err := crypto.NewBoxWithOldKeys(key, olds...)
	if err != nil {
		t.Fatal(err)
	}
	SetEncryptionBox(box)
	t.Cleanup(func() { SetEncryptionBox(nil) })
}

func TestLocalBackupEncryptDecryptLegacyWrongKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pg-dump-dockfin-20260101-000000-1.sql")
	plain := []byte(strings.Repeat("INSERT INTO t VALUES ('secret');\n", 5000))
	if err := os.WriteFile(path, plain, 0o600); err != nil {
		t.Fatal(err)
	}

	// Legacy plaintext: restore path is the file itself.
	setBox(t, backupKeyA)
	rp, cleanup, err := decryptLocalForRestore(path, aadInstanceBackup)
	if err != nil || rp != path {
		t.Fatalf("legacy restore path %q err %v", rp, err)
	}
	cleanup()

	// Encrypt in place: ciphertext on disk, no plaintext visible.
	size, err := encryptLocalInPlace(path, aadInstanceBackup)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !crypto.IsEncryptedStream(raw) || bytes.Contains(raw, []byte("secret")) {
		t.Fatal("backup not encrypted at rest")
	}
	if size != int64(len(raw)) {
		t.Fatalf("reported size %d != file size %d", size, len(raw))
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("encrypted backup mode %v, want 0600", fi.Mode().Perm())
	}

	// Decrypt for restore: temp file with original content, cleaned up.
	rp, cleanup, err = decryptLocalForRestore(path, aadInstanceBackup)
	if err != nil {
		t.Fatal(err)
	}
	if rp == path || !strings.HasSuffix(rp, ".sql") {
		t.Fatalf("restore temp path %q must differ and keep .sql suffix", rp)
	}
	got, err := os.ReadFile(rp)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("decrypted content mismatch err=%v", err)
	}
	cleanup()
	if _, err := os.Stat(rp); !os.IsNotExist(err) {
		t.Fatal("restore temp plaintext not removed")
	}

	// Wrong key: clear failure, no temp plaintext left behind.
	setBox(t, backupKeyB)
	if _, _, err := decryptLocalForRestore(path, aadInstanceBackup); err == nil {
		t.Fatal("wrong-key restore succeeded")
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), "restore-tmp") {
			t.Fatalf("temp file left after wrong-key failure: %s", e.Name())
		}
	}

	// Rotation: new key + old key decrypts.
	setBox(t, backupKeyB, backupKeyA)
	rp, cleanup, err = decryptLocalForRestore(path, aadInstanceBackup)
	if err != nil {
		t.Fatalf("old-key restore: %v", err)
	}
	cleanup()
	_ = rp
}

func TestRestoreTempPathPreservesExtension(t *testing.T) {
	cases := map[string]string{
		"/data/dockfin/backups/postgresql-id-1.dump": "/data/dockfin/backups/postgresql-id-1.restore-tmp.dump",
		"/data/dockfin/backups/redis-id-1.aof":       "/data/dockfin/backups/redis-id-1.restore-tmp.aof",
		"/data/dockfin/backups/app-1.tar.gz":         "/data/dockfin/backups/app-1.tar.restore-tmp.gz",
		"/data/dockfin/backups/noext":                "/data/dockfin/backups/noext.restore-tmp",
	}
	for in, want := range cases {
		if got := restoreTempPath(in); got != want {
			t.Fatalf("restoreTempPath(%q)=%q want %q", in, got, want)
		}
	}
	// Temp names must still pass the restore path guards.
	if !SafeFilename(filepath.Base(restoreTempPath("/data/dockfin/backups/postgresql-id-1.dump"))) {
		t.Fatal("restore temp filename fails SafeFilename")
	}
}
