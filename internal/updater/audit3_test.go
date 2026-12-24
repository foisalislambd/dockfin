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
