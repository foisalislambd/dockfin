package store

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dockfin/dockfin/internal/crypto"
	"github.com/google/uuid"
)

// Empty abilities must mean denied/none, never root/full access.
func TestNormalizeAbilitiesEmptyIsNone(t *testing.T) {
	for _, in := range [][]string{nil, {}} {
		out, err := normalizeAbilities(in)
		if err != nil {
			t.Fatal(err)
		}
		if len(out) != 0 {
			t.Fatalf("empty abilities became %v", out)
		}
	}
}

func TestNormalizeAbilitiesAllowlist(t *testing.T) {
	out, err := normalizeAbilities([]string{"read", " READ ", "deploy", "read:sensitive", "write", "root"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 5 {
		t.Fatalf("dedupe/normalize: %v", out)
	}
	for _, bad := range []string{"*", "admin", "read:all", "", "root,read"} {
		if _, err := normalizeAbilities([]string{bad}); err == nil {
			t.Fatalf("ability %q accepted", bad)
		}
	}
	many := make([]string, 17)
	for i := range many {
		many[i] = "read"
	}
	if _, err := normalizeAbilities(many); err == nil {
		t.Fatal("oversized abilities accepted")
	}
}

func TestTruncateUTF8Safe(t *testing.T) {
	s := strings.Repeat("é", 100) // 2 bytes each
	out := truncate(s, 51)
	if len(out) > 51 || !utf8.ValidString(out) {
		t.Fatalf("truncate split a rune: %d bytes valid=%v", len(out), utf8.ValidString(out))
	}
	if got := truncate("ok\xffbad", 100); !utf8.ValidString(got) {
		t.Fatalf("invalid utf8 kept: %q", got)
	}
	if got := truncate("short", 100); got != "short" {
		t.Fatalf("short string changed: %q", got)
	}
}

func TestEscapeLike(t *testing.T) {
	if got := escapeLike(`acme/%_web\`); got != `acme/\%\_web\\` {
		t.Fatalf("escapeLike: %q", got)
	}
}

func TestStoredSecretRoundTripAndLegacy(t *testing.T) {
	box, err := crypto.NewBox("test-master-key-for-integration-32b!")
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{Box: box}
	serverID := uuid.New()
	enc, err := s.encryptStoredSecret(serverID, "sentinel_token", "sentinel-plain")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, storedSecretPrefix) || strings.Contains(enc, "sentinel-plain") {
		t.Fatalf("not encrypted at rest: %q", enc)
	}
	plain, err := s.DecryptStoredServerSecret(serverID, "sentinel_token", enc)
	if err != nil || plain != "sentinel-plain" {
		t.Fatalf("round trip: %q %v", plain, err)
	}
	// Legacy plaintext rows still read back.
	if plain, err := s.DecryptStoredServerToken("legacy-plain"); err != nil || plain != "legacy-plain" {
		t.Fatalf("legacy: %q %v", plain, err)
	}
	// Prefixed but undecryptable must fail closed, not pass through.
	if _, err := s.DecryptStoredServerToken(storedSecretPrefix + "AAAA"); err == nil {
		t.Fatal("tampered ciphertext accepted")
	}
	// Empty stays empty.
	if enc, err := s.encryptStoredSecret(serverID, "sentinel_token", ""); err != nil || enc != "" {
		t.Fatalf("empty: %q %v", enc, err)
	}
	// No box: never fall back to plaintext.
	noBox := &Store{}
	if _, err := noBox.encryptStoredSecret(serverID, "sentinel_token", "secret"); err == nil {
		t.Fatal("nil box stored plaintext")
	}
	if _, err := noBox.DecryptStoredServerSecret(serverID, "sentinel_token", enc); err == nil {
		t.Fatal("nil box decrypted")
	}
}

func TestRedactTruncate(t *testing.T) {
	out := redactTruncate("push https://x-access-token:ghp_0123456789abcdefghij@github.com/a/b failed", 500)
	if strings.Contains(out, "ghp_0123456789abcdefghij") {
		t.Fatalf("token not redacted: %q", out)
	}
	if got := redactTruncate(strings.Repeat("x", 100), 10); len(got) != 10 {
		t.Fatalf("length cap: %d", len(got))
	}
}

func TestNormalizeDomainHost(t *testing.T) {
	good := map[string]string{
		"Example.COM":            "example.com",
		"https://a.example.com/": "a.example.com",
		"a.example.com:8443":     "a.example.com",
		"*.example.com":          "*.example.com",
		"a.example.com.":         "a.example.com",
	}
	for in, want := range good {
		if got := NormalizeDomainHost(in); got != want {
			t.Errorf("NormalizeDomainHost(%q)=%q want %q", in, got, want)
		}
	}
	for _, bad := range []string{"", "localhost", "a b.com", "-a.com", "a..com", "a_b.com", ".example.com", "exam ple.com",
		strings.Repeat("a", 64) + ".example.com",
		strings.Repeat("a.", 130) + "example.com"} {
		if got := NormalizeDomainHost(bad); got != "" {
			t.Errorf("NormalizeDomainHost(%q)=%q want empty", bad, got)
		}
	}
}

func TestAllowsActionDeployIsNotWrite(t *testing.T) {
	pid := uuid.New()
	deploy := AccessScope{Grants: map[uuid.UUID]string{pid: "deploy"}}
	if !deploy.AllowsAction(pid, ActionRead) || !deploy.AllowsAction(pid, ActionDeploy) {
		t.Fatal("deploy grant must read and deploy")
	}
	if deploy.AllowsAction(pid, ActionWrite) || deploy.AllowsAction(pid, ActionDelete) {
		t.Fatal("deploy grant must not write settings/secrets or delete")
	}
	view := AccessScope{Grants: map[uuid.UUID]string{pid: "view"}}
	if view.AllowsAction(pid, ActionDeploy) || view.AllowsAction(pid, ActionWrite) {
		t.Fatal("view grant must be read-only")
	}
	manage := AccessScope{Grants: map[uuid.UUID]string{pid: "manage"}}
	if !manage.AllowsAction(pid, ActionWrite) || !manage.AllowsAction(pid, ActionDelete) {
		t.Fatal("manage grant must write and delete")
	}
}
