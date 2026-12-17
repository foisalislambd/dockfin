package scheduler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dockfin/dockfin/internal/testkit"
)

func TestProbeUpdaterStates(t *testing.T) {
	t.Setenv("DOCKFIN_UPDATER_URL", "")
	if info := ProbeUpdater(context.Background()); info.State != "not_configured" || info.Healthy {
		t.Fatalf("not configured: %+v", info)
	}

	setUpdaterEnv(t, "http://127.0.0.1:1")
	if info := ProbeUpdater(context.Background()); info.State != "unreachable" || info.Healthy ||
		!strings.Contains(info.Message, "unreachable") {
		t.Fatalf("unreachable: %+v", info)
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+schedTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/healthz":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/status":
			_, _ = w.Write([]byte(`{"status":"idle","image":"ghcr.io/foisalislambd/dockfin:latest"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()
	setUpdaterEnv(t, ts.URL)
	info := ProbeUpdater(context.Background())
	if info.State != "healthy" || !info.Healthy || info.HelperStatus != "idle" {
		t.Fatalf("healthy: %+v", info)
	}
	if strings.Contains(info.Message, schedTestToken) {
		t.Fatal("probe message leaks token")
	}
}

func TestTriggerManualUpdateBusy(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ts.Close()
	setUpdaterEnv(t, ts.URL)
	autoUpdateInFlight.Store(true)
	defer autoUpdateInFlight.Store(false)
	if _, err := TriggerManualUpdate(context.Background(), nil); !errors.Is(err, ErrUpdateBusy) {
		t.Fatalf("err = %v, want ErrUpdateBusy", err)
	}
}

func TestTriggerManualUpdateHelperDownAndBusy409(t *testing.T) {
	st := testkit.OpenStore(t)
	ctx := context.Background()

	setUpdaterEnv(t, "http://127.0.0.1:1")
	if _, err := TriggerManualUpdate(ctx, st); !errors.Is(err, ErrUpdaterUnavailable) {
		t.Fatalf("down err = %v, want ErrUpdaterUnavailable", err)
	}
	got, err := st.GetInstanceSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.AutoUpdateLastStatus != "failed" || !strings.Contains(got.AutoUpdateLastMessage, "unreachable") {
		t.Fatalf("down status = %q %q", got.AutoUpdateLastStatus, got.AutoUpdateLastMessage)
	}

	// Healthy helper that answers 409 on /update: trigger is accepted,
	// then the busy outcome lands in the auto-update status.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/update" {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"status":"busy","error":"an update is already in progress"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ts.Close()
	setUpdaterEnv(t, ts.URL)
	image, err := TriggerManualUpdate(ctx, st)
	if err != nil || image == "" {
		t.Fatalf("trigger image=%q err=%v", image, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		got, err = st.GetInstanceSettings(ctx)
		if err == nil && got.AutoUpdateLastStatus == "failed" &&
			strings.Contains(got.AutoUpdateLastMessage, "already in progress") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("409 status never landed: %q %q", got.AutoUpdateLastStatus, got.AutoUpdateLastMessage)
}
