package httpapi

// Attack tests from the W1 MCP deep audit: scope escalation via demotion
// and legacy API tokens, destructive reclassification, strict Origin,
// nil-identity fail-closed, audit-log injection, secret masking.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dockfin/dockfin/internal/config"
	"github.com/dockfin/dockfin/internal/mcp"
	"github.com/dockfin/dockfin/internal/redact"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

func TestMCPCapScopesForRoleDemotionAndRootToken(t *testing.T) {
	all := []string{"read", "write", "deploy", "destructive", "admin"}
	// Demoted team admin's dedicated MCP token: only read survives.
	got := mcpCapScopesForRole(all, "member", false, true)
	if strings.Join(got, ",") != "read" {
		t.Errorf("demoted MCP token scopes = %v, want [read]", got)
	}
	// Write-only token of a demoted admin degrades to read, not empty.
	if got := mcpCapScopesForRole([]string{"write"}, "member", false, true); strings.Join(got, ",") != "read" {
		t.Errorf("write-only demoted = %v", got)
	}
	// Plain member with a REST root token on /api/v1/mcp: no destructive.
	got = mcpCapScopesForRole(mcpScopesForAbilities([]string{"root"}), "member", false, false)
	for _, s := range got {
		if s == "destructive" || s == "admin" {
			t.Errorf("member root API token gained %s via MCP mapping: %v", s, got)
		}
	}
	// Team admin and instance admin keep everything.
	if got := mcpCapScopesForRole(all, "admin", false, true); len(got) != len(all) {
		t.Errorf("team admin capped: %v", got)
	}
	if got := mcpCapScopesForRole(all, "member", true, true); len(got) != len(all) {
		t.Errorf("instance admin capped: %v", got)
	}
}

