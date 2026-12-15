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
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/testkit"
	"github.com/google/uuid"
)

// Unit: route classification for project grants (deploy != write/delete).
func TestProjectACLAction(t *testing.T) {
	id := uuid.NewString()
	cases := []struct {
		method, path string
		want         store.AccessAction
	}{
		{"GET", "/api/v1/applications/" + id, store.ActionRead},
		{"HEAD", "/api/v1/services/" + id + "/logs/stream", store.ActionRead},
		{"POST", "/api/v1/applications/" + id + "/deploy", store.ActionDeploy},
		{"POST", "/api/v1/applications/" + id + "/rollback", store.ActionDeploy},
		{"POST", "/api/v1/applications/" + id + "/start", store.ActionDeploy},
		{"POST", "/api/v1/services/" + id + "/stop", store.ActionDeploy},
		{"POST", "/api/v1/services/" + id + "/restart", store.ActionDeploy},
		{"POST", "/api/v1/deployments/" + id + "/cancel", store.ActionDeploy},
		{"POST", "/api/v1/applications/" + id + "/previews/deploy", store.ActionDeploy},
		{"PATCH", "/api/v1/applications/" + id, store.ActionWrite},
		{"POST", "/api/v1/applications/" + id + "/backups", store.ActionWrite},
		{"POST", "/api/v1/applications/" + id + "/webhook-secret", store.ActionWrite},
		{"PUT", "/api/v1/applications/" + id + "/files/content", store.ActionWrite},
		{"POST", "/api/v1/services/" + id + "/domains", store.ActionWrite},
		{"DELETE", "/api/v1/applications/" + id, store.ActionDelete},
		{"DELETE", "/api/v1/services/" + id + "/domains/" + uuid.NewString(), store.ActionDelete},
	}
	for _, c := range cases {
		if got := projectACLAction(c.method, c.path); got != c.want {
			t.Errorf("projectACLAction(%s %s) = %v, want %v", c.method, c.path, got, c.want)
		}
	}
	// Deploy grant semantics against the classifier's actions.
	scope := store.AccessScope{Grants: map[uuid.UUID]string{}}
	proj := uuid.New()
	scope.Grants[proj] = "deploy"
	if !scope.AllowsAction(proj, store.ActionDeploy) || !scope.AllowsAction(proj, store.ActionRead) {
		t.Error("deploy grant must read + deploy")
	}
	if scope.AllowsAction(proj, store.ActionWrite) || scope.AllowsAction(proj, store.ActionDelete) {
		t.Error("deploy grant must not write or delete")
	}
}

// Unit: only normalizable hosts are claimed; the rest stay handler-checked.
func TestClaimableHosts(t *testing.T) {
	got := claimableHosts("https://Example.COM:8443, www.example.com., localhost, *.example.org, bad_host.example.com")
	want := []string{"example.com", "www.example.com", "*.example.org"}
	if len(got) != len(want) {
		t.Fatalf("claimableHosts = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("claimableHosts = %v, want %v", got, want)
		}
	}
	if got := claimableHosts(""); len(got) != 0 {
		t.Errorf("claimableHosts(\"\") = %v", got)
	}
}

