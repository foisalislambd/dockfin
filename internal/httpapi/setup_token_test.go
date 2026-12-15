package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dockfin/dockfin/internal/config"
	"github.com/dockfin/dockfin/internal/testkit"
)

// TestSetupTokenFirstRegister covers the first-register race gate:
// with DOCKFIN_SETUP_TOKEN set, the first account needs the token;
// after that the token is irrelevant even if registration is re-enabled.
func TestSetupTokenFirstRegister(t *testing.T) {
	t.Chdir(t.TempDir())
	st := testkit.OpenStore(t)
	api := &API{
		Cfg: &config.Config{
			Env: "development", PublicURL: "http://127.0.0.1:8000",
			MasterKey: "test-master-key-for-integration-32b!", SessionTTL: time.Hour,
			SetupToken: "correct-setup-token-value",
		},
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(api.Router())
	t.Cleanup(srv.Close)

	post := func(path string, body any) (*http.Response, map[string]any) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.Post(srv.URL+path, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		var parsed map[string]any
		_ = json.Unmarshal(raw, &parsed)
		return res, parsed
	}
	status := func() map[string]any {
		t.Helper()
		res, err := http.Get(srv.URL + "/api/v1/auth/registration")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var parsed map[string]any
		if err := json.NewDecoder(res.Body).Decode(&parsed); err != nil {
			t.Fatal(err)
		}
		return parsed
	}

	if got := status(); got["setup_token_required"] != true || got["registration_enabled"] != true {
		t.Fatalf("initial registration status: %v", got)
	}

	// Missing token -> 403 with machine-readable code.
	res, parsed := post("/api/v1/auth/register", map[string]string{
		"email": "owner@example.com", "name": "Owner", "password": "password12345",
	})
	if res.StatusCode != http.StatusForbidden || parsed["code"] != "setup_token_required" {
		t.Fatalf("missing setup token: %d %v", res.StatusCode, parsed)
	}
	// Wrong token -> same 403.
	res, parsed = post("/api/v1/auth/register", map[string]string{
		"email": "owner@example.com", "name": "Owner", "password": "password12345",
		"setup_token": "wrong-setup-token-value",
	})
	if res.StatusCode != http.StatusForbidden || parsed["code"] != "setup_token_required" {
		t.Fatalf("wrong setup token: %d %v", res.StatusCode, parsed)
	}
	// Correct token -> 201, cookie session, no token in JSON.
	res, parsed = post("/api/v1/auth/register", map[string]string{
		"email": "owner@example.com", "name": "Owner", "password": "password12345",
		"setup_token": "correct-setup-token-value",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("correct setup token: %d %v", res.StatusCode, parsed)
	}
	if _, leaked := parsed["token"]; leaked {
		t.Fatal("register response must not contain a session token")
	}
	_ = sessionTokenFromCookies(t, res)

	if got := status(); got["setup_token_required"] != false {
		t.Fatalf("setup token still required after first user: %v", got)
	}

	// Login response also carries no token.
	res, parsed = post("/api/v1/auth/login", map[string]string{
		"email": "owner@example.com", "password": "password12345",
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("login: %d %v", res.StatusCode, parsed)
	}
	if _, leaked := parsed["token"]; leaked {
		t.Fatal("login response must not contain a session token")
	}
	_ = sessionTokenFromCookies(t, res)

	// Admin re-enables registration: second account needs no setup token.
	if err := st.SetRegistrationEnabled(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	res, parsed = post("/api/v1/auth/register", map[string]string{
		"email": "second@example.com", "name": "Second", "password": "password12345",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("second register without setup token: %d %v", res.StatusCode, parsed)
	}
}
