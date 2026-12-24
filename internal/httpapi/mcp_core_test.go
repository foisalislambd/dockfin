package httpapi

import (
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
	"github.com/dockfin/dockfin/internal/crypto"
	"github.com/dockfin/dockfin/internal/mcp"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/testkit"
	"github.com/google/uuid"
)

func TestMCPScopeMatrix(t *testing.T) {
	cases := []struct {
		granted       []string
		instanceAdmin bool
		want          map[mcpScope]bool
	}{
		{nil, false, map[mcpScope]bool{scopeRead: false, scopeWrite: false, scopeDeploy: false, scopeAdmin: false, scopeDestructive: false}},
		{[]string{"read"}, false, map[mcpScope]bool{scopeRead: true, scopeWrite: false, scopeDeploy: false, scopeAdmin: false, scopeDestructive: false}},
		{[]string{"write"}, false, map[mcpScope]bool{scopeRead: true, scopeWrite: true, scopeDeploy: false, scopeAdmin: false, scopeDestructive: false}},
		{[]string{"deploy"}, false, map[mcpScope]bool{scopeRead: true, scopeWrite: false, scopeDeploy: true, scopeAdmin: false, scopeDestructive: false}},
		{[]string{"destructive"}, false, map[mcpScope]bool{scopeRead: true, scopeWrite: true, scopeDeploy: false, scopeAdmin: false, scopeDestructive: true}},
		{[]string{"admin"}, true, map[mcpScope]bool{scopeRead: true, scopeWrite: true, scopeDeploy: true, scopeAdmin: true, scopeDestructive: true}},
		// Admin scope without instance-admin status grants nothing at all
		// (auth strips it before this point; defence in depth).
		{[]string{"admin"}, false, map[mcpScope]bool{scopeRead: false, scopeWrite: false, scopeDeploy: false, scopeAdmin: false, scopeDestructive: false}},
	}
	for _, tc := range cases {
		b := &mcpBackend{scopes: tc.granted, instanceAdmin: tc.instanceAdmin}
		for scope, want := range tc.want {
			if got := b.hasScope(scope); got != want {
				t.Errorf("granted=%v instanceAdmin=%v hasScope(%s)=%v want %v", tc.granted, tc.instanceAdmin, scope, got, want)
			}
		}
		if b.hasScope(mcpScope("bogus")) {
			t.Errorf("granted=%v: unknown scope must fail closed", tc.granted)
		}
	}
}

func TestMCPScopeMapping(t *testing.T) {
	join := func(s []string) string { return strings.Join(s, ",") }
	if got := join(mcpScopesForAbilities([]string{"read"})); got != "read" {
		t.Errorf("read abilities => %s", got)
	}
	if got := join(mcpScopesForAbilities([]string{"deploy"})); got != "read,deploy" {
		t.Errorf("deploy abilities => %s", got)
	}
	if got := join(mcpScopesForAbilities([]string{"write"})); got != "read,write,deploy" {
		t.Errorf("write abilities => %s", got)
	}
	if got := join(mcpScopesForAbilities([]string{"root"})); got != "read,write,deploy,admin,destructive" {
		t.Errorf("root abilities => %s", got)
	}
	if got := mcpScopesForAbilities(nil); len(got) != 0 {
		t.Errorf("no abilities => %v, want none", got)
	}
	if got := join(mcpScopesForSession("member", false)); got != "read,write,deploy" {
		t.Errorf("member session => %s", got)
	}
	if got := join(mcpScopesForSession("owner", false)); got != "read,write,deploy,destructive" {
		t.Errorf("owner session => %s", got)
	}
	if got := join(mcpScopesForSession("member", true)); got != "read,write,deploy,destructive,admin" {
		t.Errorf("instance-admin session => %s", got)
	}
	if got := join(mcpStripAdmin([]string{"read", "admin"}, false)); got != "read" {
		t.Errorf("strip admin => %s", got)
	}
}

