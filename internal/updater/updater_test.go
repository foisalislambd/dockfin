package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "test-updater-token-0123456789abcdef"

const testCompose = `services:
  postgres:
    image: postgres:16-alpine
  dockfin:
    image: ghcr.io/foisalislambd/dockfin:latest
  dockfin-updater:
    image: "ghcr.io/foisalislambd/dockfin:latest"
  backup:
    image: ghcr.io/foisalislambd/dockfin-backup:latest
`

type fakeRunner struct {
	mu    sync.Mutex
	calls [][]string
	fn    func(args []string) (string, error)
}

func (f *fakeRunner) run(_ context.Context, _ string, args ...string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	f.mu.Unlock()
	if f.fn != nil {
		return f.fn(args)
	}
	return "ok " + strings.Join(args, " "), nil
}

func (f *fakeRunner) callCount(joined string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.Join(c, " ") == joined {
			n++
		}
	}
	return n
}

func newTestServer(t *testing.T, runner Runner) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ComposeFileName), []byte(testCompose), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := New(testToken, dir, runner)
	if err != nil {
		t.Fatal(err)
	}
	s.recreateDelay = 0
	return s, dir
}

func doReq(t *testing.T, base, method, path, token, body string) (int, Status) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, base+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var st Status
	_ = json.NewDecoder(resp.Body).Decode(&st)
	return resp.StatusCode, st
}

func waitForStatus(t *testing.T, s *Server, want string) Status {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st := s.currentStatus(); st.Status == want {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("status never became %q (now %+v)", want, s.currentStatus())
	return Status{}
}

func TestValidateImage(t *testing.T) {
	valid := []string{
		"ghcr.io/foisalislambd/dockfin:latest",
		"ghcr.io/foisalislambd/dockfin:next",
		"ghcr.io/foisalislambd/dockfin:nightly",
		"ghcr.io/foisalislambd/dockfin:v2.4.0",
		"ghcr.io/foisalislambd/dockfin:2.4.0",
		"docker.io/foisalislambd/dockfin:v2.5.0-rc.1",
		"foisalislambd/dockfin:latest",
		"ghcr.io/foisalislambd/dockfin:v10.20.30-beta.2",
	}
	for _, ref := range valid {
		if err := ValidateImage(ref); err != nil {
			t.Errorf("ValidateImage(%q) = %v, want nil", ref, err)
		}
	}
	invalid := []string{
		"",
		"ghcr.io/foisalislambd/dockfin",
		"ghcr.io/foisalislambd/dockfin:",
		"ghcr.io/foisalislambd/dockfin@sha256:abcdef",
		"ghcr.io/foisalislambd/dockfin:latest@sha256:abcdef",
		"ghcr.io/foisalislambd/dockfin-updater:latest",
		"ghcr.io/foisalislambd/other:latest",
		"ghcr.io/evil/dockfin:latest",
		"evil.example.com/foisalislambd/dockfin:latest",
		"ghcr.io:443/foisalislambd/dockfin:latest",
		"ghcr.io/foisalislambd/dockfin/extra:latest",
		"ghcr.io/foisalislambd/dockfin:latest ",
		" ghcr.io/foisalislambd/dockfin:latest",
		"ghcr.io/foisalislambd/dockfin:latest;rm -rf /",
		"ghcr.io/foisalislambd/dockfin:$(id)",
		"ghcr.io/foisalislambd/dockfin:v1",
		"ghcr.io/foisalislambd/dockfin:v1.2",
		"ghcr.io/foisalislambd/dockfin:Latest",
		"ghcr.io/foisalislambd/dockfin:edge",
		"postgres:16-alpine",
		"dockfin:latest",
	}
	for _, ref := range invalid {
		if err := ValidateImage(ref); err == nil {
			t.Errorf("ValidateImage(%q) = nil, want error", ref)
		}
	}
}

func TestRewriteComposeImageBothServices(t *testing.T) {
	out, changed := RewriteComposeImage(testCompose, "docker.io/foisalislambd/dockfin:next")
	if !changed {
		t.Fatal("expected change")
	}
	if n := strings.Count(out, "image: docker.io/foisalislambd/dockfin:next"); n != 2 {
		t.Fatalf("want panel+updater rewritten (2), got %d:\n%s", n, out)
	}
	for _, keep := range []string{"image: postgres:16-alpine", "image: ghcr.io/foisalislambd/dockfin-backup:latest"} {
		if !strings.Contains(out, keep) {
			t.Fatalf("%q was rewritten:\n%s", keep, out)
		}
	}
	if _, changed := RewriteComposeImage(out, "docker.io/foisalislambd/dockfin:next"); changed {
		t.Fatal("expected no change on second pass")
	}
}

func TestNewRejectsShortToken(t *testing.T) {
	if _, err := New("short", t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "DOCKFIN_UPDATER_TOKEN") {
		t.Fatalf("err = %v", err)
	}
	if err := Run(context.Background(), ":0", "short", t.TempDir()); err == nil {
		t.Fatal("Run with short token should fail")
	}
}

func TestAuthRequiredOnAllRoutes(t *testing.T) {
	s, _ := newTestServer(t, (&fakeRunner{}).run)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/healthz", ""},
		{"GET", "/status", ""},
		{"POST", "/update", `{"image":"ghcr.io/foisalislambd/dockfin:latest"}`},
	} {
		if code, _ := doReq(t, ts.URL, tc.method, tc.path, "", tc.body); code != http.StatusUnauthorized {
			t.Errorf("%s %s no token: %d, want 401", tc.method, tc.path, code)
		}
		if code, _ := doReq(t, ts.URL, tc.method, tc.path, "wrong-token-wrong-token-wrong-12", tc.body); code != http.StatusUnauthorized {
			t.Errorf("%s %s wrong token: %d, want 401", tc.method, tc.path, code)
		}
	}
	if code, st := doReq(t, ts.URL, "GET", "/healthz", testToken, ""); code != 200 || st.Status != "ok" {
		t.Fatalf("healthz = %d %+v", code, st)
	}
	if code, st := doReq(t, ts.URL, "GET", "/status", testToken, ""); code != 200 || st.Status != StatusIdle {
		t.Fatalf("status = %d %+v", code, st)
	}
}

