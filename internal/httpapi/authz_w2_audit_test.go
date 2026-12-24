package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dockfin/dockfin/internal/config"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

// A plain member can mint a root/* API token, which maps to every MCP
// scope; destructive must be stripped at use time unless the user is a
// team owner/admin (or instance admin) right now. Same for an MCP token
// minted while admin and kept after demotion.
func TestMCPStripDestructive(t *testing.T) {
	all := []string{"read", "write", "deploy", "admin", "destructive"}
	join := func(s []string) string { return strings.Join(s, ",") }
	if got := join(mcpStripDestructive(all, "member", false)); got != "read,write,deploy,admin" {
		t.Errorf("member => %s", got)
	}
	if got := join(mcpStripDestructive(all, "", false)); got != "read,write,deploy,admin" {
		t.Errorf("no role => %s", got)
	}
	for _, role := range []string{"owner", "admin"} {
		if got := join(mcpStripDestructive(all, role, false)); got != join(all) {
			t.Errorf("%s => %s", role, got)
		}
	}
	if got := join(mcpStripDestructive(all, "member", true)); got != join(all) {
		t.Errorf("instance admin => %s", got)
	}
	// End to end through the ability mapping a member's root token uses.
	scopes := mcpStripDestructive(mcpStripAdmin(mcpScopesForAbilities([]string{"root"}), false), "member", false)
	if got := join(scopes); got != "read,write,deploy" {
		t.Errorf("member root token scopes => %s", got)
	}
}

func TestCSRFOriginCheck(t *testing.T) {
	api := &API{Cfg: &config.Config{CORSOrigins: []string{"http://localhost:5173"}}}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := api.csrfOriginCheck(next)
	cases := []struct {
		name   string
		method string
		cookie bool
		origin string
		fetch  string
		want   int
	}{
		{"same-origin post", "POST", true, "https://panel.example.com", "", 200},
		{"sibling subdomain post", "POST", true, "https://app.example.com", "", 403},
		{"cross-site post", "POST", true, "https://evil.test", "", 403},
		{"configured dev origin", "POST", true, "http://localhost:5173", "", 200},
		{"no cookie bearer post", "POST", false, "https://evil.test", "", 200},
		{"cookie get cross-origin", "GET", true, "https://evil.test", "", 200},
		{"cookie post no origin same-origin fetch", "POST", true, "", "same-origin", 200},
		{"cookie post no origin same-site fetch", "POST", true, "", "same-site", 403},
		{"cookie post no origin cross-site fetch", "POST", true, "", "cross-site", 403},
		{"cookie post no headers (non-browser)", "POST", true, "", "", 200},
		{"cookie delete sibling", "DELETE", true, "https://app.example.com", "", 403},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(tc.method, "https://panel.example.com/api/v1/teams", nil)
		if tc.cookie {
			r.AddCookie(&http.Cookie{Name: "dockfin_session", Value: "tok"})
		}
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if tc.fetch != "" {
			r.Header.Set("Sec-Fetch-Site", tc.fetch)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: got %d want %d", tc.name, w.Code, tc.want)
		}
	}
}

func TestSensitiveAPIPathsCoverLogsAndTerminal(t *testing.T) {
	for _, p := range []string{
		"/api/v1/applications/x/logs/stream",
		"/api/v1/databases/x/logs/stream",
		"/api/v1/services/x/logs/stream",
		"/api/v1/deployments/x/logs/stream",
		"/api/v1/servers/x/proxy/logs",
		"/api/v1/terminal/sessions/x",
	} {
		if !isSensitiveAPIPath(p) {
			t.Errorf("%s must require read:sensitive", p)
		}
	}
	if isSensitiveAPIPath("/api/v1/applications") {
		t.Error("plain application list must stay readable with read")
	}
}

// Secret reveal/export: browser sessions need fresh strong auth; API
// tokens (nil session id) are ability-gated elsewhere and pass.
func TestRequireStepUpForSession(t *testing.T) {
	mk := func(sess *store.Session, cookie string) (*httptest.ResponseRecorder, *http.Request) {
		r := httptest.NewRequest("GET", "/api/v1/env-vars/x/reveal", nil)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "dockfin_session", Value: cookie})
		}
		ctx := context.WithValue(r.Context(), ctxSession, sess)
		return httptest.NewRecorder(), r.WithContext(ctx)
	}
	// API token request: passes.
	w, r := mk(&store.Session{ID: uuid.Nil}, "")
	if !requireStepUpForSession(w, r) {
		t.Error("api token must pass step-up-for-session")
	}
	// Stale session: blocked with step_up_required.
	w, r = mk(&store.Session{ID: uuid.New()}, "stale-token-w2")
	if requireStepUpForSession(w, r) || w.Code != http.StatusForbidden ||
		!strings.Contains(w.Body.String(), "step_up_required") {
		t.Errorf("stale session: code=%d body=%s", w.Code, w.Body.String())
	}
	// Fresh session: passes.
	markStrongAuth("fresh-token-w2")
	w, r = mk(&store.Session{ID: uuid.New()}, "fresh-token-w2")
	if !requireStepUpForSession(w, r) {
		t.Error("fresh session must pass")
	}
}

func TestSecurityHeadersHSTS(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	h := securityHeaders(next)
	r := httptest.NewRequest("GET", "https://panel.example.com/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if got := w.Header().Get("Strict-Transport-Security"); got != "max-age=31536000" {
		t.Errorf("https HSTS = %q", got)
	}
	r = httptest.NewRequest("GET", "http://panel.example.com/", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if got := w.Header().Get("Strict-Transport-Security"); got != "" {
		t.Errorf("http HSTS = %q, want empty", got)
	}
}

func TestMCPSystemStatusToolsAdminScope(t *testing.T) {
	for _, tool := range mcpDispatchTools() {
		if tool.Name == "updater_status" || tool.Name == "panel_https_status" {
			if tool.Scope != scopeAdmin {
				t.Errorf("%s scope = %s, want admin", tool.Name, tool.Scope)
			}
		}
	}
}
