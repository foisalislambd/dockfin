package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/mcp"
	"github.com/dockfin/dockfin/internal/redact"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/version"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// MCP HTTP transport.
//
// Two entry points share one dispatch:
//   - POST /mcp          dedicated MCP tokens only (dfmcp_… Bearer)
//   - POST /api/v1/mcp  browser session or REST API token, abilities mapped
//     to MCP scopes (back-compat for existing clients)
//
// Both are gated by the IsMCPServerEnabled instance setting and an Origin
// check (DNS-rebinding defence). Scope, destructive-confirm, rate-limit
// and audit are enforced centrally in mcpCallTool; tool handlers only
// implement the operation plus team/ACL scoping.

const (
	mcpMaxBodyBytes   = 1 << 20 // 1 MiB
	mcpMaxBatch       = 20
	mcpRatePerMinute  = 120 // tools/call per token (or per user+team)
	mcpAuthFailPerMin = 30  // failed MCP-token auths per IP
	mcpInstructions   = "Dockfin PaaS tools, scoped to one team. List tools first; destructive tools require confirm=true. IDs are UUIDs."
)

// mcpEnabled gates the endpoint on the instance setting.
func (a *API) mcpEnabled(ctx context.Context) bool {
	if a == nil || a.Store == nil {
		return false
	}
	st, err := a.Store.GetInstanceSettings(ctx)
	return err == nil && st.IsMCPServerEnabled
}

// mcpGate returns instance settings when MCP is enabled; otherwise it has
// already written the response. Disabled and store-error both answer 404
// so the endpoint does not advertise itself.
func (a *API) mcpGate(w http.ResponseWriter, r *http.Request) (*store.InstanceSettings, bool) {
	if a == nil || a.Store == nil {
		writeError(w, http.StatusNotFound, "MCP server is disabled")
		return nil, false
	}
	st, err := a.Store.GetInstanceSettings(r.Context())
	if err != nil || !st.IsMCPServerEnabled {
		writeError(w, http.StatusNotFound, "MCP server is disabled")
		return nil, false
	}
	if !a.mcpOriginAllowed(r, st) {
		writeError(w, http.StatusForbidden, "origin not allowed")
		return nil, false
	}
	return st, true
}

// mcpOriginAllowed implements the MCP Streamable HTTP Origin rule: a
// browser Origin, when present, must be this panel (same host, configured
// public URL, or an explicitly configured CORS origin). Non-browser MCP
// clients send no Origin and are unaffected.
func (a *API) mcpOriginAllowed(r *http.Request, st *store.InstanceSettings) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	// An Origin header is exactly scheme://host[:port]. Anything else
	// (userinfo, path, query, fragment, other schemes) is not a browser
	// origin and must not be matched on host alone.
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	for _, candidate := range []string{st.PublicURL, cfgPublicURL(a)} {
		if candidate == "" {
			continue
		}
		if cu, err := url.Parse(strings.TrimSpace(candidate)); err == nil && cu.Host != "" &&
			strings.EqualFold(cu.Host, u.Host) {
			return true
		}
	}
	if a.Cfg != nil {
		for _, allowed := range a.Cfg.CORSOrigins {
			if strings.EqualFold(strings.TrimRight(strings.TrimSpace(allowed), "/"),
				strings.TrimRight(origin, "/")) {
				return true
			}
		}
	}
	return false
}

func cfgPublicURL(a *API) string {
	if a == nil || a.Cfg == nil {
		return ""
	}
	return a.Cfg.PublicURL
}

// --- scope mapping ----------------------------------------------------------

