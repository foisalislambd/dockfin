package sshx

import (
	"strings"
	"testing"
)

func TestNormalizeFingerprintForms(t *testing.T) {
	for in, want := range map[string]string{
		"SHA256:abc":  "SHA256:abc",
		"SHA256:abc=": "SHA256:abc",
		"abc":         "SHA256:abc",
		"  abc== ":    "SHA256:abc",
		"":            "",
	} {
		if got := NormalizeFingerprint(in); got != want {
			t.Fatalf("NormalizeFingerprint(%q)=%q want %q", in, got, want)
		}
	}
}

func TestPoolKeyUserHostAmbiguity(t *testing.T) {
	p := NewPool()
	a := Target{Host: "c", Port: 22, User: "a@b", PrivateKey: []byte("k")}
	b := Target{Host: "b@c", Port: 22, User: "a", PrivateKey: []byte("k")}
	if p.key(a) == p.key(b) {
		t.Fatal("ambiguous user@host pairs share a pool slot")
	}
}

func TestValidNetworkNameRejectsFlags(t *testing.T) {
	for _, bad := range []string{"", "--driver=host", "-x", "a b", "a;b", "a/b", strings.Repeat("a", 129)} {
		if ValidNetworkName(bad) {
			t.Fatalf("accepted %q", bad)
		}
	}
	for _, ok := range []string{"dockfin", "dockfin-svc-ab12", "_net.1"} {
		if !ValidNetworkName(ok) {
			t.Fatalf("rejected %q", ok)
		}
	}
	if err := EnsureNetwork(nil, "--driver=host"); err == nil {
		t.Fatal("flag-like network name accepted")
	}
}

func TestRunRejectsNULAndNil(t *testing.T) {
	if _, _, err := Run(nil, "id"); err == nil {
		t.Fatal("nil client accepted")
	}
	if _, _, err := RunArgsContext(t.Context(), nil, "id"); err == nil {
		t.Fatal("nil client accepted")
	}
}

func TestCappedBufferTruncates(t *testing.T) {
	var c cappedBuffer
	chunk := make([]byte, 1<<20)
	for range 40 {
		if _, err := c.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if !c.truncated || len(c.String()) > maxRunOutput+100 {
		t.Fatalf("truncated=%v len=%d", c.truncated, len(c.String()))
	}
}

func TestTCPReachableBadPort(t *testing.T) {
	if err := TCPReachable("127.0.0.1", 0, 0); err == nil {
		t.Fatal("port 0 accepted")
	}
	if err := TCPReachable("::1", 70000, 0); err == nil {
		t.Fatal("port 70000 accepted")
	}
}
