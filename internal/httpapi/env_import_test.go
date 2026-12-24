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

func TestEnvImportExportFavoritesAlerts(t *testing.T) {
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
	proj, env, err := st.CreateProject(ctx, teamID, "p", "")
	if err != nil {
		t.Fatal(err)
	}
	app := mustApp(t, st, teamID, env.ID, "web")

	do := func(method, path string, body any) (int, map[string]any, string) {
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
		return res.StatusCode, parsed, string(raw)
	}
	envBody := func(content, mode string, dry bool) map[string]any {
		return map[string]any{
			"resource_type": "application", "resource_id": app.ID.String(),
			"content": content, "mode": mode, "dry_run": dry,
		}
	}

	// Seed one var + one locked var.
	if code, _, raw := do(http.MethodPost, "/api/v1/env-vars", map[string]any{
		"resource_type": "application", "resource_id": app.ID.String(),
		"key": "DATABASE_URL", "value": "postgres://old",
	}); code != http.StatusOK {
		t.Fatalf("seed: %d %s", code, raw)
	}
	code, locked, raw := do(http.MethodPost, "/api/v1/env-vars", map[string]any{
		"resource_type": "application", "resource_id": app.ID.String(),
		"key": "LOCKED_SECRET", "value": "locked-value", "is_locked": true,
	})
	if code != http.StatusOK {
		t.Fatalf("seed locked: %d %s", code, raw)
	}
	_ = locked

	content := "# migration\n" +
		"export NEXT_PUBLIC_API_URL=https://api.example.com\n" +
		"DATABASE_URL = postgres://new\n" +
		"LOCKED_SECRET=hacked\n" +
		"NEW_KEY='quoted value'\n"

	// Dry-run preview: diff counts + keys, no values, nothing written.
	code, preview, raw := do(http.MethodPost, "/api/v1/env-vars/import", envBody(content, "overwrite", true))
	if code != http.StatusOK {
		t.Fatalf("preview: %d %s", code, raw)
	}
	if preview["created"] != float64(2) || preview["updated"] != float64(1) ||
		preview["skipped_locked"] != float64(1) || preview["total"] != float64(4) {
		t.Fatalf("preview counts: %s", raw)
	}
	if strings.Contains(raw, "postgres://new") || strings.Contains(raw, "hacked") {
		t.Fatalf("preview leaked values: %s", raw)
	}
	vars, err := st.ListEnvVars(ctx, teamID, "application", app.ID, true)
	if err != nil || len(vars) != 2 {
		t.Fatalf("dry run wrote vars: %v %d", err, len(vars))
	}

	// Skip mode keeps the existing DATABASE_URL.
	code, skipped, raw := do(http.MethodPost, "/api/v1/env-vars/import", envBody(content, "skip", false))
	if code != http.StatusOK || skipped["skipped"] != float64(1) || skipped["created"] != float64(2) {
		t.Fatalf("skip import: %d %s", code, raw)
	}
	// Overwrite mode updates it; locked stays untouched.
	code, applied, raw := do(http.MethodPost, "/api/v1/env-vars/import", envBody(content, "overwrite", false))
	if code != http.StatusOK || applied["updated"] != float64(1) || applied["unchanged"] != float64(2) {
		t.Fatalf("overwrite import: %d %s", code, raw)
	}
	vars, _ = st.ListEnvVars(ctx, teamID, "application", app.ID, true)
	byKey := map[string]struct {
		value     string
		buildtime bool
	}{}
	for _, v := range vars {
		byKey[v.Key] = struct {
			value     string
			buildtime bool
		}{v.Value, v.IsBuildtime}
	}
	if byKey["DATABASE_URL"].value != "postgres://new" {
		t.Fatalf("DATABASE_URL=%q", byKey["DATABASE_URL"].value)
	}
	if byKey["LOCKED_SECRET"].value != "locked-value" {
		t.Fatal("locked var overwritten by import")
	}
	if !byKey["NEXT_PUBLIC_API_URL"].buildtime {
		t.Fatal("NEXT_PUBLIC_* not marked buildtime on import")
	}
	if byKey["NEW_KEY"].value != "quoted value" {
		t.Fatalf("NEW_KEY=%q", byKey["NEW_KEY"].value)
	}

	// is_buildtime=false forces the flag off; same-value flag fix counts
	// as an update.
	body := envBody("NEXT_PUBLIC_API_URL=https://api.example.com\n", "overwrite", false)
	body["is_buildtime"] = false
	code, forced, raw := do(http.MethodPost, "/api/v1/env-vars/import", body)
	if code != http.StatusOK || forced["updated"] != float64(1) {
		t.Fatalf("force buildtime off: %d %s", code, raw)
	}
	vars, _ = st.ListEnvVars(ctx, teamID, "application", app.ID, true)
	for _, v := range vars {
		if v.Key == "NEXT_PUBLIC_API_URL" && v.IsBuildtime {
			t.Fatal("is_buildtime=false not honored")
		}
	}

	// Invalid content + oversize are rejected without echoing values.
	if code, _, _ := do(http.MethodPost, "/api/v1/env-vars/import", envBody("not a line!!\n", "overwrite", false)); code != http.StatusBadRequest {
		t.Fatalf("invalid content status=%d", code)
	}
	if code, _, _ := do(http.MethodPost, "/api/v1/env-vars/import", envBody("A="+strings.Repeat("x", maxEnvImportBytes)+"\n", "overwrite", false)); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize status=%d", code)
	}

	// Export: plaintext for non-locked, locked excluded + counted.
	code, exported, raw := do(http.MethodGet,
		"/api/v1/env-vars/export?resource_type=application&resource_id="+app.ID.String(), nil)
	if code != http.StatusOK {
		t.Fatalf("export: %d %s", code, raw)
	}
	text, _ := exported["content"].(string)
	if !strings.Contains(text, "DATABASE_URL=postgres://new") || strings.Contains(text, "locked-value") {
		t.Fatalf("export content wrong: %q", text)
	}
	if exported["locked_skipped"] != float64(1) {
		t.Fatalf("locked_skipped: %s", raw)
	}

	// Shared vars import/export (team scope).
	code, sharedRes, raw := do(http.MethodPost, "/api/v1/shared-env-vars/import", map[string]any{
		"scope_type": "team", "content": "SHARED_A=1\nSHARED_B=2\n", "mode": "overwrite",
	})
	if code != http.StatusOK || sharedRes["created"] != float64(2) {
		t.Fatalf("shared import: %d %s", code, raw)
	}
	code, sharedExp, raw := do(http.MethodGet, "/api/v1/shared-env-vars/export?scope_type=team", nil)
	if code != http.StatusOK || !strings.Contains(sharedExp["content"].(string), "SHARED_A=1") {
		t.Fatalf("shared export: %d %s", code, raw)
	}

	// Favorites toggle/list.
	code, fav, raw := do(http.MethodPost, "/api/v1/favorites/toggle", map[string]any{
		"resource_type": "application", "resource_id": app.ID.String(),
	})
	if code != http.StatusOK || fav["starred"] != true {
		t.Fatalf("star: %d %s", code, raw)
	}
	if code, _, raw := do(http.MethodPost, "/api/v1/favorites/toggle", map[string]any{
		"resource_type": "project", "resource_id": proj.ID.String(), "starred": true,
	}); code != http.StatusOK {
		t.Fatalf("star project: %d %s", code, raw)
	}
	code, favs, raw := do(http.MethodGet, "/api/v1/favorites", nil)
	if code != http.StatusOK {
		t.Fatalf("list favorites: %d %s", code, raw)
	}
	list, _ := favs["favorites"].([]any)
	if len(list) != 2 {
		t.Fatalf("favorites=%s", raw)
	}
	if code, fav, _ := do(http.MethodPost, "/api/v1/favorites/toggle", map[string]any{
		"resource_type": "application", "resource_id": app.ID.String(),
	}); code != http.StatusOK || fav["starred"] != false {
		t.Fatalf("unstar: %d %v", code, fav)
	}

	// Alert rules CRUD + validation.
	code, rule, raw := do(http.MethodPost, "/api/v1/alert-rules", map[string]any{
		"name": "CPU high", "kind": "cpu", "threshold_percent": 90,
		"channels": []string{"gotify", "ntfy"}, "cooldown_minutes": 30,
	})
	if code != http.StatusCreated {
		t.Fatalf("create rule: %d %s", code, raw)
	}
	ruleID, _ := rule["id"].(string)
	if code, _, _ := do(http.MethodPost, "/api/v1/alert-rules", map[string]any{
		"name": "bad", "kind": "cpu",
	}); code != http.StatusBadRequest {
		t.Fatalf("cpu without threshold status=%d", code)
	}
	if code, _, _ := do(http.MethodPost, "/api/v1/alert-rules", map[string]any{
		"name": "bad", "kind": "container_down", "channels": []string{"nope"},
	}); code != http.StatusBadRequest {
		t.Fatalf("bad channel status=%d", code)
	}
	code, rules, raw := do(http.MethodGet, "/api/v1/alert-rules", nil)
	if code != http.StatusOK || len(rules["alert_rules"].([]any)) != 1 {
		t.Fatalf("list rules: %d %s", code, raw)
	}
	if code, _, raw := do(http.MethodPut, "/api/v1/alert-rules/"+ruleID, map[string]any{
		"name": "CPU very high", "kind": "cpu", "threshold_percent": 95, "enabled": false,
	}); code != http.StatusOK {
		t.Fatalf("update rule: %d %s", code, raw)
	}
	if code, _, _ := do(http.MethodDelete, "/api/v1/alert-rules/"+ruleID, nil); code != http.StatusOK {
		t.Fatalf("delete rule status=%d", code)
	}

	// Gotify/ntfy channel config: saved, secrets redacted on read,
	// blank secret on re-save keeps the stored one.
	if code, _, raw := do(http.MethodPut, "/api/v1/notifications/gotify", map[string]any{
		"enabled": true,
		"config":  map[string]any{"server_url": "https://gotify.example.com", "token": "gotify-secret"},
		"events":  []string{"alert_firing"},
	}); code != http.StatusOK {
		t.Fatalf("save gotify: %d %s", code, raw)
	}
	if code, _, raw := do(http.MethodPut, "/api/v1/notifications/ntfy", map[string]any{
		"enabled": true,
		"config":  map[string]any{"server_url": "https://ntfy.sh", "topic": "dockfin-x", "token": "ntfy-secret"},
		"events":  []string{"alert_firing"},
	}); code != http.StatusOK {
		t.Fatalf("save ntfy: %d %s", code, raw)
	}
	code, notifs, raw := do(http.MethodGet, "/api/v1/notifications", nil)
	if code != http.StatusOK {
		t.Fatalf("list notifications: %d %s", code, raw)
	}
	if strings.Contains(raw, "gotify-secret") || strings.Contains(raw, "ntfy-secret") {
		t.Fatalf("notification secrets leaked: %s", raw)
	}
	if len(notifs["notifications"].([]any)) != 8 {
		t.Fatalf("expected 8 channels: %s", raw)
	}

	// Delivery history endpoint (empty is fine).
	if code, deliveries, raw := do(http.MethodGet, "/api/v1/notifications/deliveries", nil); code != http.StatusOK {
		t.Fatalf("deliveries: %d %s", code, raw)
	} else if _, ok := deliveries["deliveries"]; !ok {
		t.Fatalf("deliveries shape: %s", raw)
	}
}