func TestMCPOriginStrictShape(t *testing.T) {
	api := &API{Cfg: &config.Config{PublicURL: "https://panel.example.com"}}
	st := &store.InstanceSettings{}
	for _, origin := range []string{
		"https://evil@panel.example.com",     // userinfo smuggling
		"https://panel.example.com/evil",     // path
		"https://panel.example.com?x=1",      // query
		"ftp://panel.example.com",            // scheme
		"https://panel.example.com.evil.com", // suffix host
		"https://sub.panel.example.com",      // subdomain is not the panel
	} {
		req := httptest.NewRequest(http.MethodPost, "https://panel.example.com/mcp", nil)
		req.Header.Set("Origin", origin)
		if api.mcpOriginAllowed(req, st) {
			t.Errorf("origin %q must be rejected", origin)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "https://panel.example.com/mcp", nil)
	req.Header.Set("Origin", "https://panel.example.com")
	if !api.mcpOriginAllowed(req, st) {
		t.Error("exact panel origin must be allowed")
	}
}

func TestMCPDispatchFailClosed(t *testing.T) {
	api := &API{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	meta := mcpAuditMeta{path: "/mcp"}
	// Nil-identity backend must never reach a handler.
	b := &mcpBackend{api: api, scopes: []string{"admin"}, instanceAdmin: true}
	resp := api.mcpDispatch(context.Background(), b, mcp.Request{
		JSONRPC: "2.0", ID: json.RawMessage(`1`), Method: "tools/call",
		Params: json.RawMessage(`{"name":"get_version","arguments":{}}`),
	}, meta)
	if resp == nil || resp.Error == nil {
		t.Fatalf("nil-user backend must fail closed, got %+v", resp)
	}
	// Object/array/bool ids are invalid JSON-RPC.
	b2 := &mcpBackend{api: api, teamID: uuid.New(), userID: uuid.New(), scopes: []string{"read"}, tokenID: uuid.New()}
	for _, id := range []string{`{"x":1}`, `[1]`, `true`} {
		resp := api.mcpDispatch(context.Background(), b2, mcp.Request{
			JSONRPC: "2.0", ID: json.RawMessage(id), Method: "ping",
		}, meta)
		if resp == nil || resp.Error == nil || resp.Error.Code != mcp.CodeInvalidRequest {
			t.Errorf("id %s must be invalid request, got %+v", id, resp)
		}
	}
	// Unknown method must not echo attacker text.
	resp = api.mcpDispatch(context.Background(), b2, mcp.Request{
		JSONRPC: "2.0", ID: json.RawMessage(`2`), Method: "evil-method-name",
	}, meta)
	if resp.Error == nil || strings.Contains(resp.Error.Message, "evil") {
		t.Errorf("unknown method echoes input: %+v", resp.Error)
	}
}

func TestMCPServeRejectsSimpleContentType(t *testing.T) {
	api := &API{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	backend := &mcpBackend{api: api, teamID: uuid.New(), userID: uuid.New(), scopes: []string{"read"}}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	api.serveMCP(rec, req, backend)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain JSON-RPC status = %d, want 415", rec.Code)
	}
}

func TestMCPDestructiveReclassification(t *testing.T) {
	api := &API{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	meta := mcpAuditMeta{path: "/mcp"}
	write := &mcpBackend{api: api, teamID: uuid.New(), userID: uuid.New(),
		scopes: []string{"read", "write", "deploy"}, tokenID: uuid.New()}
	for _, name := range []string{"delete_env_var", "remove_domain", "delete_scheduled_task", "renew_panel_https"} {
		res := api.mcpCallTool(context.Background(), write, name,
			map[string]any{"id": uuid.NewString(), "confirm": true}, meta)
		text := res["content"].([]map[string]any)[0]["text"].(string)
		if res["isError"] != true || !strings.Contains(text, "insufficient scope") {
			t.Errorf("%s with write/deploy token: %s", name, text)
		}
	}
	// Destructive scope without confirm is still refused centrally.
	destr := &mcpBackend{api: api, teamID: uuid.New(), userID: uuid.New(),
		scopes: []string{"destructive"}, tokenID: uuid.New()}
	res := api.mcpCallTool(context.Background(), destr, "delete_env_var",
		map[string]any{"id": uuid.NewString()}, meta)
	if text := res["content"].([]map[string]any)[0]["text"].(string); !strings.Contains(text, "confirm=true") {
		t.Errorf("delete_env_var without confirm: %s", text)
	}
	// cancel_deployment is a deploy action: write-only must not cancel.
	writeOnly := &mcpBackend{api: api, teamID: uuid.New(), userID: uuid.New(),
		scopes: []string{"write"}, tokenID: uuid.New()}
	res = api.mcpCallTool(context.Background(), writeOnly, "cancel_deployment",
		map[string]any{"id": uuid.NewString()}, meta)
	if text := res["content"].([]map[string]any)[0]["text"].(string); !strings.Contains(text, "insufficient scope") {
		t.Errorf("cancel_deployment with write token: %s", text)
	}
}

func TestMCPCompoundScopeTools(t *testing.T) {
	ctx := context.Background()
	// deploy_template creates a service: deploy-only is not enough.
	deployOnly := &mcpBackend{scopes: []string{"deploy"}}
	if _, err := opsDeployTemplate(ctx, deployOnly, map[string]any{}); err == nil ||
		!strings.Contains(err.Error(), "write and deploy") {
		t.Errorf("deploy_template deploy-only: %v", err)
	}
	// create_scheduled_task is cron code execution: write-only is not enough.
	writeOnly := &mcpBackend{scopes: []string{"write"}}
	if _, err := opsCreateScheduledTask(ctx, writeOnly, map[string]any{}); err == nil ||
		!strings.Contains(err.Error(), "write and deploy") {
		t.Errorf("create_scheduled_task write-only: %v", err)
	}
}

func TestMCPAuditSafeAndDescriptorContract(t *testing.T) {
	if got := mcpAuditSafe("delete_app\nresult=success\x00"+strings.Repeat("x", 500), 128); len(got) > 128 || strings.ContainsAny(got, "\n\x00") {
		t.Errorf("audit safe: %q", got)
	}
	tool, ok := mcpFindTool("delete_application")
	if !ok {
		t.Fatal("delete_application missing")
	}
	desc := mcpToolDescriptor(tool)
	if desc["scope"] != "destructive" || desc["group"] != "applications" || desc["destructive"] != true {
		t.Errorf("descriptor contract fields: %v", desc)
	}
}

func TestMCPEnvSeedCapsAndMasking(t *testing.T) {
	if _, err := mcpAppsParseEnvSeed(map[string]any{"env_vars": map[string]any{"A": 123}}); err == nil {
		t.Error("non-string env value must be rejected")
	}
	big := map[string]any{}
	for i := 0; i < 101; i++ {
		big["K"+strings.Repeat("X", i%10)+string(rune('A'+i%26))+strings.Repeat("Y", i/26)] = "v"
	}
	if _, err := mcpAppsParseEnvSeed(map[string]any{"env_vars": big}); err == nil {
		t.Error("env seed over 100 vars must be rejected")
	}
	cfg := opsMaskNotificationConfig("webhook",
		`{"url":"https://hooks.example/secret","nested":{"smtp_host":"mail.example.com","api_token":"tok123456"}}`)
	raw, _ := json.Marshal(cfg)
	if strings.Contains(string(raw), "hooks.example") || strings.Contains(string(raw), "mail.example.com") ||
		strings.Contains(string(raw), "tok123456") {
		t.Errorf("notification config leak: %s", raw)
	}
	if got := redact.Secrets("token dfmcp_abcdefghijklmnopqrstuvwxyz0123456789 leaked"); strings.Contains(got, "dfmcp_") {
		t.Errorf("dfmcp token not redacted: %s", got)
	}
	if got := redact.Secrets("token dfin_abcdefghijklmnopqrstuvwxyz0123456789 leaked"); strings.Contains(got, "dfin_") {
		t.Errorf("dfin token not redacted: %s", got)
	}
}

func TestMCPSettingsPatchValidation(t *testing.T) {
	str := func(s string) *string { return &s }
	for _, patch := range []*store.InstanceSettingsPatch{
		{PublicURL: str("https://user:pass@panel.example.com")},
		{PublicURL: str("javascript:alert(1)")},
		{PublicIPv4: str("999.1.1.1")},
		{PublicIPv6: str("1.2.3.4")},
		{InstanceTimezone: str("Not/AZone")},
		{UpdateChannel: str("pwned")},
	} {
		if err := opsValidateSettingsPatch(patch); err == nil {
			t.Errorf("patch %+v must be rejected", patch)
		}
	}
	if err := opsValidateSettingsPatch(&store.InstanceSettingsPatch{
		PublicURL: str("https://panel.example.com"), UpdateChannel: str("stable"),
	}); err != nil {
		t.Errorf("valid patch rejected: %v", err)
	}
}
