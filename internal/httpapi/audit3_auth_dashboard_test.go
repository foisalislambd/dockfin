package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dockfin/dockfin/internal/config"
	"github.com/dockfin/dockfin/internal/testkit"
)

// Audit-3 (auth/dashboard) regression tests.

func TestAudit3DecodeJSONTrailingData(t *testing.T) {
	for _, body := range []string{`{} {}`, `{"a":1} garbage`, `{} []`} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		var v map[string]any
		if err := decodeJSON(r, &v); err == nil {
			t.Fatalf("trailing data accepted: %q", body)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{\"a\":1}\n  "))
	var v map[string]any
	if err := decodeJSON(r, &v); err != nil {
		t.Fatalf("clean body rejected: %v", err)
	}
}

func TestAudit3NotificationConfigGuards(t *testing.T) {
	// Unknown keys are reported (gotify "server" vs "server_url").
	unknown := unknownNotificationConfigKeys("gotify", map[string]any{"server": "https://x", "token": "t"})
	if len(unknown) != 1 || unknown[0] != "server" {
		t.Fatalf("unknown keys: %v", unknown)
	}
	// Redaction drops unknown keys and never echoes non-objects.
	red := redactNotificationConfig("webhook", `{"url":"https://h/secret","evil":"leak-me","headers":{"Authorization":"Bearer x"}}`)
	if strings.Contains(red, "leak-me") || strings.Contains(red, "secret") || strings.Contains(red, "Bearer") {
		t.Fatalf("redaction leaked: %s", red)
	}
	if got := redactNotificationConfig("webhook", `"just-a-string-secret"`); strings.Contains(got, "just-a-string") {
		t.Fatalf("non-object config echoed: %s", got)
	}
	// secrets_configured names only.
	names := notificationSecretsConfigured("webhook", `{"url":"https://h/s","headers":{"A":"b"}}`)
	if len(names) != 2 {
		t.Fatalf("secrets configured: %v", names)
	}
	// URL shape validation.
	for _, bad := range []string{"", "ftp://x", "https://", "http://exa mple.com", "https://x:99999/"} {
		if validNotifyURL(bad, false) {
			t.Fatalf("bad URL accepted: %q", bad)
		}
	}
	if validNotifyURL("https://user:pass@gotify.example.com", true) ||
		validNotifyURL("https://gotify.example.com/?q=1", true) {
		t.Fatal("base URL with credentials/query accepted")
	}
	if !validNotifyURL("https://gotify.example.com:8443/base", true) {
		t.Fatal("valid base URL rejected")
	}
	// Enabled-config validation: bad recipients / priority.
	if err := validateNotificationConfig("email", json.RawMessage(
		`{"use_instance_email_settings":true,"recipients":"a@example.com, not-an-email"}`)); err == nil {
		t.Fatal("invalid email recipient accepted")
	}
	if err := validateNotificationConfig("gotify", json.RawMessage(
		`{"server_url":"https://g.example.com","token":"t","priority":99}`)); err == nil {
		t.Fatal("gotify priority 99 accepted")
	}
	if err := validateNotificationConfig("ntfy", json.RawMessage(
		`{"topic":"alerts","server_url":"https://user:pass@ntfy.example.com"}`)); err == nil {
		t.Fatal("ntfy server URL with credentials accepted")
	}
}

func TestAudit3AlertRulesSensitiveForAPITokens(t *testing.T) {
	if apiTokenAllows([]string{"read"}, http.MethodGet, "/api/v1/alert-rules") {
		t.Fatal("plain read token must not list alert rules")
	}
	if !apiTokenAllows([]string{"read:sensitive"}, http.MethodGet, "/api/v1/alert-rules") {
		t.Fatal("read:sensitive token should list alert rules")
	}
}