func TestMCPValidateRequestedScopes(t *testing.T) {
	if err := mcpValidateRequestedScopes([]string{"read"}, false, false); err != nil {
		t.Errorf("member read: %v", err)
	}
	for _, scope := range []string{"write", "deploy", "destructive"} {
		if err := mcpValidateRequestedScopes([]string{scope}, false, false); err == nil {
			t.Errorf("member requesting %s must be rejected", scope)
		}
		if err := mcpValidateRequestedScopes([]string{scope}, true, false); err != nil {
			t.Errorf("team admin requesting %s: %v", scope, err)
		}
	}
	if err := mcpValidateRequestedScopes([]string{"admin"}, true, false); err == nil {
		t.Error("team admin (not instance admin) requesting admin must be rejected")
	}
	if err := mcpValidateRequestedScopes([]string{"admin"}, false, true); err != nil {
		t.Errorf("instance admin requesting admin: %v", err)
	}
}

func TestMCPArgHelpers(t *testing.T) {
	id := uuid.New()
	args := map[string]any{"id": " " + id.String() + " ", "n": float64(7), "flag": true, "limit": float64(500)}
	if got, err := argUUID(args, "id"); err != nil || got != id {
		t.Errorf("argUUID = %v, %v", got, err)
	}
	if _, err := argUUID(args, "missing"); err == nil {
		t.Error("argUUID missing must error")
	}
	if _, err := argUUID(map[string]any{"id": "not-a-uuid-secret"}, "id"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("argUUID error must not echo value: %v", err)
	}
	if argInt(args, "n", 1) != 7 || argInt(args, "missing", 3) != 3 || !argBool(args, "flag") {
		t.Error("argInt/argBool")
	}
	if mcpPage(args) != 100 || mcpPage(nil) != 50 || mcpPage(map[string]any{"limit": float64(-1)}) != 50 {
		t.Error("mcpPage caps")
	}
	if mcpMask("supersecretvalue") != "****alue" || mcpMask("abc") != "****" {
		t.Errorf("mcpMask: %q %q", mcpMask("supersecretvalue"), mcpMask("abc"))
	}
	schema := schemaObj(map[string]any{"id": propStr("ID")}, "id")
	if schema["type"] != "object" {
		t.Error("schemaObj")
	}
}

func TestMCPAuditResourceIDRedaction(t *testing.T) {
	id := uuid.New()
	args := map[string]any{
		"application_id": id.String(),
		"password":       "hunter2-secret",
		"note":           "another-secret",
		"other_id":       "not-a-uuid",
	}
	if got := mcpAuditResourceID(args); got != id.String() {
		t.Errorf("resource id = %q", got)
	}
	if got := mcpAuditResourceID(map[string]any{"password": "hunter2-secret"}); got != "" {
		t.Errorf("non-id args must never be recorded, got %q", got)
	}
}