// mcpScopesForAbilities maps REST API-token abilities to MCP scopes.
// read-only => read; deploy => read+deploy; write => read+write+deploy;
// admin/root/* => every scope (admin is still stripped unless the user is
// an instance admin, and hasScope double-checks that).
func mcpScopesForAbilities(abilities []string) []string {
	set := abilitySet(abilities)
	if set["root"] || set["*"] || set["admin"] {
		return []string{"read", "write", "deploy", "admin", "destructive"}
	}
	scopes := []string{}
	if set["read"] || set["read:sensitive"] || set["deploy"] || set["write"] {
		scopes = append(scopes, "read")
	}
	if set["write"] {
		scopes = append(scopes, "write")
	}
	if set["deploy"] || set["write"] {
		scopes = append(scopes, "deploy")
	}
	return scopes
}

// mcpScopesForSession maps a browser session to scopes: members can read,
// write and deploy (project ACLs still apply inside handlers); team
// admins/owners also get destructive; instance admins also get admin.
func mcpScopesForSession(role string, instanceAdmin bool) []string {
	scopes := []string{"read", "write", "deploy"}
	if role == "owner" || role == "admin" || instanceAdmin {
		scopes = append(scopes, "destructive")
	}
	if instanceAdmin {
		scopes = append(scopes, "admin")
	}
	return scopes
}

// mcpStripAdmin removes the admin scope unless the user is an instance
// admin right now. A token minted while admin must not keep admin power
// after demotion.
func mcpStripAdmin(scopes []string, instanceAdmin bool) []string {
	if instanceAdmin {
		return scopes
	}
	out := make([]string, 0, len(scopes))
	for _, s := range scopes {
		if s != string(scopeAdmin) {
			out = append(out, s)
		}
	}
	return out
}

// mcpStripDestructive removes destructive unless team owner/admin or
// instance admin right now (kept for authz tests; production paths use
// the stricter mcpCapScopesForRole).
func mcpStripDestructive(scopes []string, role string, instanceAdmin bool) []string {
	if instanceAdmin || role == "owner" || role == "admin" {
		return scopes
	}
	out := make([]string, 0, len(scopes))
	for _, s := range scopes {
		if s != string(scopeDestructive) {
			out = append(out, s)
		}
	}
	return out
}

// mcpCapScopesForRole re-checks granted scopes against the caller's
// CURRENT team role on every request. Mint-time checks are not enough:
// a team admin who is demoted to member must not keep write/deploy/
// destructive power through an old MCP token, and a plain member holding
// a REST "root"/"write" API token (which the REST layer lets members
// mint, with delete routes still gated by team-admin) must not gain
// destructive MCP tools through the legacy /api/v1/mcp mapping.
//   - dedicated MCP token (strict=true): non-admins keep only read,
//     matching who may mint write/deploy/destructive tokens.
//   - session / REST API token: non-admins keep read/write/deploy
//     (what a member session already gets) but never destructive/admin.
//
// Instance admins are exempt (admin scope itself is stripped separately
// when the flag is gone).
func mcpCapScopesForRole(scopes []string, role string, instanceAdmin, strict bool) []string {
	if instanceAdmin || role == "owner" || role == "admin" {
		return scopes
	}
	out := make([]string, 0, len(scopes))
	for _, sc := range scopes {
		switch mcpScope(sc) {
		case scopeRead:
			out = append(out, sc)
		case scopeWrite, scopeDeploy:
			if !strict {
				out = append(out, sc)
			}
		}
	}
	if len(out) == 0 && len(scopes) > 0 {
		// A demoted admin's write-only token degrades to read instead of
		// becoming a confusing always-401 credential.
		out = append(out, string(scopeRead))
	}
	return out
}

// mcpInstanceAdmin is the strict flag check (users.is_instance_admin).
// The legacy zero-admin heuristic in isInstanceAdmin deliberately does not
// grant MCP admin scope.
func (a *API) mcpInstanceAdmin(ctx context.Context, userID uuid.UUID) bool {
	if a == nil || a.Store == nil || userID == uuid.Nil {
		return false
	}
	ok, err := a.Store.IsInstanceAdmin(ctx, userID)
	return err == nil && ok
}

// --- authentication ---------------------------------------------------------

