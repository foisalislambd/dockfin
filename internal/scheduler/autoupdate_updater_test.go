package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/testkit"
)

const schedTestToken = "test-updater-token-0123456789abcdef"

func setUpdaterEnv(t *testing.T, url string) {
	t.Helper()
	t.Setenv("DOCKFIN_UPDATER_URL", url)
	t.Setenv("DOCKFIN_UPDATER_TOKEN", schedTestToken)
}

func TestPerformAutoUpdateViaHelperSuccess(t *testing.T) {
	var gotAuth, gotImage string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotImage = body["image"]
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"status":"recreating","image":"ghcr.io/foisalislambd/dockfin:next","log":"pull log"}`))
	}))
	defer ts.Close()
	setUpdaterEnv(t, ts.URL)

	r := &Runner{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	status, msg := r.performAutoUpdate(context.Background(), "ghcr.io/foisalislambd/dockfin:next")
	if status != "running" || !strings.Contains(msg, "pulled ghcr.io/foisalislambd/dockfin:next, recreating containers via updater helper") || !strings.Contains(msg, "pull log") {
		t.Fatalf("status=%q msg=%q", status, msg)
	}
	if gotAuth != "Bearer "+schedTestToken || gotImage != "ghcr.io/foisalislambd/dockfin:next" {
		t.Fatalf("auth=%q image=%q", gotAuth, gotImage)
	}
}

func TestPerformAutoUpdateViaHelperBusyAndFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		body string
		want string
	}{
		{"busy", http.StatusConflict, `{"status":"busy","error":"an update is already in progress"}`, "updater helper busy"},
		{"pull failed", http.StatusBadGateway, `{"status":"failed","error":"docker compose pull: exit status 1","log":"denied"}`, "denied"},
		{"invalid image", http.StatusBadRequest, `{"status":"invalid","error":"image not allowed"}`, "image not allowed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer ts.Close()
			setUpdaterEnv(t, ts.URL)
			r := &Runner{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			status, msg := r.performAutoUpdate(context.Background(), "ghcr.io/foisalislambd/dockfin:latest")
			if status != "failed" || !strings.Contains(msg, tc.want) {
				t.Fatalf("status=%q msg=%q, want failed containing %q", status, msg, tc.want)
			}
		})
	}
}

func TestUpdaterUnreachableIsVisibleFailure(t *testing.T) {
	// Closed port: connection refused.
	setUpdaterEnv(t, "http://127.0.0.1:1")
	if err := checkUpdaterHealth(context.Background()); err == nil {
		t.Fatal("health check against closed port should fail")
	} else if msg := updaterUnreachableMessage("http://127.0.0.1:1", err); !strings.Contains(msg, "updater helper unreachable at http://127.0.0.1:1") ||
		!strings.Contains(msg, "re-run the installer") || !strings.Contains(msg, "docker compose ps dockfin-updater") {
		t.Fatalf("message not actionable: %q", msg)
	}
	r := &Runner{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	status, msg := r.performAutoUpdate(context.Background(), "ghcr.io/foisalislambd/dockfin:latest")
	if status != "failed" || !strings.Contains(msg, "updater helper unreachable") {
		t.Fatalf("status=%q msg=%q", status, msg)
	}
}

func TestUpdaterHealthRejectsWrongToken(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"status":"unauthorized"}`))
	}))
	defer ts.Close()
	setUpdaterEnv(t, ts.URL)
	err := checkUpdaterHealth(context.Background())
	if err == nil {
		t.Fatal("401 health check should fail")
	}
	if msg := updaterUnreachableMessage(ts.URL, err); !strings.Contains(msg, "HTTP 401") || !strings.Contains(msg, "DOCKFIN_UPDATER_TOKEN") {
		t.Fatalf("message should name token mismatch: %q", msg)
	}
}

func TestAutoUpdateAllowedWithHelper(t *testing.T) {
	t.Setenv("DOCKFIN_AUTO_UPDATE", "")
	setUpdaterEnv(t, "http://dockfin-updater:8090")
	if !autoUpdateAllowed() {
		t.Fatal("helper URL set must allow auto-update without a socket")
	}
}