func TestUpdateRejectsBadBodies(t *testing.T) {
	fr := &fakeRunner{}
	s, _ := newTestServer(t, fr.run)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	for name, body := range map[string]string{
		"invalid image": `{"image":"evil.example.com/x:latest"}`,
		"unknown field": `{"image":"ghcr.io/foisalislambd/dockfin:latest","cmd":"id"}`,
		"trailing data": `{"image":"ghcr.io/foisalislambd/dockfin:latest"} {}`,
		"not json":      `image=latest`,
		"oversize":      `{"image":"` + strings.Repeat("a", 5000) + `"}`,
		"missing image": `{}`,
		"digest":        `{"image":"ghcr.io/foisalislambd/dockfin@sha256:abc"}`,
	} {
		if code, st := doReq(t, ts.URL, "POST", "/update", testToken, body); code != http.StatusBadRequest || st.Status != "invalid" {
			t.Errorf("%s: %d %+v, want 400 invalid", name, code, st)
		}
	}
	if len(fr.calls) != 0 {
		t.Fatalf("runner must not run for rejected updates, calls=%v", fr.calls)
	}
}

func TestUpdateSuccess202RecreatingPersistedThenFinished(t *testing.T) {
	upEntered := make(chan struct{})
	upRelease := make(chan struct{})
	fr := &fakeRunner{fn: func(args []string) (string, error) {
		if strings.Join(args, " ") == "compose up -d" {
			close(upEntered)
			<-upRelease
			return "recreated", nil
		}
		return "pulled ok", nil
	}}
	s, dir := newTestServer(t, fr.run)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	code, st := doReq(t, ts.URL, "POST", "/update", testToken, `{"image":"ghcr.io/foisalislambd/dockfin:next"}`)
	if code != http.StatusAccepted || st.Status != StatusRecreating || !strings.Contains(st.Log, "pulled ok") {
		t.Fatalf("update = %d %+v, want 202 recreating", code, st)
	}
	// Recreating must already be persisted while `up -d` is still running:
	// this record is what survives the helper being recreated.
	<-upEntered
	data, err := os.ReadFile(filepath.Join(dir, StatusFileName))
	if err != nil {
		t.Fatal(err)
	}
	var persisted Status
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Status != StatusRecreating || persisted.Image != "ghcr.io/foisalislambd/dockfin:next" || persisted.At.IsZero() {
		t.Fatalf("persisted = %+v, want recreating", persisted)
	}
	if info, err := os.Stat(filepath.Join(dir, StatusFileName)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("status file mode = %v err=%v, want 0600", info.Mode().Perm(), err)
	}
	// Compose rewritten for both services, 0644, postgres untouched.
	compose, err := os.ReadFile(filepath.Join(dir, ComposeFileName))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(compose), "ghcr.io/foisalislambd/dockfin:next"); n != 2 {
		t.Fatalf("compose next count = %d:\n%s", n, compose)
	}
	if info, _ := os.Stat(filepath.Join(dir, ComposeFileName)); info.Mode().Perm() != 0o644 {
		t.Fatalf("compose mode = %v, want 0644", info.Mode().Perm())
	}

	close(upRelease)
	fin := waitForStatus(t, s, StatusFinished)
	if !strings.Contains(fin.Log, "recreated") {
		t.Fatalf("finished log = %q", fin.Log)
	}
	if fr.callCount("compose pull") != 1 || fr.callCount("compose up -d") != 1 {
		t.Fatalf("calls = %v", fr.calls)
	}
	// A fresh Server on the same dir loads the persisted status.
	s2, err := New(testToken, dir, fr.run)
	if err != nil {
		t.Fatal(err)
	}
	if got := s2.currentStatus(); got.Status != StatusFinished || got.Image != "ghcr.io/foisalislambd/dockfin:next" {
		t.Fatalf("loaded status = %+v", got)
	}
}