func TestMCPDispatchProtocol(t *testing.T) {
	api := &API{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	backend := &mcpBackend{api: api, teamID: uuid.New(), userID: uuid.New(), scopes: []string{"read"}, tokenID: uuid.New()}
	meta := mcpAuditMeta{path: "/mcp"}
	dispatch := func(method, params string) *mcp.Response {
		req := mcp.Request{JSONRPC: "2.0", ID: json.RawMessage(`1`), Method: method}
		if params != "" {
			req.Params = json.RawMessage(params)
		}
		return api.mcpDispatch(context.Background(), backend, req, meta)
	}

	init := dispatch("initialize", `{"protocolVersion":"2025-03-26"}`)
	result := init.Result.(map[string]any)
	if result["protocolVersion"] != "2025-03-26" {
		t.Errorf("negotiated %v", result["protocolVersion"])
	}
	if caps := result["capabilities"].(map[string]any)["tools"].(map[string]any); caps["listChanged"] != false {
		t.Errorf("capabilities %v", caps)
	}
	if got := dispatch("initialize", `{"protocolVersion":"1999-01-01"}`).Result.(map[string]any)["protocolVersion"]; got != mcp.ProtocolVersion {
		t.Errorf("unknown version negotiates to %v", got)
	}
	if dispatch("ping", "").Error != nil {
		t.Error("ping")
	}
	if resp := dispatch("nope/method", ""); resp.Error == nil || resp.Error.Code != mcp.CodeMethodNotFound {
		t.Errorf("unknown method %+v", resp)
	}
	// Notifications never answer, even tools/call-shaped ones.
	for _, method := range []string{"notifications/initialized", "notifications/cancelled", "tools/call"} {
		req := mcp.Request{JSONRPC: "2.0", Method: method, Params: json.RawMessage(`{"name":"get_version"}`)}
		if resp := api.mcpDispatch(context.Background(), backend, req, meta); resp != nil {
			t.Errorf("notification %s answered %+v", method, resp)
		}
	}

	listed := dispatch("tools/list", "").Result.(map[string]any)["tools"].([]map[string]any)
	names := map[string]map[string]any{}
	for _, tool := range listed {
		names[tool["name"].(string)] = tool
	}
	if _, ok := names["list_projects"]; !ok {
		t.Error("read token must see list_projects")
	}
	if _, ok := names["deploy_application"]; ok {
		t.Error("read token must not see deploy_application")
	}
	if ann := names["list_projects"]["annotations"].(map[string]any); ann["scope"] != "read" || ann["group"] == "" {
		t.Errorf("annotations %v", ann)
	}

	call := dispatch("tools/call", `{"name":"get_version","arguments":{}}`)
	callResult := call.Result.(map[string]any)
	if callResult["isError"] != false || callResult["structuredContent"] == nil {
		t.Errorf("call result %v", callResult)
	}
	denied := dispatch("tools/call", `{"name":"deploy_application","arguments":{"id":"`+uuid.NewString()+`"}}`)
	if denied.Result.(map[string]any)["isError"] != true {
		t.Errorf("scope-denied call must be isError: %v", denied.Result)
	}
	unknown := dispatch("tools/call", `{"name":"no_such_tool","arguments":{}}`)
	if unknown.Result.(map[string]any)["isError"] != true {
		t.Errorf("unknown tool must be isError: %v", unknown.Result)
	}
	if resp := dispatch("tools/call", `{"name":"get_version","arguments":[1]}`); resp.Error == nil || resp.Error.Code != mcp.CodeInvalidParams {
		t.Errorf("non-object arguments %+v", resp)
	}
}

func TestMCPDestructiveConfirmAndRateLimit(t *testing.T) {
	api := &API{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	meta := mcpAuditMeta{path: "/mcp"}
	destructive := &mcpBackend{api: api, teamID: uuid.New(), userID: uuid.New(), scopes: []string{"destructive"}, tokenID: uuid.New()}
	res := api.mcpCallTool(context.Background(), destructive, "delete_project",
		map[string]any{"id": uuid.NewString()}, meta)
	if res["isError"] != true || !strings.Contains(res["content"].([]map[string]any)[0]["text"].(string), "confirm=true") {
		t.Fatalf("destructive without confirm: %v", res)
	}

	limited := &mcpBackend{api: api, teamID: uuid.New(), userID: uuid.New(), scopes: []string{"read"}, tokenID: uuid.New()}
	for i := 0; i < mcpRatePerMinute; i++ {
		res := api.mcpCallTool(context.Background(), limited, "get_version", map[string]any{}, meta)
		if res["isError"] != false {
			t.Fatalf("call %d unexpectedly failed: %v", i, res)
		}
	}
	res = api.mcpCallTool(context.Background(), limited, "get_version", map[string]any{}, meta)
	if res["isError"] != true || !strings.Contains(res["content"].([]map[string]any)[0]["text"].(string), "rate limit") {
		t.Fatalf("call %d must be rate limited: %v", mcpRatePerMinute+1, res)
	}
}

func TestMCPOriginCheck(t *testing.T) {
	api := &API{Cfg: &config.Config{PublicURL: "https://panel.example.com", CORSOrigins: []string{"http://localhost:5173"}}}
	st := &store.InstanceSettings{PublicURL: "https://dockfin.example.org"}
	cases := []struct {
		origin string
		want   bool
	}{
		{"", true},
		{"http://127.0.0.1:8000", true}, // same host as request
		{"https://panel.example.com", true},
		{"https://dockfin.example.org", true},
		{"http://localhost:5173", true},
		{"https://evil.example.com", false},
		{"null", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/mcp", nil)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if got := api.mcpOriginAllowed(req, st); got != tc.want {
			t.Errorf("origin %q allowed=%v want %v", tc.origin, got, tc.want)
		}
	}
}

// Integration: token lifecycle, auth failures, CRUD authorisation, audit.
func TestMCPTokenLifecycleIntegration(t *testing.T) {
	t.Chdir(t.TempDir())
	st := testkit.OpenStore(t)
	if _, err := st.Pool.Exec(t.Context(), `UPDATE instance_settings SET is_mcp_server_enabled=true`); err != nil {
		t.Fatal(err)
	}
	api := &API{
		Cfg: &config.Config{
			Env: "development", PublicURL: "http://127.0.0.1:8000",
			MasterKey: "test-master-key-for-integration-32b!", SessionTTL: time.Hour,
			RateLimitPerMinute: 0, AuthRateLimitPer15Min: 0, WebhookRateLimitPerMinute: 0,
		},
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(api.Router())
	t.Cleanup(srv.Close)
	client := &http.Client{Timeout: 10 * time.Second}
	_ = registerOwner(t, client, srv.URL)
	owner := userByEmail(t, st, "owner@example.com")
	team := mustTeam(t, st, "owner@example.com")
	ownerSession := mintSession(t, st, owner.ID, team)
	if _, _, err := st.CreateProject(t.Context(), team, "mcp-proj", ""); err != nil {
		t.Fatal(err)
	}

	do := func(method, path, bearer, body string, headers map[string]string) (int, string, http.Header) {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, srv.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(raw), res.Header
	}
	rpc := func(bearer, body string) (int, string) {
		code, raw, _ := do(http.MethodPost, "/mcp", bearer, body, nil)
		return code, raw
	}

	// Create a read-only MCP token through the session API.
	code, raw, _ := do(http.MethodPost, "/api/v1/mcp-tokens", ownerSession,
		`{"name":"agent","scopes":["read"],"expires_in_days":30}`, nil)
	if code != http.StatusCreated {
		t.Fatalf("create token %d %s", code, raw)
	}
	var created struct {
		Token string `json:"plaintext"`
	}
	if err := json.Unmarshal([]byte(raw), &created); err != nil || !strings.HasPrefix(created.Token, "dfmcp_") {
		t.Fatalf("create response %s err %v", raw, err)
	}
	readToken := created.Token

	// List never returns plaintext or hash.
	code, raw, _ = do(http.MethodGet, "/api/v1/mcp-tokens", ownerSession, "", nil)
	if code != http.StatusOK || strings.Contains(raw, readToken) || strings.Contains(raw, store.HashToken(readToken)) {
		t.Fatalf("list tokens %d %s", code, raw)
	}

	// Protocol over /mcp with the token.
	code, raw = rpc(readToken, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)
	if code != http.StatusOK || !strings.Contains(raw, `"2025-03-26"`) || !strings.Contains(raw, "listChanged") {
		t.Fatalf("initialize %d %s", code, raw)
	}
	code, raw = rpc(readToken, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if code != http.StatusOK || !strings.Contains(raw, "list_projects") || strings.Contains(raw, "deploy_application") {
		t.Fatalf("tools/list for read token: %s", raw)
	}
	code, raw = rpc(readToken, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_projects","arguments":{}}}`)
	if code != http.StatusOK || !strings.Contains(raw, "mcp-proj") || !strings.Contains(raw, "structuredContent") {
		t.Fatalf("list_projects %d %s", code, raw)
	}
	// Secret-shaped extra argument must not land in the audit log.
	_, raw = rpc(readToken, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_application","arguments":{"id":"`+uuid.NewString()+`","note":"audit-secret-value"}}}`)
	_ = raw
	code, raw = rpc(readToken, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"deploy_application","arguments":{"id":"`+uuid.NewString()+`"}}}`)
	if code != http.StatusOK || !strings.Contains(raw, "insufficient scope") {
		t.Fatalf("deploy with read token: %s", raw)
	}
	// Notification => 202 empty; batch; unknown method; parse error; oversized.
	if code, raw = rpc(readToken, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); code != http.StatusAccepted || raw != "" {
		t.Fatalf("notification %d %q", code, raw)
	}
	if code, raw = rpc(readToken, `[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/initialized"}]`); code != http.StatusOK || !strings.HasPrefix(strings.TrimSpace(raw), "[") {
		t.Fatalf("batch %d %s", code, raw)
	}
	bigBatch := "[" + strings.TrimSuffix(strings.Repeat(`{"jsonrpc":"2.0","id":1,"method":"ping"},`, 21), ",") + "]"
	if _, raw = rpc(readToken, bigBatch); !strings.Contains(raw, "batch too large") {
		t.Fatalf("oversized batch: %s", raw)
	}
	if _, raw = rpc(readToken, `{"jsonrpc":"2.0","id":9,"method":"bogus"}`); !strings.Contains(raw, "-32601") {
		t.Fatalf("unknown method: %s", raw)
	}
	if _, raw = rpc(readToken, `not-json`); !strings.Contains(raw, "-32700") {
		t.Fatalf("parse error: %s", raw)
	}
	if code, _ = rpc(readToken, strings.Repeat(" ", (1<<20)+1)); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status %d", code)
	}
	// GET /mcp => 405 Allow: POST. Evil Origin => 403.
	code, _, hdr := do(http.MethodGet, "/mcp", readToken, "", nil)
	if code != http.StatusMethodNotAllowed || hdr.Get("Allow") != http.MethodPost {
		t.Fatalf("GET /mcp %d Allow=%q", code, hdr.Get("Allow"))
	}
	code, _, _ = do(http.MethodPost, "/mcp", readToken, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Origin": "https://evil.example.com"})
	if code != http.StatusForbidden {
		t.Fatalf("evil origin status %d", code)
	}

	// Wrong / session / expired tokens all fail the same way.
	if code, _ = rpc("dfmcp_"+strings.Repeat("A", 43), `{"jsonrpc":"2.0","id":1,"method":"ping"}`); code != http.StatusUnauthorized {
		t.Fatalf("wrong token status %d", code)
	}
	if code, _ = rpc(ownerSession, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); code != http.StatusUnauthorized {
		t.Fatalf("session token on /mcp status %d", code)
	}
	expiredPlain, err := store.NewMCPTokenPlaintext()
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	if _, err := st.CreateMCPToken(t.Context(), team, owner.ID, "expired", expiredPlain, []string{"read"}, &past); err != nil {
		t.Fatal(err)
	}
	if code, _ = rpc(expiredPlain, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); code != http.StatusUnauthorized {
		t.Fatalf("expired token status %d", code)
	}

	// Audit activity: owner (team admin) sees calls, secrets never recorded.
	code, raw, _ = do(http.MethodGet, "/api/v1/mcp/activity", ownerSession, "", nil)
	if code != http.StatusOK || !strings.Contains(raw, "list_projects") || strings.Contains(raw, "audit-secret-value") {
		t.Fatalf("activity %d %s", code, raw)
	}
	// Catalog for the UI.
	code, raw, _ = do(http.MethodGet, "/api/v1/mcp/tools", ownerSession, "", nil)
	if code != http.StatusOK || !strings.Contains(raw, `"groups"`) || !strings.Contains(raw, "callable") {
		t.Fatalf("catalog %d %s", code, raw)
	}

	// Scope escalation: plain member cannot mint write/deploy/destructive/admin.
	member, memberTeam, err := st.CreateUserWithPersonalTeam(t.Context(), "member@example.com", "Member", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(t.Context(),
		`INSERT INTO team_members (team_id, user_id, role) VALUES ($1,$2,'member')`, team, member.ID); err != nil {
		t.Fatal(err)
	}
	memberSession := mintSession(t, st, member.ID, team)
	for _, scope := range []string{"write", "deploy", "destructive", "admin"} {
		code, raw, _ = do(http.MethodPost, "/api/v1/mcp-tokens", memberSession,
			`{"name":"x","scopes":["`+scope+`"]}`, nil)
		if code != http.StatusForbidden {
			t.Fatalf("member minting %s: %d %s", scope, code, raw)
		}
	}
	if code, raw, _ = do(http.MethodPost, "/api/v1/mcp-tokens", memberSession,
		`{"name":"ro","scopes":["read"]}`, nil); code != http.StatusCreated {
		t.Fatalf("member minting read: %d %s", code, raw)
	}
	// Owner of a personal team who is not instance admin still cannot mint admin.
	memberOwnSession := mintSession(t, st, member.ID, memberTeam.ID)
	if code, raw, _ = do(http.MethodPost, "/api/v1/mcp-tokens", memberOwnSession,
		`{"name":"x","scopes":["admin"]}`, nil); code != http.StatusForbidden {
		t.Fatalf("non-instance-admin minting admin: %d %s", code, raw)
	}
	// Instance admin (first user) can.
	if code, raw, _ = do(http.MethodPost, "/api/v1/mcp-tokens", ownerSession,
		`{"name":"adm","scopes":["admin"]}`, nil); code != http.StatusCreated {
		t.Fatalf("instance admin minting admin: %d %s", code, raw)
	}
	// Unknown scope / bad expiry rejected.
	if code, _, _ = do(http.MethodPost, "/api/v1/mcp-tokens", ownerSession,
		`{"name":"x","scopes":["everything"]}`, nil); code != http.StatusBadRequest {
		t.Fatalf("unknown scope status %d", code)
	}
	if code, _, _ = do(http.MethodPost, "/api/v1/mcp-tokens", ownerSession,
		`{"name":"x","scopes":["read"],"expires_in_days":366}`, nil); code != http.StatusBadRequest {
		t.Fatalf("expiry >365 status %d", code)
	}

	// Step-up: a session without recent strong auth cannot mint.
	staleToken, err := crypto.RandomToken(32)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(t.Context(), owner.ID, team, staleToken, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	code, raw, _ = do(http.MethodPost, "/api/v1/mcp-tokens", staleToken, `{"name":"x","scopes":["read"]}`, nil)
	if code != http.StatusForbidden || !strings.Contains(raw, "step_up_required") {
		t.Fatalf("mint without step-up: %d %s", code, raw)
	}

	// REST API tokens: forbidden from CRUD, mapped scopes on /api/v1/mcp.
	apiPlain := "dfin_testtokenvalue0123456789"
	if _, err := st.CreateApiToken(t.Context(), owner.ID, team, "ci", apiPlain, []string{"read"}, nil); err != nil {
		t.Fatal(err)
	}
	if code, _, _ = do(http.MethodGet, "/api/v1/mcp-tokens", apiPlain, "", nil); code != http.StatusForbidden {
		t.Fatalf("api token listing mcp tokens: %d", code)
	}
	code, raw, _ = do(http.MethodPost, "/api/v1/mcp", apiPlain,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"deploy_application","arguments":{"id":"`+uuid.NewString()+`"}}}`+"", nil)
	if code != http.StatusOK || !strings.Contains(raw, "insufficient scope") {
		t.Fatalf("read api token deploy: %d %s", code, raw)
	}

	// Revoke: token stops working immediately.
	list, err := st.ListMCPTokens(t.Context(), team, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	var readID uuid.UUID
	for _, tok := range list {
		if tok.Name == "agent" {
			readID = tok.ID
		}
	}
	if readID == uuid.Nil {
		t.Fatal("agent token not listed")
	}
	if code, raw, _ = do(http.MethodDelete, "/api/v1/mcp-tokens/"+readID.String(), ownerSession, "", nil); code != http.StatusOK {
		t.Fatalf("revoke %d %s", code, raw)
	}
	if code, _ = rpc(readToken, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); code != http.StatusUnauthorized {
		t.Fatalf("revoked token status %d", code)
	}

	// Disabled setting gates both endpoints.
	if _, err := st.Pool.Exec(t.Context(), `UPDATE instance_settings SET is_mcp_server_enabled=false`); err != nil {
		t.Fatal(err)
	}
	if code, _ = rpc(readToken, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); code != http.StatusNotFound {
		t.Fatalf("disabled /mcp status %d", code)
	}
	if code, _, _ = do(http.MethodPost, "/api/v1/mcp", ownerSession, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil); code != http.StatusNotFound {
		t.Fatalf("disabled /api/v1/mcp status %d", code)
	}
}