func TestReconcileDecision(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-2 * time.Minute)
	stale := now.Add(-time.Hour)
	url := "http://dockfin-updater:8090"

	// Helper recreating/finished -> finished with the restart wording.
	for _, hs := range []string{"recreating", "finished"} {
		status, msg, apply := reconcileDecision(url, &recent,
			&updaterStatusResponse{Status: hs, Image: "ghcr.io/foisalislambd/dockfin:next", Log: "pull log", At: recent}, nil, now)
		if !apply || status != "finished" || !strings.Contains(msg, "updated to ghcr.io/foisalislambd/dockfin:next via updater helper (panel restarted)") {
			t.Errorf("%s: status=%q msg=%q apply=%v", hs, status, msg, apply)
		}
	}
	// Helper failed -> failed with detail.
	status, msg, apply := reconcileDecision(url, &recent,
		&updaterStatusResponse{Status: "failed", Image: "ghcr.io/foisalislambd/dockfin:next", Error: "compose up -d: boom", At: recent}, nil, now)
	if !apply || status != "failed" || !strings.Contains(msg, "boom") {
		t.Errorf("failed: status=%q msg=%q apply=%v", status, msg, apply)
	}
	// Pulling/idle -> leave running alone.
	for _, hs := range []string{"pulling", "idle"} {
		if _, _, apply := reconcileDecision(url, &recent, &updaterStatusResponse{Status: hs, At: recent}, nil, now); apply {
			t.Errorf("%s: should not apply", hs)
		}
	}
	// Unreachable recently -> leave (may be mid-recreate); stale -> failed.
	if _, _, apply := reconcileDecision(url, &recent, nil, errors.New("connection refused"), now); apply {
		t.Error("recent unreachable should not apply")
	}
	status, msg, apply = reconcileDecision(url, &stale, nil, errors.New("connection refused"), now)
	if !apply || status != "failed" || !strings.Contains(msg, "updater helper unreachable at "+url) {
		t.Errorf("stale unreachable: status=%q msg=%q apply=%v", status, msg, apply)
	}
	// Ancient helper record predating this attempt -> ignore.
	if _, _, apply := reconcileDecision(url, &recent,
		&updaterStatusResponse{Status: "finished", Image: "ghcr.io/foisalislambd/dockfin:latest", At: now.Add(-2 * time.Hour)}, nil, now); apply {
		t.Error("ancient record should not apply")
	}
}

// DB-backed: helper down at the scheduled minute must land as a visible
// "failed" status, and a stuck "running" must reconcile to "finished" from
// the helper record. Skips without DOCKFIN_DATABASE_URL like other
// scheduler integration tests.
func TestRunAutoUpdateHelperDownAndReconcile(t *testing.T) {
	st := testkit.OpenStore(t)
	ctx := context.Background()
	enabled := true
	freq := "* * * * *"
	if _, err := st.UpdateInstanceSettings(ctx, store.InstanceSettingsPatch{
		IsAutoUpdateEnabled: &enabled, AutoUpdateFrequency: &freq,
	}); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Store: st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	minute := time.Now().Truncate(time.Minute)

	setUpdaterEnv(t, "http://127.0.0.1:1")
	r.runAutoUpdate(ctx, minute)
	got, err := st.GetInstanceSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.AutoUpdateLastStatus != "failed" || !strings.Contains(got.AutoUpdateLastMessage, "updater helper unreachable") {
		t.Fatalf("helper-down status = %q %q, want visible failed", got.AutoUpdateLastStatus, got.AutoUpdateLastMessage)
	}

	// Stuck running + helper recreating record -> finished on next tick,
	// even though that tick is not a scheduled minute boundary match for a
	// fresh claim (reconcile runs before the frequency check).
	if err := st.SetAutoUpdateStatus(ctx, "running", "pulled ghcr.io/foisalislambd/dockfin:next, recreating containers via updater helper"); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/status" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"status":"recreating","image":"ghcr.io/foisalislambd/dockfin:next","log":"pull log","at":"` +
			time.Now().UTC().Format(time.RFC3339) + `"}`))
	}))
	defer ts.Close()
	setUpdaterEnv(t, ts.URL)
	r.runAutoUpdate(ctx, minute.Add(time.Minute))
	got, err = st.GetInstanceSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.AutoUpdateLastStatus != "finished" || !strings.Contains(got.AutoUpdateLastMessage, "updated to ghcr.io/foisalislambd/dockfin:next via updater helper") {
		t.Fatalf("reconciled status = %q %q, want finished", got.AutoUpdateLastStatus, got.AutoUpdateLastMessage)
	}
}
