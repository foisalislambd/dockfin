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

// TestEnvVarMaskedListAndSingleReveal: list views carry has_value only;
// plaintext comes from the single-var reveal endpoint (manage-gated),
// and locked values are never revealed.
func TestEnvVarMaskedListAndSingleReveal(t *testing.T) {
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
	app := mustApp(t, st, teamID, env.ID, "app")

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

	code, ev, raw := do(http.MethodPost, "/api/v1/env-vars", map[string]any{
		"resource_type": "application", "resource_id": app.ID.String(),
		"key": "API_SECRET", "value": "s3cret-value",
	})
	if code != http.StatusOK {
		t.Fatalf("upsert env: %d %s", code, raw)
	}
	varID, _ := ev["id"].(string)
	if varID == "" || ev["has_value"] != true {
		t.Fatalf("upsert env response: %s", raw)
	}

	// Masked list: has_value true, no plaintext anywhere.
	code, _, raw = do(http.MethodGet, "/api/v1/env-vars?resource_type=application&resource_id="+app.ID.String(), nil)
	if code != http.StatusOK || strings.Contains(raw, "s3cret-value") || !strings.Contains(raw, `"has_value":true`) {
		t.Fatalf("masked list: %d %s", code, raw)
	}
	// Single reveal returns the value.
	code, revealed, raw := do(http.MethodGet, "/api/v1/env-vars/"+varID+"/value", nil)
	if code != http.StatusOK || revealed["value"] != "s3cret-value" {
		t.Fatalf("reveal: %d %s", code, raw)
	}
	// Locked: reveal refused, and list reveal=1 strips it too.
	code, _, raw = do(http.MethodPost, "/api/v1/env-vars/"+varID+"/lock", map[string]any{"locked": true})
	if code != http.StatusOK {
		t.Fatalf("lock: %d %s", code, raw)
	}
	code, _, raw = do(http.MethodGet, "/api/v1/env-vars/"+varID+"/value", nil)
	if code != http.StatusForbidden || strings.Contains(raw, "s3cret-value") {
		t.Fatalf("locked reveal: %d %s", code, raw)
	}
	code, _, raw = do(http.MethodGet, "/api/v1/env-vars?resource_type=application&resource_id="+app.ID.String()+"&reveal=1", nil)
	if code != http.StatusOK || strings.Contains(raw, "s3cret-value") {
		t.Fatalf("locked list reveal: %d %s", code, raw)
	}

	// Shared vars follow the same pattern.
	code, shared, raw := do(http.MethodPost, "/api/v1/shared-env-vars", map[string]any{
		"scope_type": "team", "key": "SHARED_SECRET", "value": "shared-s3cret",
	})
	if code != http.StatusOK {
		t.Fatalf("upsert shared: %d %s", code, raw)
	}
	sharedID, _ := shared["id"].(string)
	code, _, raw = do(http.MethodGet, "/api/v1/shared-env-vars?scope_type=team", nil)
	if code != http.StatusOK || strings.Contains(raw, "shared-s3cret") || !strings.Contains(raw, `"has_value":true`) {
		t.Fatalf("masked shared list: %d %s", code, raw)
	}
	code, revealed, raw = do(http.MethodGet, "/api/v1/shared-env-vars/"+sharedID+"/value", nil)
	if code != http.StatusOK || revealed["value"] != "shared-s3cret" {
		t.Fatalf("shared reveal: %d %s", code, raw)
	}
}