// mcpBackendForAPIRequest builds the backend for /api/v1/mcp from the
// session or REST API token requireAuth already resolved.
func (a *API) mcpBackendForAPIRequest(r *http.Request) *mcpBackend {
	user := currentUser(r)
	role, _ := r.Context().Value(ctxRole).(string)
	instanceAdmin := a.mcpInstanceAdmin(r.Context(), user.ID)
	b := &mcpBackend{
		api: a, teamID: currentTeamID(r), userID: user.ID,
		role: role, userEmail: user.Email, instanceAdmin: instanceAdmin,
	}
	if sess := currentSession(r); sess != nil && sess.ID == uuid.Nil {
		abilities, _ := r.Context().Value(ctxAPIAbilities).([]string)
		b.scopes = mcpCapScopesForRole(mcpStripAdmin(mcpScopesForAbilities(abilities), instanceAdmin), role, instanceAdmin, false)
	} else {
		b.scopes = mcpCapScopesForRole(mcpScopesForSession(role, instanceAdmin), role, instanceAdmin, false)
	}
	return b
}

// mcpAuthToken authenticates POST /mcp. Only dfmcp_ tokens are accepted —
// session and REST API tokens are rejected so a leaked panel credential
// cannot be replayed here and vice versa. Every failure answers the same
// 401; the reason is never revealed.
func (a *API) mcpAuthToken(w http.ResponseWriter, r *http.Request) (*mcpBackend, bool) {
	ip := a.rateLimitIP(r)
	if a.mcpAuthFailCount(ip) >= mcpAuthFailPerMin {
		writeRateLimited(w, time.Minute)
		return nil, false
	}
	fail := func() (*mcpBackend, bool) {
		a.mcpRecordAuthFail(ip)
		w.Header().Set("WWW-Authenticate", `Bearer realm="dockfin-mcp"`)
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return nil, false
	}
	plain := bearerAuthToken(r)
	if !store.ValidMCPTokenFormat(plain) {
		return fail()
	}
	tok, err := a.Store.GetMCPTokenByHash(r.Context(), store.HashToken(plain))
	if err != nil {
		return fail()
	}
	now := time.Now().UTC()
	if tok.RevokedAt != nil || (tok.ExpiresAt != nil && !tok.ExpiresAt.After(now)) {
		return fail()
	}
	// The user must still belong to the token's team.
	role, err := a.Store.UserRoleOnTeam(r.Context(), tok.UserID, tok.TeamID)
	if err != nil {
		return fail()
	}
	user, err := a.Store.GetUserByID(r.Context(), tok.UserID)
	if err != nil {
		return fail()
	}
	instanceAdmin := a.mcpInstanceAdmin(r.Context(), tok.UserID)
	scopes := mcpCapScopesForRole(mcpStripAdmin(tok.Scopes, instanceAdmin), role, instanceAdmin, true)
	if len(scopes) == 0 {
		return fail()
	}
	// Throttled in SQL (one write/minute/token); failure must not fail auth.
	_ = a.Store.TouchMCPTokenLastUsed(r.Context(), tok.ID)
	return &mcpBackend{
		api: a, teamID: tok.TeamID, userID: tok.UserID, scopes: scopes,
		tokenID: tok.ID, instanceAdmin: instanceAdmin,
		role: role, userEmail: user.Email,
	}, true
}

func (a *API) mcpAuthFailCount(ip string) int {
	l := a.requestLimiter()
	key := "mcp-auth-fail:" + ip
	cut := l.now().Add(-time.Minute)
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	l.hits[key] = kept
	return len(kept)
}

func (a *API) mcpRecordAuthFail(ip string) {
	// A huge limit makes allow() always append: this records a failure,
	// the count check above enforces the cap.
	a.requestLimiter().allow("mcp-auth-fail:"+ip, 1<<30, time.Minute)
}

// mcpRateKey identifies the rate-limit bucket for tools/call.
func (b *mcpBackend) mcpRateKey() string {
	if b.tokenID != uuid.Nil {
		return "mcp-token:" + b.tokenID.String()
	}
	return "mcp-user:" + b.userID.String() + ":" + b.teamID.String()
}

