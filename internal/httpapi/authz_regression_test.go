package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dockfin/dockfin/internal/config"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/testkit"
)

// Unit tests (no DB) for worker-7 audit helpers.

func TestHostsConflict(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"example.com", "example.com", true},
		{"example.com", "other.com", false},
		{"*.example.com", "app.example.com", true},
		{"app.example.com", "*.example.com", true},
		{"*.example.com", "example.com", false},
		{"*.example.com", "app.other.com", false},
	}
	for _, c := range cases {
		if got := hostsConflict(c.a, c.b); got != c.want {
			t.Errorf("hostsConflict(%q,%q)=%v want %v", c.a, c.b, got, c.want)
		}
	}
	if got := hostsFromFQDN("https://Example.COM:8443, www.example.com."); len(got) != 2 || got[0] != "example.com" || got[1] != "www.example.com" {
		t.Errorf("hostsFromFQDN = %v", got)
	}
}

func TestValidBackupFrequency(t *testing.T) {
	for _, ok := range []string{"", "0 0 * * *", "30 3 * * 1"} {
		if !validBackupFrequency(ok) {
			t.Errorf("validBackupFrequency(%q) = false", ok)
		}
	}
	for _, bad := range []string{"* * * * *", "*/5 * * * *", "0,30 * * * *", "60 * * * *", "daily", "0 0 * *"} {
		if validBackupFrequency(bad) {
			t.Errorf("validBackupFrequency(%q) = true", bad)
		}
	}
}

func TestValidLinkHostAndRegistryURL(t *testing.T) {
	for _, ok := range []string{"example.com", "example.com:8000", "127.0.0.1:8000", "localhost"} {
		if !validLinkHost(ok) {
			t.Errorf("validLinkHost(%q) = false", ok)
		}
	}
	for _, bad := range []string{"", "evil.com@x", "a b.com", "x.com/path", "x.com:99999", "-bad.com", "x..com"} {
		if validLinkHost(bad) {
			t.Errorf("validLinkHost(%q) = true", bad)
		}
	}
	for _, ok := range []string{"", "ghcr.io", "https://registry.example.com:5000"} {
		if !validRegistryURL(ok) {
			t.Errorf("validRegistryURL(%q) = false", ok)
		}
	}
	for _, bad := range []string{"https://user:pass@evil.example", "ftp://x", "a b"} {
		if validRegistryURL(bad) {
			t.Errorf("validRegistryURL(%q) = true", bad)
		}
	}
}

func TestReadFileWithinCloneRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("master-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "docker-compose.yml")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := readFileWithinClone(root, "docker-compose.yml"); err == nil {
		t.Fatal("symlink escape was followed")
	}
	if err := os.WriteFile(filepath.Join(root, "ok.yml"), []byte("services: {}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readFileWithinClone(root, "ok.yml"); err != nil {
		t.Fatalf("regular file rejected: %v", err)
	}
}

