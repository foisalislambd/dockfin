package notify

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSendGotify(t *testing.T) {
	var path, key string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		key = r.Header.Get("X-Gotify-Key")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		if strings.Contains(r.URL.String(), "secret-token") {
			t.Error("token leaked into URL")
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	policy := URLPolicy{AllowLocalhost: true}
	ev := Event{Type: "alert_firing", Title: "Alert firing: CPU", Message: "CPU is 95%", Critical: true}
	if err := SendGotify(t.Context(), GotifyConfig{ServerURL: srv.URL + "/", Token: "secret-token"}, ev, policy); err != nil {
		t.Fatal(err)
	}
	if path != "/message" || key != "secret-token" {
		t.Fatalf("path=%q key set=%v", path, key != "")
	}
	if body["title"] != ev.Title || body["message"] != ev.Message || body["priority"] != float64(8) {
		t.Fatalf("body=%v", body)
	}
	if err := SendGotify(t.Context(), GotifyConfig{ServerURL: srv.URL}, ev, policy); err == nil {
		t.Fatal("missing token accepted")
	}
	if err := SendGotify(t.Context(), GotifyConfig{ServerURL: "http://169.254.169.254", Token: "x"}, ev, policy); err == nil {
		t.Fatal("metadata server accepted")
	}
}

func TestSendNtfy(t *testing.T) {
	var path, title, priority, auth, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		title = r.Header.Get("Title")
		priority = r.Header.Get("Priority")
		auth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	policy := URLPolicy{AllowLocalhost: true}
	ev := Event{Type: "alert_firing", Title: "Alert firing: CPU", Message: "CPU is 95%", Critical: true}
	cfg := NtfyConfig{ServerURL: srv.URL, Topic: "dockfin-alerts", Token: "tk_secret"}
	if err := SendNtfy(t.Context(), cfg, ev, policy); err != nil {
		t.Fatal(err)
	}
	if path != "/dockfin-alerts" || title != ev.Title || priority != "high" || auth != "Bearer tk_secret" || body != ev.Message {
		t.Fatalf("path=%q title=%q priority=%q auth set=%v body=%q", path, title, priority, auth != "", body)
	}
	for _, bad := range []string{"", "has space", "a/b", strings.Repeat("x", 65)} {
		if err := SendNtfy(t.Context(), NtfyConfig{ServerURL: srv.URL, Topic: bad}, ev, policy); err == nil {
			t.Fatalf("bad topic %q accepted", bad)
		}
	}
	if err := SendNtfy(t.Context(), NtfyConfig{ServerURL: "http://169.254.169.254", Topic: "x"}, ev, policy); err == nil {
		t.Fatal("metadata server accepted")
	}
}

func TestAlertEventsCriticalAndDefault(t *testing.T) {
	if !IsCritical("alert_firing") || IsCritical("alert_resolved") {
		t.Fatal("alert criticality wrong")
	}
	found := false
	for _, e := range DefaultEvents() {
		if e == "alert_firing" {
			found = true
		}
	}
	if !found {
		t.Fatal("alert_firing not in default events")
	}
}