// --- HTTP handlers ----------------------------------------------------------

// handleMCPRoot serves POST /mcp (MCP-token auth only).
func (a *API) handleMCPRoot(w http.ResponseWriter, r *http.Request) {
	st, ok := a.mcpGate(w, r)
	if !ok {
		return
	}
	if !clientIPAllowed(r, st.AllowedIPs) {
		writeError(w, http.StatusForbidden, "client IP not allowed")
		return
	}
	backend, ok := a.mcpAuthToken(w, r)
	if !ok {
		return
	}
	a.serveMCP(w, r, backend)
}

// handleMCPRootMethodNotAllowed serves GET/DELETE /mcp. This server is
// stateless request/response only: no SSE stream, no session to delete.
func (a *API) handleMCPRootMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.mcpGate(w, r); !ok {
		return
	}
	w.Header().Set("Allow", http.MethodPost)
	writeError(w, http.StatusMethodNotAllowed, "method not allowed; POST JSON-RPC to /mcp")
}

// handleMCP serves POST /api/v1/mcp (session / REST API token).
func (a *API) handleMCP(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.mcpGate(w, r); !ok {
		return
	}
	a.serveMCP(w, r, a.mcpBackendForAPIRequest(r))
}

// handleMCPProbe answers GET /api/v1/mcp with server metadata and the
// tools this caller may actually call.
func (a *API) handleMCPProbe(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.mcpGate(w, r); !ok {
		return
	}
	backend := a.mcpBackendForAPIRequest(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"name":              "dockfin",
		"version":           version.Version,
		"protocol_version":  mcp.ProtocolVersion,
		"protocol_versions": mcp.SupportedProtocolVersions,
		"transport":         "http",
		"endpoint":          "/mcp",
		"scopes":            backend.scopes,
		"tools":             mcpCallableTools(backend),
	})
}

func mcpCallableTools(b *mcpBackend) []map[string]any {
	out := []map[string]any{}
	for _, t := range mcpDispatchTools() {
		if b.hasScope(t.Scope) {
			out = append(out, mcpToolDescriptor(t))
		}
	}
	return out
}

// serveMCP reads one JSON-RPC message or batch and writes the response.
// Notifications answer 202 with no body.
func (a *API) serveMCP(w http.ResponseWriter, r *http.Request, backend *mcpBackend) {
	w.Header().Set("Cache-Control", "no-store")
	// Reject simple-request content types: with cookie auth on
	// /api/v1/mcp a cross-site form/fetch must not be able to smuggle a
	// JSON-RPC body past the Origin check as text/plain.
	if ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))); ct != "" &&
		!strings.HasPrefix(ct, "application/json") &&
		!strings.HasSuffix(strings.Split(ct, ";")[0], "+json") {
		writeError(w, http.StatusUnsupportedMediaType, "content-type must be application/json")
		return
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mcpMaxBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeJSON(w, http.StatusOK, mcpRPCError(nil, mcp.CodeParse, "invalid JSON"))
		return
	}
	meta := mcpAuditMeta{ip: a.rateLimitIP(r), userAgent: r.UserAgent(), path: r.URL.Path}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || !json.Valid(raw) {
		writeJSON(w, http.StatusOK, mcpRPCError(nil, mcp.CodeParse, "invalid JSON"))
		return
	}
	if strings.HasPrefix(trimmed, "[") {
		var elements []json.RawMessage
		if err := json.Unmarshal(raw, &elements); err != nil || len(elements) == 0 {
			writeJSON(w, http.StatusOK, mcpRPCError(nil, mcp.CodeInvalidRequest, "invalid batch"))
			return
		}
		if len(elements) > mcpMaxBatch {
			writeJSON(w, http.StatusOK, mcpRPCError(nil, mcp.CodeInvalidRequest, "batch too large"))
			return
		}
		out := []mcp.Response{}
		for _, element := range elements {
			var req mcp.Request
			if err := json.Unmarshal(element, &req); err != nil {
				out = append(out, mcpRPCError(nil, mcp.CodeInvalidRequest, "invalid request"))
				continue
			}
			if resp := a.mcpDispatch(r.Context(), backend, req, meta); resp != nil {
				out = append(out, *resp)
			}
		}
		if len(out) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	var req mcp.Request
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSON(w, http.StatusOK, mcpRPCError(nil, mcp.CodeInvalidRequest, "invalid request"))
		return
	}
	resp := a.mcpDispatch(r.Context(), backend, req, meta)
	if resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func mcpRPCError(id json.RawMessage, code int, message string) mcp.Response {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	return mcp.Response{JSONRPC: "2.0", ID: id, Error: &mcp.RPCError{Code: code, Message: message}}
}

