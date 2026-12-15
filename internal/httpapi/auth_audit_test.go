package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
	"golang.org/x/oauth2"
)

// A successful login must not wipe the shared per-IP failure bucket, or an
// attacker could reset the throttle by interleaving logins to an account
// they control.
func TestLoginLimiterSuccessDoesNotClearIPBucket(t *testing.T) {
	l := &loginLimiter{attempts: map[string][]time.Time{}}
	for i := 0; i < loginMaxFails; i++ {
		l.fail("203.0.113.1")
	}
	if l.allow("203.0.113.1") {
		t.Fatal("bucket at cap should deny")
	}
	l.success("203.0.113.1")
	if l.allow("203.0.113.1") {
		t.Fatal("success must not clear the IP bucket")
	}
	l.clear("203.0.113.1")
	if !l.allow("203.0.113.1") {
		t.Fatal("clear should drop the bucket")
	}
}

func TestLoginLimiterAccountBucket(t *testing.T) {
	l := &loginLimiter{attempts: map[string][]time.Time{}}
	acct := accountLimitKey("  Owner@Example.COM ")
	if acct != "acct:owner@example.com" {
		t.Fatalf("account key %q", acct)
	}
	for i := 0; i < loginAccountMax; i++ {
		l.fail(acct)
	}
	if l.allowLimit(acct, loginAccountMax) {
		t.Fatal("account bucket at cap should deny across IPs")
	}
	if !l.allow("198.51.100.9") {
		t.Fatal("a fresh IP bucket should still allow")
	}
	l.clear(acct)
	if !l.allowLimit(acct, loginAccountMax) {
		t.Fatal("clearing the account bucket after success should allow")
	}
}

// Buckets for IPs that never return must be reclaimed; previously allow()
// returned early for a new key before the GC check, so rotating source IPs
// grew the map without bound.
func TestLoginLimiterGCsExpiredBuckets(t *testing.T) {
	l := &loginLimiter{attempts: map[string][]time.Time{}}
	old := time.Now().Add(-time.Hour)
	for i := 0; i < loginLimiterKeys+10; i++ {
		l.attempts[fmt.Sprintf("192.0.2.%d", i)] = []time.Time{old}
	}
	if !l.allow("203.0.113.99") {
		t.Fatal("new key should allow")
	}
	if len(l.attempts) > 10 {
		t.Fatalf("expired buckets not reclaimed: %d remain", len(l.attempts))
	}
}

func TestLoginLimiterFailSliceCapped(t *testing.T) {
	l := &loginLimiter{attempts: map[string][]time.Time{}}
	for i := 0; i < 500; i++ {
		l.fail("203.0.113.2")
	}
	if got := len(l.attempts["203.0.113.2"]); got > loginAccountMax {
		t.Fatalf("fail slice grew to %d, cap is %d", got, loginAccountMax)
	}
}

func TestForgotPasswordLimiterCap(t *testing.T) {
	l := &loginLimiter{attempts: map[string][]time.Time{}, window: time.Hour, max: 5}
	for i := 0; i < 5; i++ {
		if !l.allow("forgot-email:a@example.com") {
			t.Fatalf("request %d should allow", i)
		}
		l.fail("forgot-email:a@example.com")
	}
	if l.allow("forgot-email:a@example.com") {
		t.Fatal("sixth reset request within the hour should be capped")
	}
}

