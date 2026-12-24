package updater

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A failed pull must roll the compose file back to the previous image:
// otherwise a host reboot or manual `compose up` starts an unavailable
// image and the panel never comes back.
func TestUpdatePullFailureRestoresCompose(t *testing.T) {
	fr := &fakeRunner{fn: func(args []string) (string, error) {
		return "pull boom", errors.New("pull failed")
	}}
	s, dir := newTestServer(t, fr.run)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	code, _ := doReq(t, ts.URL, http.MethodPost, "/update", testToken,
		`{"image":"ghcr.io/foisalislambd/dockfin:v9.9.9"}`)
	if code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", code)
	}
	raw, err := os.ReadFile(filepath.Join(dir, ComposeFileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != testCompose {
		t.Fatalf("compose not restored after failed pull:\n%s", raw)
	}
	if strings.Contains(string(raw), "v9.9.9") {
		t.Fatal("compose still points at the failed image")
	}
}

func TestTailBufferCaps(t *testing.T) {
	b := &tailBuffer{max: 8}
	_, _ = b.Write([]byte("0123456789abcdef"))
	if b.String() != "89abcdef" {
		t.Fatalf("tail = %q", b.String())
	}
}

func TestWriteFileAtomicPreservesStricterMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "docker-compose.yml")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(path, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode widened to %v", fi.Mode().Perm())
	}
}

func TestLoadStatusCorruptStartsIdle(t *testing.T) {
	dir := t.TempDir()
	s := &Server{dir: dir}
	if err := os.WriteFile(s.statusPath(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.loadStatus(); err != nil {
		t.Fatalf("corrupt status must not brick helper: %v", err)
	}
	if s.status.Status != StatusIdle {
		t.Fatalf("status = %q", s.status.Status)
	}
}