type mcpAuditMeta struct {
	ip        string
	userAgent string
	path      string
}

// mcpDispatch handles one JSON-RPC request. It returns nil for
// notifications, which must never trigger side effects or a response.
func (a *API) mcpDispatch(ctx context.Context, b *mcpBackend, req mcp.Request, meta mcpAuditMeta) *mcp.Response {
	if strings.HasPrefix(req.Method, "notifications/") {
		return nil
	}
	if len(req.ID) == 0 {
		// A request without an id is a notification by definition.
		return nil
	}
	// Fail closed on a backend with no authenticated identity: several
	// ACL helpers treat a nil user as unrestricted for internal callers,
	// so a nil-user backend must never reach a tool handler.
	if b == nil || b.userID == uuid.Nil || b.teamID == uuid.Nil {
		return &mcp.Response{JSONRPC: "2.0", ID: req.ID, Error: &mcp.RPCError{Code: mcp.CodeInternal, Message: "unauthenticated"}}
	}
	if len(req.Method) > 128 {
		return &mcp.Response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &mcp.RPCError{Code: mcp.CodeInvalidRequest, Message: "invalid method"}}
	}
	// JSON-RPC ids are string, number or null — never object/array/bool.
	if id := strings.TrimSpace(string(req.ID)); id != "null" && !strings.HasPrefix(id, "\"") {
		var num json.Number
		if err := json.Unmarshal(req.ID, &num); err != nil {
			return &mcp.Response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &mcp.RPCError{Code: mcp.CodeInvalidRequest, Message: "invalid id"}}
		}
	}
	reply := func(result any, rpcErr *mcp.RPCError) *mcp.Response {
		return &mcp.Response{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rpcErr}
	}
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		return reply(nil, &mcp.RPCError{Code: mcp.CodeInvalidRequest, Message: "jsonrpc must be 2.0"})
	}
	if req.Method != "tools/call" {
		// initialize/ping/tools/list are cheap but not free (tools/list
		// builds the catalog); bound them per credential too.
		if ok, _ := a.requestLimiter().allow(b.mcpRateKey()+":meta", mcpRatePerMinute, time.Minute); !ok {
			return reply(nil, &mcp.RPCError{Code: mcp.CodeInternal, Message: "rate limit exceeded"})
		}
	}
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &params)
		}
		return reply(map[string]any{
			"protocolVersion": mcp.NegotiateProtocolVersion(params.ProtocolVersion),
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "dockfin", "version": version.Version},
			"instructions":    mcpInstructions,
		}, nil)
	case "ping":
		return reply(map[string]any{}, nil)
	case "tools/list":
		return reply(map[string]any{"tools": mcpCallableTools(b)}, nil)
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if len(req.Params) == 0 || json.Unmarshal(req.Params, &params) != nil || strings.TrimSpace(params.Name) == "" {
			return reply(nil, &mcp.RPCError{Code: mcp.CodeInvalidParams, Message: "tools/call requires a tool name"})
		}
		args := map[string]any{}
		if len(params.Arguments) > 0 && string(params.Arguments) != "null" {
			if err := json.Unmarshal(params.Arguments, &args); err != nil || args == nil {
				return reply(nil, &mcp.RPCError{Code: mcp.CodeInvalidParams, Message: "arguments must be an object"})
			}
		}
		return reply(a.mcpCallTool(ctx, b, strings.TrimSpace(params.Name), args, meta), nil)
	default:
		return reply(nil, &mcp.RPCError{Code: mcp.CodeMethodNotFound, Message: "unknown method"})
	}
}