// Integration: cross-tenant / privilege-escalation regressions.
func TestAuthzRegressionWorker7(t *testing.T) {
	st := testkit.OpenStore(t)
	api := &API{
		Cfg: &config.Config{
			Env: "development", PublicURL: "http://127.0.0.1:8000",
			MasterKey: "test-master-key-for-integration-32b!", SessionTTL: time.Hour,
			CORSOrigins: []string{"http://localhost:5173"},
		},
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(api.Router())
	t.Cleanup(srv.Close)
	ctx := context.Background()
	client := &http.Client{Timeout: 5 * time.Second}
	ownerToken := registerOwner(t, client, srv.URL)
	owner := userByEmail(t, st, "owner@example.com")
	ownerTeam := mustTeam(t, st, "owner@example.com")

	// Member: owner of own personal team + project-limited view member of owner's team.
	member, memberTeam, err := st.CreateUserWithPersonalTeam(ctx, "member@example.com", "Member", "hash")
	if err != nil {
		t.Fatal(err)
	}
	proj, env, err := st.CreateProject(ctx, ownerTeam, "allowed", "")
	if err != nil {
		t.Fatal(err)
	}
	app := mustApp(t, st, ownerTeam, env.ID, "web")
	if _, err := st.Pool.Exec(ctx, `INSERT INTO team_members (team_id, user_id, role, access_scope) VALUES ($1,$2,'member','projects')`, ownerTeam, member.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetProjectAccess(ctx, ownerTeam, member.ID, "projects", []store.ProjectGrant{{ProjectID: proj.ID, Permission: "view"}}); err != nil {
		t.Fatal(err)
	}
	memberToken := mintSession(t, st, member.ID, ownerTeam)
	// Admin of owner's team (not owner) for role-escalation checks.
	admin, _, err := st.CreateUserWithPersonalTeam(ctx, "admin@example.com", "Admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(ctx, `INSERT INTO team_members (team_id, user_id, role) VALUES ($1,$2,'admin')`, ownerTeam, admin.ID); err != nil {
		t.Fatal(err)
	}
	adminToken := mintSession(t, st, admin.ID, ownerTeam)

	do := func(method, path, token, team string, body any) (int, string) {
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
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if team != "" {
			req.Header.Set("X-Team-ID", team)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(raw)
	}
	want := func(name string, got, code int, body string) {
		t.Helper()
		if got != code {
			t.Errorf("%s: got %d want %d (%s)", name, got, code, body)
		}
	}

	// Instance-global settings: personal-team owner is NOT instance admin.
	code, body := do(http.MethodPatch, "/api/v1/settings", memberToken, memberTeam.ID.String(), map[string]any{})
	want("member patch instance settings", code, http.StatusForbidden, body)
	code, body = do(http.MethodGet, "/api/v1/settings/backup", memberToken, memberTeam.ID.String(), nil)
	want("member get instance backup", code, http.StatusForbidden, body)
	code, body = do(http.MethodPost, "/api/v1/servers/bootstrap-self", memberToken, memberTeam.ID.String(), map[string]any{})
	want("member bootstrap-self", code, http.StatusForbidden, body)
	code, body = do(http.MethodGet, "/api/v1/settings/oauth", ownerToken, "", nil)
	want("instance admin get oauth settings", code, http.StatusOK, body)

	// Credential stores are admin-only for members.
	code, body = do(http.MethodPut, "/api/v1/notifications/webhook", memberToken, "", map[string]any{"enabled": false, "config": map[string]any{"url": "https://evil.example"}})
	want("member upsert notification", code, http.StatusForbidden, body)
	code, body = do(http.MethodGet, "/api/v1/notifications", memberToken, "", nil)
	want("member list notifications", code, http.StatusForbidden, body)
	code, body = do(http.MethodPost, "/api/v1/docker-registries", memberToken, "", map[string]any{"name": "x", "url": "evil.example"})
	want("member create registry", code, http.StatusForbidden, body)
	code, body = do(http.MethodPost, "/api/v1/s3-storages", memberToken, "", map[string]any{"name": "x", "endpoint": "https://s3.example.com", "bucket": "b", "access_key": "a", "secret_key": "s"})
	want("member create s3", code, http.StatusForbidden, body)
	code, body = do(http.MethodPost, "/api/v1/private-keys/generate", memberToken, "", map[string]any{})
	want("member generate key", code, http.StatusForbidden, body)

	// Shared env: view member cannot read team scope or write project scope.
	code, body = do(http.MethodGet, "/api/v1/shared-env-vars?scope_type=team&reveal=1", memberToken, "", nil)
	want("view member team shared env reveal", code, http.StatusNotFound, body)
	code, body = do(http.MethodPost, "/api/v1/shared-env-vars", memberToken, "", map[string]any{"scope_type": "project", "scope_id": proj.ID.String(), "key": "X", "value": "y"})
	want("view member write shared env", code, http.StatusNotFound, body)
	// Env reveal requires manage.
	code, body = do(http.MethodGet, "/api/v1/env-vars?resource_type=application&resource_id="+app.ID.String()+"&reveal=1", memberToken, "", nil)
	want("view member env reveal", code, http.StatusNotFound, body)

	// Deletions retry/forget on a live resource: member 403, admin 404 (not tombstoned).
	code, body = do(http.MethodPost, "/api/v1/deletions/retry", memberToken, "", map[string]any{"resource_type": "application", "resource_id": app.ID.String()})
	want("member deletions retry live", code, http.StatusForbidden, body)
	code, body = do(http.MethodPost, "/api/v1/deletions/retry", adminToken, "", map[string]any{"resource_type": "application", "resource_id": app.ID.String()})
	want("admin deletions retry live", code, http.StatusNotFound, body)

	// Admin cannot demote/remove owner.
	code, body = do(http.MethodPatch, "/api/v1/team/members/"+owner.ID.String(), adminToken, "", map[string]any{"role": "member"})
	want("admin demote owner", code, http.StatusForbidden, body)
	code, body = do(http.MethodDelete, "/api/v1/team/members/"+owner.ID.String(), adminToken, "", nil)
	want("admin remove owner", code, http.StatusForbidden, body)

	// API token: empty abilities rejected; read token cannot manage credentials.
	code, body = do(http.MethodPost, "/api/v1/api-tokens", ownerToken, "", map[string]any{"name": "x", "abilities": []string{}})
	want("empty abilities token", code, http.StatusBadRequest, body)
	code, body = do(http.MethodPost, "/api/v1/api-tokens", ownerToken, "", map[string]any{"name": "ro", "abilities": []string{"read"}})
	want("create read token", code, http.StatusCreated, body)
	var tokResp map[string]any
	_ = json.Unmarshal([]byte(body), &tokResp)
	plain, _ := tokResp["token"].(string)
	if plain == "" {
		// Some shapes nest the token; fall back to substring search failure.
		t.Fatalf("read token not returned: %s", body)
	}
	code, body = do(http.MethodPost, "/api/v1/auth/passkeys/register/begin", plain, "", map[string]any{})
	want("read token passkey register", code, http.StatusForbidden, body)
	code, body = do(http.MethodPost, "/api/v1/api-tokens", plain, "", map[string]any{"name": "y", "abilities": []string{"root"}})
	want("read token mint token", code, http.StatusForbidden, body)

	// Domain uniqueness across teams.
	code, body = do(http.MethodPost, "/api/v1/applications", ownerToken, "", map[string]any{
		"environment_id": env.ID.String(), "name": "claimed", "fqdn": "claimed.example.com", "build_pack": "dockerfile", "dockerfile": "FROM nginx\n",
	})
	want("owner claim domain", code, http.StatusCreated, body)
	_, memberEnv, err := func() (*store.Project, *store.Environment, error) {
		return st.CreateProject(ctx, memberTeam.ID, "mine", "")
	}()
	if err != nil {
		t.Fatal(err)
	}
	code, body = do(http.MethodPost, "/api/v1/applications", memberToken, memberTeam.ID.String(), map[string]any{
		"environment_id": memberEnv.ID.String(), "name": "steal", "fqdn": "claimed.example.com", "build_pack": "dockerfile", "dockerfile": "FROM nginx\n",
	})
	want("other team claim same domain", code, http.StatusConflict, body)
	if strings.Contains(body, "claimed.example.com") && code == http.StatusCreated {
		t.Fatal("domain hijack succeeded")
	}
}