// Integration: sentinel decrypt, instance-admin flag + zero-admin fallback,
// domain claim conflict/release, deploy-grant middleware.
func TestIntegrationWiring(t *testing.T) {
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

	// Instance admin: first registered user carries the flag.
	if ok, err := st.IsInstanceAdmin(ctx, owner.ID); err != nil || !ok {
		t.Fatalf("owner IsInstanceAdmin = %v, %v", ok, err)
	}
	code, body := do(http.MethodGet, "/api/v1/settings/oauth", ownerToken, "", nil)
	want("flagged instance admin", code, http.StatusOK, body)

	// Zero-admin fallback: clear the flag; oldest-team owner still passes,
	// a personal-team owner of a younger team does not.
	member, _, err := st.CreateUserWithPersonalTeam(ctx, "member@example.com", "Member", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(ctx, `UPDATE users SET is_instance_admin = FALSE`); err != nil {
		t.Fatal(err)
	}
	code, body = do(http.MethodGet, "/api/v1/settings/oauth", ownerToken, "", nil)
	want("zero-admin fallback oldest owner", code, http.StatusOK, body)
	memberToken := mintSession(t, st, member.ID, ownerTeam)
	if _, err := st.Pool.Exec(ctx, `INSERT INTO team_members (team_id, user_id, role, access_scope) VALUES ($1,$2,'member','projects')`, ownerTeam, member.ID); err != nil {
		t.Fatal(err)
	}
	code, body = do(http.MethodGet, "/api/v1/settings/oauth", memberToken, ownerTeam.String(), nil)
	want("zero-admin fallback member denied", code, http.StatusForbidden, body)
	// Restore flag: fallback must no longer grant anyone else.
	if err := st.SetInstanceAdmin(ctx, owner.ID, true); err != nil {
		t.Fatal(err)
	}

	// Sentinel: token stored encrypted, plaintext presented by sentinel.
	server, err := st.CreateServer(ctx, ownerTeam, nil, "srv", "", "203.0.113.10", "root", 22, "traefik")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetServerOpsSettings(ctx, ownerTeam, server.ID, store.ServerOpsSettings{
		SentinelEnabled: true, SentinelToken: "sentinel-secret-token",
	}); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := st.Pool.QueryRow(ctx, `SELECT COALESCE(sentinel_token,'') FROM server_settings WHERE server_id=$1`, server.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == "sentinel-secret-token" || stored == "" {
		t.Fatalf("sentinel token not encrypted at rest: %q", stored)
	}
	code, body = do(http.MethodPost, "/api/v1/sentinel/metrics", "", "", map[string]any{
		"server_id": server.ID.String(), "token": "sentinel-secret-token", "cpu_percent": 1.5,
	})
	want("sentinel metrics encrypted token", code, http.StatusAccepted, body)
	code, body = do(http.MethodPost, "/api/v1/sentinel/metrics", "", "", map[string]any{
		"server_id": server.ID.String(), "token": "wrong", "cpu_percent": 1.5,
	})
	want("sentinel metrics wrong token", code, http.StatusUnauthorized, body)
	code, body = do(http.MethodPost, "/api/v1/sentinel/traffic", "", "", map[string]any{
		"server_id": server.ID.String(), "token": "sentinel-secret-token", "lines": []string{},
	})
	if code == http.StatusUnauthorized {
		t.Errorf("sentinel traffic encrypted token rejected: %d %s", code, body)
	}

	// Domain claims: second app with same FQDN conflicts; claim row exists.
	proj, env, err := st.CreateProject(ctx, ownerTeam, "allowed", "")
	if err != nil {
		t.Fatal(err)
	}
	appBody := func(name string) map[string]any {
		return map[string]any{
			"name": name, "environment_id": env.ID.String(), "build_pack": "dockerimage",
			"docker_registry_image_name": "nginx", "fqdn": "https://claimed.example.com",
		}
	}
	code, body = do(http.MethodPost, "/api/v1/applications", ownerToken, "", appBody("one"))
	want("create app with fqdn", code, http.StatusCreated, body)
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil || created.ID == "" {
		t.Fatalf("create app response: %v %s", err, body)
	}
	var claimOwner uuid.UUID
	if err := st.Pool.QueryRow(ctx, `SELECT resource_id FROM domain_claims WHERE host='claimed.example.com'`).Scan(&claimOwner); err != nil {
		t.Fatalf("domain claim row missing: %v", err)
	}
	if claimOwner.String() != created.ID {
		t.Errorf("claim owner = %s, want app %s", claimOwner, created.ID)
	}
	code, body = do(http.MethodPost, "/api/v1/applications", ownerToken, "", appBody("two"))
	want("duplicate fqdn app", code, http.StatusConflict, body)

	// Deploy grant: read + deploy pass the ACL, write/delete are hidden.
	if err := st.SetProjectAccess(ctx, ownerTeam, member.ID, "projects",
		[]store.ProjectGrant{{ProjectID: proj.ID, Permission: "deploy"}}); err != nil {
		t.Fatal(err)
	}
	appPath := "/api/v1/applications/" + created.ID
	code, body = do(http.MethodGet, appPath, memberToken, ownerTeam.String(), nil)
	want("deploy grant read", code, http.StatusOK, body)
	code, body = do(http.MethodPatch, appPath, memberToken, ownerTeam.String(), map[string]any{"name": "renamed"})
	want("deploy grant write hidden", code, http.StatusNotFound, body)
	code, body = do(http.MethodDelete, appPath, memberToken, ownerTeam.String(), nil)
	want("deploy grant delete hidden", code, http.StatusNotFound, body)
	// Deploy reaches the handler (fails there: no destination), not the ACL.
	code, body = do(http.MethodPost, appPath+"/deploy", memberToken, ownerTeam.String(), map[string]any{})
	if code == http.StatusNotFound {
		t.Errorf("deploy grant deploy blocked by ACL: %d %s", code, body)
	}
}