// mcpCallTool is the central enforcement point: rate limit, scope,
// destructive confirm, handler (panic-safe), audit. Tool failures are
// isError results, per MCP, so the agent can read and react.
func (a *API) mcpCallTool(ctx context.Context, b *mcpBackend, name string, args map[string]any, meta mcpAuditMeta) (result map[string]any) {
	if len(name) > 128 {
		name = name[:128]
	}
	tool, known := mcpFindTool(name)
	outcome := "error"
	status := http.StatusInternalServerError
	defer func() {
		a.mcpAudit(ctx, b, name, tool, args, outcome, status, meta)
	}()

	if ok, _ := a.requestLimiter().allow(b.mcpRateKey(), mcpRatePerMinute, time.Minute); !ok {
		outcome, status = "rate_limited", http.StatusTooManyRequests
		return mcpToolError("rate limit exceeded: at most 120 tool calls per minute")
	}
	if !known {
		outcome, status = "unknown_tool", http.StatusBadRequest
		return mcpToolError(fmt.Sprintf("unknown tool %q", name))
	}
	if !b.hasScope(tool.Scope) {
		outcome, status = "scope_denied", http.StatusForbidden
		return mcpToolError(fmt.Sprintf("insufficient scope: %s requires the %s scope", name, tool.Scope))
	}
	if tool.Destructive && !argBool(args, "confirm") {
		outcome, status = "confirm_required", http.StatusForbidden
		return mcpToolError(fmt.Sprintf("%s is destructive; re-call with confirm=true to proceed", name))
	}

	value, err := func() (value any, err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				value, err = nil, errors.New("internal error")
			}
		}()
		return tool.Handler(ctx, b, args)
	}()
	if err != nil {
		outcome, status = "error", http.StatusInternalServerError
		return mcpToolError(mcpSafeErrorText(err))
	}
	payload, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		outcome, status = "error", http.StatusInternalServerError
		return mcpToolError("internal error: encode result")
	}
	// Bound the response: the payload is sent twice (text +
	// structuredContent), so an unbounded handler result is an easy
	// memory/bandwidth amplifier for a read token.
	const mcpMaxResultBytes = 256 << 10
	if len(payload) > mcpMaxResultBytes {
		outcome, status = "error", http.StatusInternalServerError
		return mcpToolError("tool result too large; narrow the request (limit/tail)")
	}
	outcome, status = "success", http.StatusOK
	structured, ok := value.(map[string]any)
	if !ok {
		if value == nil {
			structured = map[string]any{}
			payload = []byte("{}")
		} else {
			structured = map[string]any{"result": value}
		}
	}
	return map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(payload)}},
		"structuredContent": structured,
		"isError":           false,
	}
}

func mcpToolError(message string) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": message}},
		"isError": true,
	}
}

// mcpSafeErrorText redacts credential-shaped substrings and caps length
// before handler errors reach the agent.
func mcpSafeErrorText(err error) string {
	text := redact.Secrets(err.Error())
	if len(text) > 2000 {
		text = text[:2000]
	}
	if strings.TrimSpace(text) == "" {
		return "tool failed"
	}
	return text
}

// mcpAuditResourceID extracts an id-like argument for the audit row. Only
// UUID-shaped values under id-like keys are recorded; every other argument
// value stays out of the audit log entirely.
func mcpAuditResourceID(args map[string]any) string {
	for _, key := range []string{"id", "application_id", "service_id", "database_id", "server_id", "project_id", "environment_id", "deployment_id", "resource_id"} {
		if raw := argStr(args, key); raw != "" {
			if id, err := uuid.Parse(raw); err == nil {
				return id.String()
			}
		}
	}
	// Deterministic scan of remaining *_id keys.
	keys := make([]string, 0, len(args))
	for key := range args {
		if strings.HasSuffix(key, "_id") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		if raw := argStr(args, key); raw != "" {
			if id, err := uuid.Parse(raw); err == nil {
				return id.String()
			}
		}
	}
	return ""
}

