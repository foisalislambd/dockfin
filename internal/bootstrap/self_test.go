package bootstrap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolvePublicIPOverride(t *testing.T) {
	if got := ResolvePublicIP(" 178.18.243.148 "); got != "178.18.243.148" {
		t.Fatalf("override: got %q", got)
	}
	if got := ResolvePublicIP("127.0.0.1"); got == "127.0.0.1" {
		t.Fatal("loopback override must be rejected")
	}
}

func TestEnsureKeyPairRoundTrip(t *testing.T) {
	dir := t.TempDir()
	priv1, pub1, err := EnsureKeyPair(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(priv1, "OPENSSH PRIVATE KEY") {
		t.Fatalf("expected openssh pem, got: %s", priv1[:min(len(priv1), 48)])
	}
	if !strings.HasPrefix(pub1, "ssh-ed25519 ") {
		t.Fatalf("bad pub: %q", pub1)
	}
	priv2, pub2, err := EnsureKeyPair(dir)
	if err != nil {
		t.Fatal(err)
	}
	if priv1 != priv2 || pub1 != pub2 {
		t.Fatal("second EnsureKeyPair must reuse existing key")
	}
	if _, err := os.Stat(filepath.Join(dir, "ssh", "id_ed25519")); err != nil {
		t.Fatal(err)
	}
}

func TestAuthorizePublicKeyIdempotent(t *testing.T) {
	dir := t.TempDir()
	_, pub, err := EnsureKeyPair(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Use a fake home via root path we control — AuthorizePublicKey looks up real user.
	// Skip if not root / cannot write /root/.ssh in CI; only verify empty key error.
	if err := AuthorizePublicKey("root", ""); err == nil {
		t.Fatal("expected empty key error")
	}
	_ = pub
}

func TestAuthorizePublicKeyRejectsInjection(t *testing.T) {
	dir := t.TempDir()
	_, pub, err := EnsureKeyPair(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := AuthorizePublicKey("root", pub+pub); err == nil {
		t.Fatal("two keys on one line / multi-line accepted")
	}
	if err := AuthorizePublicKey("root", "command=\"id\" "+strings.TrimSpace(pub)); err == nil {
		t.Fatal("authorized_keys options accepted")
	}
	if err := AuthorizePublicKey("root", "not a key"); err == nil {
		t.Fatal("garbage key accepted")
	}
}

func TestEnsureKeyPairPermissionsAndSymlinkRefusal(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := EnsureKeyPair(dir); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, "ssh", "id_ed25519"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("private key mode %o, want 600", fi.Mode().Perm())
	}
	di, err := os.Stat(filepath.Join(dir, "ssh"))
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("ssh dir mode %o, want 700", di.Mode().Perm())
	}
	// Symlinked key path must be refused, not followed.
	dir2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir2, "ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir2, "elsewhere")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir2, "ssh", "id_ed25519")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := EnsureKeyPair(dir2); err == nil {
		t.Fatal("symlinked bootstrap key accepted")
	}
	if _, _, err := EnsureKeyPair(""); err == nil {
		t.Fatal("empty data dir accepted")
	}
}

func TestAuthorizePublicKeyEnvFile(t *testing.T) {
	dir := t.TempDir()
	_, pub, err := EnsureKeyPair(dir)
	if err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(dir, "ssh", "authorized_keys")
	t.Setenv(AuthorizedKeysFileEnv, authPath)
	// Idempotent: second call must not duplicate the key.
	for i := 0; i < 2; i++ {
		if err := AuthorizePublicKey("root", pub); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(strings.TrimSpace(string(b)), "\n"); n != 0 {
		t.Fatalf("authorized_keys has duplicate lines: %q", b)
	}
	if fi, err := os.Stat(authPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("authorized_keys mode %v err %v, want 600", fi.Mode().Perm(), err)
	}
	// Relative override is refused, never resolved against cwd.
	t.Setenv(AuthorizedKeysFileEnv, "relative/authorized_keys")
	if err := AuthorizePublicKey("root", pub); err == nil {
		t.Fatal("relative DOCKFIN_AUTHORIZED_KEYS_FILE accepted")
	}
	// Symlinked authorized_keys is refused, not followed.
	target := filepath.Join(dir, "elsewhere")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link_authorized_keys")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv(AuthorizedKeysFileEnv, link)
	if err := AuthorizePublicKey("root", pub); err == nil {
		t.Fatal("symlinked authorized_keys accepted")
	}
}

func TestResolvePublicIPRejectsLinkLocal(t *testing.T) {
	// Override is refused, so it falls through to detection; either way the
	// link-local/metadata address itself must never come back.
	if got := ResolvePublicIP("169.254.169.254"); got == "169.254.169.254" {
		t.Fatal("link-local override accepted")
	}
}

func TestEnsureKeyPairEmptyFileFailsClosed(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ssh", "id_ed25519"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := EnsureKeyPair(dir); err == nil {
		t.Fatal("empty bootstrap key accepted (would recurse forever)")
	}
}