func TestUpdatePullFailure502AndPersisted(t *testing.T) {
	fr := &fakeRunner{fn: func(args []string) (string, error) {
		return "pull output tail", errors.New("exit status 1")
	}}
	s, dir := newTestServer(t, fr.run)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	code, st := doReq(t, ts.URL, "POST", "/update", testToken, `{"image":"ghcr.io/foisalislambd/dockfin:next"}`)
	if code != http.StatusBadGateway || st.Status != StatusFailed || !strings.Contains(st.Log, "pull output tail") || !strings.Contains(st.Error, "compose pull") {
		t.Fatalf("update = %d %+v, want 502 failed with log tail", code, st)
	}
	if fr.callCount("compose up -d") != 0 {
		t.Fatal("up must not run after pull failure")
	}
	code, st = doReq(t, ts.URL, "GET", "/status", testToken, "")
	if code != 200 || st.Status != StatusFailed {
		t.Fatalf("status = %d %+v", code, st)
	}
	data, err := os.ReadFile(filepath.Join(dir, StatusFileName))
	if err != nil || !strings.Contains(string(data), `"failed"`) {
		t.Fatalf("persisted status file = %q err=%v", data, err)
	}
}

func TestUpdateSingleFlight409(t *testing.T) {
	pullEntered := make(chan struct{})
	pullRelease := make(chan struct{})
	var once sync.Once
	fr := &fakeRunner{fn: func(args []string) (string, error) {
		if strings.Join(args, " ") == "compose pull" {
			once.Do(func() { close(pullEntered) })
			<-pullRelease
		}
		return "ok", nil
	}}
	s, _ := newTestServer(t, fr.run)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	type result struct {
		code int
		st   Status
	}
	first := make(chan result, 1)
	go func() {
		code, st := doReq(t, ts.URL, "POST", "/update", testToken, `{"image":"ghcr.io/foisalislambd/dockfin:next"}`)
		first <- result{code, st}
	}()
	<-pullEntered
	code, st := doReq(t, ts.URL, "POST", "/update", testToken, `{"image":"ghcr.io/foisalislambd/dockfin:latest"}`)
	if code != http.StatusConflict || st.Status != StatusBusy {
		t.Fatalf("second update = %d %+v, want 409 busy", code, st)
	}
	close(pullRelease)
	if res := <-first; res.code != http.StatusAccepted {
		t.Fatalf("first update = %d %+v, want 202", res.code, res.st)
	}
	waitForStatus(t, s, StatusFinished)
}

func TestStatusLoadFromFile(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	data := fmt.Sprintf(`{"status":"recreating","image":"ghcr.io/foisalislambd/dockfin:next","log":"pulled","at":%q}`, at.Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(dir, StatusFileName), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := New(testToken, dir, (&fakeRunner{}).run)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	code, st := doReq(t, ts.URL, "GET", "/status", testToken, "")
	if code != 200 || st.Status != StatusRecreating || st.Image != "ghcr.io/foisalislambd/dockfin:next" || !st.At.Equal(at) {
		t.Fatalf("status = %d %+v", code, st)
	}
}

func TestUpdateMissingComposeFailsVisibly(t *testing.T) {
	dir := t.TempDir() // no compose file
	fr := &fakeRunner{}
	s, err := New(testToken, dir, fr.run)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	code, st := doReq(t, ts.URL, "POST", "/update", testToken, `{"image":"ghcr.io/foisalislambd/dockfin:latest"}`)
	if code != http.StatusBadGateway || st.Status != StatusFailed || !strings.Contains(st.Error, ComposeFileName) {
		t.Fatalf("update = %d %+v, want 502 failed naming compose file", code, st)
	}
	if len(fr.calls) != 0 {
		t.Fatalf("runner must not run without compose, calls=%v", fr.calls)
	}
}