func mcpAuditSafe(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if len(s) > max {
		s = s[:max]
	}
	return s
}

// mcpAudit records every tools/call. Summary carries tool, required scope,
// granted scopes and outcome only — never argument values except the
// UUID resource id.
func (a *API) mcpAudit(ctx context.Context, b *mcpBackend, name string, tool mcpTool, args map[string]any, outcome string, status int, meta mcpAuditMeta) {
	if a == nil || a.Store == nil {
		return
	}
	uid := b.userID
	// The tool name is attacker-controlled for unknown tools: keep only
	// a short, control-character-free form in the audit row so a call
	// cannot bloat the log or forge summary fields.
	safeName := mcpAuditSafe(name, 128)
	summary := fmt.Sprintf("mcp tool %s scope=%s scopes=%s result=%s",
		safeName, string(tool.Scope), strings.Join(b.scopes, ","), outcome)
	if b.tokenID != uuid.Nil {
		summary += " token=" + b.tokenID.String()
	}
	auditCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = a.Store.InsertAuditLog(auditCtx, store.AuditLog{
		TeamID:       b.teamID,
		UserID:       &uid,
		ActorEmail:   b.userEmail,
		Method:       http.MethodPost,
		Path:         meta.path,
		Action:       safeName,
		Category:     "mcp",
		Summary:      summary,
		ResourceType: tool.Group,
		ResourceID:   mcpAuditResourceID(args),
		StatusCode:   status,
		IP:           meta.ip,
		UserAgent:    mcpAuditSafe(meta.userAgent, 256),
	})
}

// --- token CRUD + catalog + activity (session only, wired in api.go) -------