// Writes must never echo stored plaintext (keep_value / unlock / shared
// upsert bypassed the step-up + audit reveal gate), and a blank/omitted
// notification secret must keep the saved value.
func TestAudit3WritesDoNotEchoSecrets(t *testing.T) {
	t.Chdir(t.TempDir())
	st := testkit.OpenStore(t)
	api := &API{
		Cfg: &config.Config{
			Env: "development", PublicURL: "http://127.0.0.1:8000",
			MasterKey: "test-master-key-for-integration-32b!", SessionTTL: time.Hour,
		},
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(api.Router())
	t.Cleanup(srv.Close)
	token := registerOwner(t, srv.Client(), srv.URL)
	teamID := mustTeam(t, st, "owner@example.com")
	ctx := context.Background()
	_, env, err := st.CreateProject(ctx, teamID, "p", "")
	if err != nil {
		t.Fatal(err)
	}
	app := mustApp(t, st, teamID, env.ID, "web")

	do := func(method, path string, body any) (int, map[string]any, string, http.Header) {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, srv.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		var parsed map[string]any
		_ = json.Unmarshal(raw, &parsed)
		return res.StatusCode, parsed, string(raw), res.Header
	}

	code, ev, raw, _ := do(http.MethodPost, "/api/v1/env-vars", map[string]any{
		"resource_type": "application", "resource_id": app.ID.String(),
		"key": "API_SECRET", "value": "s3cret-value-123",
	})
	if code != http.StatusOK || strings.Contains(raw, "s3cret-value-123") {
		t.Fatalf("upsert echoed secret: %d %s", code, raw)
	}
	varID, _ := ev["id"].(string)

	// keep_value upsert returns the stored row — must stay masked.
	code, _, raw, _ = do(http.MethodPost, "/api/v1/env-vars", map[string]any{
		"resource_type": "application", "resource_id": app.ID.String(),
		"key": "API_SECRET", "keep_value": true,
	})
	if code != http.StatusOK || strings.Contains(raw, "s3cret-value-123") {
		t.Fatalf("keep_value echoed secret: %d %s", code, raw)
	}
	// Lock then unlock: neither response may carry plaintext.
	for _, locked := range []bool{true, false} {
		code, _, raw, _ = do(http.MethodPost, "/api/v1/env-vars/"+varID+"/lock",
			map[string]any{"locked": locked})
		if code != http.StatusOK || strings.Contains(raw, "s3cret-value-123") {
			t.Fatalf("lock=%v echoed secret: %d %s", locked, code, raw)
		}
	}
	// Shared env upsert likewise.
	code, _, raw, _ = do(http.MethodPost, "/api/v1/shared-env-vars", map[string]any{
		"scope_type": "team", "key": "SHARED_SECRET", "value": "shared-s3cret-456",
	})
	if code != http.StatusOK || strings.Contains(raw, "shared-s3cret-456") {
		t.Fatalf("shared upsert echoed secret: %d %s", code, raw)
	}

	// Notification webhook: save, then re-save blank (UI round-trip) and
	// omitted; the stored URL must survive both, list stays redacted but
	// reports secrets_configured, and unknown keys are rejected.
	code, _, raw, hdr := do(http.MethodPut, "/api/v1/notifications/webhook", map[string]any{
		"enabled": true,
		"config":  map[string]any{"url": "https://hooks.example.com/secret-path", "headers": map[string]any{}},
		"events":  []string{"deployment_failed"},
	})
	if code != http.StatusOK || strings.Contains(raw, "secret-path") {
		t.Fatalf("webhook save: %d %s", code, raw)
	}
	if hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("notification save cache header: %q", hdr.Get("Cache-Control"))
	}
	for _, cfg := range []map[string]any{
		{"url": "", "headers": map[string]any{}},
		{"headers": map[string]any{}},
	} {
		code, _, raw, _ = do(http.MethodPut, "/api/v1/notifications/webhook", map[string]any{
			"enabled": true, "config": cfg, "events": []string{"deployment_failed"},
		})
		if code != http.StatusOK {
			t.Fatalf("webhook re-save blank/omitted wiped or failed: %d %s", code, raw)
		}
	}
	code, list, raw, hdr := do(http.MethodGet, "/api/v1/notifications", nil)
	if code != http.StatusOK || strings.Contains(raw, "secret-path") {
		t.Fatalf("notification list leaked: %d %s", code, raw)
	}
	if hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("notification list cache header: %q", hdr.Get("Cache-Control"))
	}
	found := false
	for _, n := range list["notifications"].([]any) {
		row := n.(map[string]any)
		if row["channel"] == "webhook" {
			for _, s := range row["secrets_configured"].([]any) {
				if s == "url" {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatalf("secrets_configured missing url: %s", raw)
	}
	// Stored value really survived (decrypt via store).
	setting, err := st.GetNotificationSetting(ctx, teamID, "webhook")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := st.Box.DecryptString(setting.ConfigEnc)
	if err != nil || !strings.Contains(plain, "secret-path") {
		t.Fatalf("stored webhook URL lost: %v %s", err, plain)
	}
	// Unknown config key rejected with the key named.
	code, _, raw, _ = do(http.MethodPut, "/api/v1/notifications/gotify", map[string]any{
		"enabled": false,
		"config":  map[string]any{"server": "https://gotify.example.com", "token": "t"},
	})
	if code != http.StatusBadRequest || !strings.Contains(raw, "server") {
		t.Fatalf("unknown gotify key: %d %s", code, raw)
	}
	// Non-object config rejected.
	code, _, raw, _ = do(http.MethodPut, "/api/v1/notifications/webhook", map[string]any{
		"enabled": false, "config": "https://hooks.example.com/secret-path",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("non-object config: %d %s", code, raw)
	}
}
