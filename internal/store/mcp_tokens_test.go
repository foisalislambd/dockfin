package store

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMCPTokenFormatAndHash(t *testing.T) {
	plain, err := NewMCPTokenPlaintext()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain, MCPTokenPrefix) || !ValidMCPTokenFormat(plain) {
		t.Fatalf("minted token %q fails format check", plain)
	}
	other, _ := NewMCPTokenPlaintext()
	if plain == other {
		t.Fatal("tokens must be unique")
	}
	for _, bad := range []string{"", "dfin_abc", MCPTokenPrefix, MCPTokenPrefix + "!!!", MCPTokenPrefix + strings.Repeat("A", 10)} {
		if ValidMCPTokenFormat(bad) {
			t.Errorf("%q must not validate", bad)
		}
	}
	if HashToken(plain) == plain || len(HashToken(plain)) != 64 {
		t.Error("hash must be sha256 hex")
	}
	// Hash never serialises.
	raw, err := json.Marshal(MCPToken{Name: "x", TokenHash: HashToken(plain)})
	if err != nil || strings.Contains(string(raw), HashToken(plain)) {
		t.Fatalf("token JSON leaks hash: %s", raw)
	}
}

func TestNormalizeMCPScopes(t *testing.T) {
	got, err := NormalizeMCPScopes([]string{" Deploy ", "read", "deploy"})
	if err != nil || strings.Join(got, ",") != "read,deploy" {
		t.Fatalf("normalize = %v, %v", got, err)
	}
	for _, bad := range [][]string{nil, {}, {"everything"}, {"read", "write", "deploy", "admin", "destructive", "read"}} {
		if _, err := NormalizeMCPScopes(bad); err == nil {
			t.Errorf("%v must be rejected", bad)
		}
	}
}