func (a *API) handleListMCPTokens(w http.ResponseWriter, r *http.Request) {
	// ?scope=team (team admins only) lists every token on the team so a
	// leaked token can be found and revoked even if its owner is away.
	// Metadata only — hashes never serialise.
	if r.URL.Query().Get("scope") == "team" {
		if !isTeamAdmin(r) {
			writeError(w, http.StatusForbidden, "admin or owner role required")
			return
		}
		list, err := a.Store.ListMCPTokensForTeam(r.Context(), currentTeamID(r))
		if err != nil {
			mapStoreErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tokens": list, "mcp_tokens": list})
		return
	}
	list, err := a.Store.ListMCPTokens(r.Context(), currentTeamID(r), currentUser(r).ID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": list, "mcp_tokens": list})
}

// mcpValidateRequestedScopes checks who may grant which scopes: read for
// any member; write/deploy/destructive for team admins/owners; admin only
// for instance admins.
func mcpValidateRequestedScopes(scopes []string, teamAdmin, instanceAdmin bool) error {
	for _, s := range scopes {
		switch mcpScope(s) {
		case scopeRead:
		case scopeWrite, scopeDeploy, scopeDestructive:
			if !teamAdmin {
				return fmt.Errorf("the %s scope requires a team admin or owner", s)
			}
		case scopeAdmin:
			if !instanceAdmin {
				return errors.New("the admin scope requires an instance admin")
			}
		default:
			return fmt.Errorf("unknown scope %q", s)
		}
	}
	return nil
}

func (a *API) handleCreateMCPToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name          string   `json:"name"`
		Scopes        []string `json:"scopes"`
		ExpiresInDays *int     `json:"expires_in_days"`
		ExpiresDays   *int     `json:"expires_days"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" || len(name) > 120 || strings.ContainsAny(name, "\r\n\x00") {
		writeError(w, http.StatusBadRequest, "name required (max 120 characters)")
		return
	}
	scopes, err := store.NormalizeMCPScopes(body.Scopes)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	days := 0
	if body.ExpiresInDays != nil {
		days = *body.ExpiresInDays
	} else if body.ExpiresDays != nil {
		days = *body.ExpiresDays
	}
	if days < 0 || days > 365 {
		writeError(w, http.StatusBadRequest, "expires_in_days must be between 0 (never) and 365")
		return
	}
	instanceAdmin := a.mcpInstanceAdmin(r.Context(), currentUser(r).ID)
	if err := mcpValidateRequestedScopes(scopes, isTeamAdmin(r), instanceAdmin); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	plain, err := store.NewMCPTokenPlaintext()
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	var expires *time.Time
	if days > 0 {
		t := time.Now().UTC().Add(time.Duration(days) * 24 * time.Hour)
		expires = &t
	}
	tok, err := a.Store.CreateMCPToken(r.Context(), currentTeamID(r), currentUser(r).ID, name, plain, scopes, expires)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	// Plaintext is returned exactly once, here; never cache it.
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"token": tok, "plaintext": plain, "mcp_token": tok})
}

func (a *API) handleRevokeMCPToken(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if isTeamAdmin(r) {
		err = a.Store.RevokeMCPTokenForTeam(r.Context(), currentTeamID(r), id)
	} else {
		err = a.Store.RevokeMCPToken(r.Context(), currentTeamID(r), currentUser(r).ID, id)
	}
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}

// handleMCPToolsCatalog serves GET /api/v1/mcp/tools for the UI: every
// tool grouped, each marked callable or not for this session's scopes.
func (a *API) handleMCPToolsCatalog(w http.ResponseWriter, r *http.Request) {
	backend := a.mcpBackendForAPIRequest(r)
	type group struct {
		Name  string           `json:"name"`
		Tools []map[string]any `json:"tools"`
	}
	groups := []group{}
	index := map[string]int{}
	flat := []map[string]any{}
	for _, t := range mcpDispatchTools() {
		desc := mcpToolDescriptor(t)
		desc["callable"] = backend.hasScope(t.Scope)
		flat = append(flat, desc)
		i, ok := index[t.Group]
		if !ok {
			groups = append(groups, group{Name: t.Group, Tools: []map[string]any{}})
			i = len(groups) - 1
			index[t.Group] = i
		}
		groups[i].Tools = append(groups[i].Tools, desc)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"groups": groups,
		"tools":  flat,
		"scopes": backend.scopes,
		"count":  len(flat),
	})
}

// handleMCPActivity serves GET /api/v1/mcp/activity: recent MCP audit rows.
// Team admins see the whole team; members see only their own activity.
func (a *API) handleMCPActivity(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	page, err := a.Store.QueryAuditLogs(r.Context(), store.AuditQuery{
		TeamID:   currentTeamID(r),
		Category: "mcp",
		Limit:    limit,
	})
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	admin := isTeamAdmin(r)
	me := currentUser(r).ID
	activity := make([]map[string]any, 0, len(page.Logs))
	// audit_logs must be filtered exactly like activity: returning the raw
	// page leaked every team member's MCP rows (IP, user agent, summaries)
	// to any member, and total disclosed the unfiltered count.
	logs := make([]store.AuditLog, 0, len(page.Logs))
	for _, row := range page.Logs {
		if !admin && (row.UserID == nil || *row.UserID != me) {
			continue
		}
		logs = append(logs, row)
		activity = append(activity, map[string]any{
			"id": row.ID, "created_at": row.CreatedAt, "tool": row.Action,
			"success": row.StatusCode < 400, "resource_id": row.ResourceID,
			"user_name": row.ActorEmail,
		})
	}
	// Never return the raw audit rows here: they carry every team
	// member's IP, user agent and summary, and the member filter above
	// must apply to everything in the response, not just "activity".
	total := len(activity)
	if admin {
		total = int(page.Total)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"activity": activity,
		"total":    total,
	})
}