func TestValidEmailAddress(t *testing.T) {
	for _, ok := range []string{"owner@example.com", "a.b+tag@sub.example.co", "admin@localhost"} {
		if !validEmailAddress(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "no-at-sign", "a@", "@example.com", "a b@example.com",
		"Owner <owner@example.com>", "owner@example.com ", "a@@example.com"} {
		if validEmailAddress(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

// API tokens (synthetic session, uuid.Nil) must not mutate account 2FA.
func TestRequireSessionAuthRejectsAPIToken(t *testing.T) {
	mk := func(sess *store.Session) (*httptest.ResponseRecorder, *http.Request) {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/2fa/disable", nil)
		if sess != nil {
			r = r.WithContext(context.WithValue(r.Context(), ctxSession, sess))
		}
		return httptest.NewRecorder(), r
	}
	w, r := mk(&store.Session{ID: uuid.Nil})
	if requireSessionAuth(w, r) || w.Code != http.StatusForbidden {
		t.Fatalf("api token session must be rejected, code %d", w.Code)
	}
	w, r = mk(nil)
	if requireSessionAuth(w, r) || w.Code != http.StatusForbidden {
		t.Fatalf("missing session must be rejected, code %d", w.Code)
	}
	w, r = mk(&store.Session{ID: uuid.New()})
	if !requireSessionAuth(w, r) {
		t.Fatal("real session should pass")
	}
}

func TestTOTPGuardChallengeCapAndReplay(t *testing.T) {
	g := &totpGuard{fails: map[uuid.UUID]int{}, usedCode: map[string]time.Time{}}
	id := uuid.New()
	for i := 1; i < maxChallengeFails; i++ {
		if g.challengeFailed(id) {
			t.Fatalf("challenge burned early at %d fails", i)
		}
	}
	if !g.challengeFailed(id) {
		t.Fatal("challenge should burn at the fail cap")
	}
	user := uuid.New()
	if g.codeReplayed(user, "123456") {
		t.Fatal("first use is not a replay")
	}
	if !g.codeReplayed(user, "123456") {
		t.Fatal("second use of the same code inside the window is a replay")
	}
	if g.codeReplayed(uuid.New(), "123456") {
		t.Fatal("same code for a different user is not a replay")
	}
	if g.codeReplayed(user, "654321") {
		t.Fatal("a different code is not a replay")
	}
}

func TestRecoveryCodesEntropyAndUniqueness(t *testing.T) {
	codes, err := generateRecoveryCodes(8)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range codes {
		if len(c) < 14 {
			t.Fatalf("recovery code %q too short (want >=80-bit)", c)
		}
		if seen[c] {
			t.Fatalf("duplicate recovery code %q", c)
		}
		seen[c] = true
	}
}

func TestAPITokenSensitivePathsExpanded(t *testing.T) {
	sensitive := []string{
		"/api/v1/settings",
		"/api/v1/settings/backup",
		"/api/v1/settings/oauth",
		"/api/v1/applications/x/files/content",
		"/api/v1/servers/x/export",
		"/api/v1/integration-tokens",
		"/api/v1/secret-manager",
		"/api/v1/api-tokens",
		"/api/v1/team/invitations",
		"/api/v1/audit-logs",
		"/api/v1/servers/x/proxy/dynamic",
		"/api/v1/cloud-init-scripts",
		"/api/v1/scheduled-tasks",
		"/api/v1/notifications",
		"/api/v1/s3-storages",
		"/api/v1/docker-registries",
		"/api/v1/git-sources/x/install-url",
	}
	for _, p := range sensitive {
		if apiTokenAllows([]string{"read"}, http.MethodGet, p) {
			t.Errorf("read token must not GET %s", p)
		}
		if !apiTokenAllows([]string{"read:sensitive"}, http.MethodGet, p) {
			t.Errorf("read:sensitive token should GET %s", p)
		}
	}
	if !apiTokenAllows([]string{"read"}, http.MethodGet, "/api/v1/applications") {
		t.Error("read token should still GET applications")
	}
	if !apiTokenAllows([]string{"read"}, http.MethodGet, "/api/v1/git-sources") {
		t.Error("read token should still list git sources")
	}
}

func TestDeployAbilityPathTightened(t *testing.T) {
	if apiTokenAllows([]string{"deploy"}, http.MethodPost, "/api/v1/applications/x/deploy/extra") {
		t.Fatal("deploy ability must not match arbitrary /deploy/ subpaths")
	}
	if !apiTokenAllows([]string{"deploy"}, http.MethodPost, "/api/v1/applications/x/previews/deploy") {
		t.Fatal("deploy ability should allow preview deploy")
	}
	if !apiTokenAllows([]string{"deploy"}, http.MethodPost, "/api/v1/deployments/x/cancel") {
		t.Fatal("deploy ability should allow deployment cancel")
	}
}

func TestClientIPAllowedSeparators(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "203.0.113.10:9999"
	for _, list := range []string{"10.0.0.1;203.0.113.10", "10.0.0.1\n203.0.113.10", "10.0.0.1 203.0.113.10"} {
		if !clientIPAllowed(r, list) {
			t.Errorf("allowlist %q should allow", list)
		}
	}
	if clientIPAllowed(r, "garbage") {
		t.Error("unparseable allowlist must fail closed")
	}
}

func TestAzureProfileEmailTrust(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"abc","mail":"victim@example.com","displayName":"V"}`))
	}))
	defer srv.Close()
	tok := &oauth2.Token{AccessToken: "t"}

	// Multi-tenant (common): mail is attacker-controllable, so it must not
	// be treated as verified for linking to an existing account.
	p, err := fetchOauthProfile(context.Background(), &oauth2.Config{}, tok, srv.URL, "azure", false)
	if err != nil {
		t.Fatal(err)
	}
	if p.EmailVerified {
		t.Fatal("azure common-tenant email must not be verified")
	}
	if !p.RegisterUnverified {
		t.Fatal("azure sign-in may still create a fresh account")
	}
	// Single tenant: admin-controlled mail may link.
	p, err = fetchOauthProfile(context.Background(), &oauth2.Config{}, tok, srv.URL, "azure", true)
	if err != nil {
		t.Fatal(err)
	}
	if !p.EmailVerified {
		t.Fatal("azure single-tenant email should be trusted")
	}
}

func TestValidateOauthBaseURL(t *testing.T) {
	for _, ok := range []string{"https://auth.example.com", "http://192.168.1.10:9000/authentik"} {
		if err := validateOauthBaseURL(ok); err != nil {
			t.Errorf("%q should be allowed: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"https://169.254.169.254/latest",
		"https://metadata.google.internal",
		"https://user:pass@auth.example.com",
		"https://auth.example.com?next=/evil",
		"https://auth.example.com#frag",
		"ftp://auth.example.com",
		"auth.example.com",
		"",
	} {
		if err := validateOauthBaseURL(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

func TestBuildOauthProviderSpecHardening(t *testing.T) {
	if _, err := buildOauthProviderSpec(context.Background(), "azure",
		&store.OauthMaterial{Tenant: "../../evil"}); err == nil {
		t.Fatal("azure tenant path injection must be rejected")
	}
	spec, err := buildOauthProviderSpec(context.Background(), "azure",
		&store.OauthMaterial{Tenant: "common"})
	if err != nil || spec.TrustEmail {
		t.Fatalf("common tenant must not trust email: %+v %v", spec, err)
	}
	spec, err = buildOauthProviderSpec(context.Background(), "azure",
		&store.OauthMaterial{Tenant: "contoso.onmicrosoft.com"})
	if err != nil || !spec.TrustEmail {
		t.Fatalf("specific tenant should trust email: %+v %v", spec, err)
	}
	if _, err := buildOauthProviderSpec(context.Background(), "authentik",
		&store.OauthMaterial{BaseURL: "http://169.254.169.254"}); err == nil {
		t.Fatal("authentik metadata base URL must be rejected")
	}
	if _, err := buildOauthProviderSpec(context.Background(), "gitlab",
		&store.OauthMaterial{BaseURL: "https://gitlab.example.com?x=1"}); err == nil {
		t.Fatal("gitlab base URL with query must be rejected")
	}
}

func TestRawOauthStrStrict(t *testing.T) {
	m := map[string]any{"id": true, "sub": map[string]any{"x": 1}, "email": "a@example.com", "n": float64(42)}
	if got := rawOauthStr(m, "id"); got != "" {
		t.Fatalf("bool id stringified to %q", got)
	}
	if got := rawOauthStr(m, "sub"); got != "" {
		t.Fatalf("object sub stringified to %q", got)
	}
	if got := rawOauthStr(m, "email"); got != "a@example.com" || rawOauthStr(m, "n") != "42" {
		t.Fatal("string/number claims should still parse")
	}
	if strings.Contains(rawOauthStr(m, "missing"), "x") {
		t.Fatal("missing key must be empty")
	}
}

func TestCookieSessionToken(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	if cookieSessionToken(r) != "" {
		t.Fatal("no cookie should give empty token")
	}
	r.AddCookie(&http.Cookie{Name: "dockfin_session", Value: "cookie-tok"})
	if cookieSessionToken(r) != "cookie-tok" {
		t.Fatal("cookie token not read")
	}
}
