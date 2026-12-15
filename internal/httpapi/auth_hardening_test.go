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
	"github.com/dockfin/dockfin/internal/crypto"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/testkit"
	"github.com/google/uuid"
)

func stepUpRequest(token string, sessID uuid.UUID) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/2fa/setup", nil)
	if token != "" {
		r.AddCookie(&http.Cookie{Name: "dockfin_session", Value: token})
	}
	ctx := context.WithValue(r.Context(), ctxSession, &store.Session{ID: sessID, UserID: uuid.New()})
	return r.WithContext(ctx)
}

func TestRequireStepUpGate(t *testing.T) {
	// No recent strong auth: 403 with machine-readable code.
	rec := httptest.NewRecorder()
	if requireStepUp(rec, stepUpRequest("tok-stale", uuid.New())) {
		t.Fatal("stale session must not pass step-up gate")
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["code"] != "step_up_required" {
		t.Fatalf("body %s err %v", rec.Body.String(), err)
	}

	// Fresh strong auth passes.
	markStrongAuth("tok-fresh")
	defer globalStepUp.forget("tok-fresh")
	rec = httptest.NewRecorder()
	if !requireStepUp(rec, stepUpRequest("tok-fresh", uuid.New())) {
		t.Fatal("fresh session should pass step-up gate")
	}

	// API tokens (synthetic nil session) can never step up, even if a
	// token value somehow has a strong-auth entry.
	markStrongAuth("tok-api")
	defer globalStepUp.forget("tok-api")
	rec = httptest.NewRecorder()
	if requireStepUp(rec, stepUpRequest("tok-api", uuid.Nil)) {
		t.Fatal("API token must never pass step-up gate")
	}
}

func TestStepUpExpiry(t *testing.T) {
	s := &stepUpStore{strong: map[string]time.Time{}, now: time.Now}
	base := time.Now()
	s.now = func() time.Time { return base }
	s.mark("tok")
	if !s.fresh("tok") {
		t.Fatal("just-marked token should be fresh")
	}
	s.now = func() time.Time { return base.Add(stepUpWindow - time.Second) }
	if !s.fresh("tok") {
		t.Fatal("inside window should be fresh")
	}
	s.now = func() time.Time { return base.Add(stepUpWindow + time.Second) }
	if s.fresh("tok") {
		t.Fatal("past window must not be fresh")
	}
	if s.fresh("") || s.fresh("never-marked") {
		t.Fatal("empty/unknown token must not be fresh")
	}
}

func TestStepUpMiddleware(t *testing.T) {
	a := &API{}
	called := false
	h := a.requireStepUpMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, stepUpRequest("tok-mw", uuid.New()))
	if called || rec.Code != http.StatusForbidden {
		t.Fatalf("middleware let stale session through: called=%v code=%d", called, rec.Code)
	}
	markStrongAuth("tok-mw")
	defer globalStepUp.forget("tok-mw")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, stepUpRequest("tok-mw", uuid.New()))
	if !called || rec.Code != http.StatusOK {
		t.Fatalf("middleware blocked fresh session: called=%v code=%d", called, rec.Code)
	}
}

// The Postgres-backed auth throttle must share one failure budget: hits
// recorded through one API instance count against another (replica).
func TestAuthThrottlePostgresShared(t *testing.T) {
	st := testkit.OpenStore(t)
	cfg := &config.Config{RateLimitStore: "postgres"}
	a1 := &API{Cfg: cfg, Store: st}
	a2 := &API{Cfg: cfg, Store: st}
	ctx := context.Background()
	key := "acct:shared-" + uuid.NewString() + "@example.com"
	th1, th2 := a1.loginThrottle(), a2.loginThrottle()
	if !th1.db() {
		t.Fatal("postgres throttle should be active")
	}
	for i := 0; i < 3; i++ {
		th1.fail(ctx, key)
	}
	if got := th2.count(ctx, key); got != 3 {
		t.Fatalf("replica 2 sees %d failures, want 3", got)
	}
	if th2.allowLimit(ctx, key, 3) {
		t.Fatal("shared budget at cap should deny on other replica")
	}
	th2.clear(ctx, key)
	if got := th1.count(ctx, key); got != 0 {
		t.Fatalf("clear on replica 2 left %d on replica 1", got)
	}
	// TOTP challenge burn + replay are shared too.
	challenge := uuid.New()
	for i := 0; i < maxChallengeFails-1; i++ {
		if a1.totpChallengeFailed(ctx, challenge) {
			t.Fatal("challenge burned early")
		}
	}
	if !a2.totpChallengeFailed(ctx, challenge) {
		t.Fatal("challenge should burn at cap across replicas")
	}
	userID := uuid.New()
	if a1.totpCodeReplayed(ctx, userID, "123456") {
		t.Fatal("first use is not a replay")
	}
	if !a2.totpCodeReplayed(ctx, userID, "123456") {
		t.Fatal("same code on other replica must be a replay")
	}
}

// Password reset revokes sessions AND API tokens.
func TestResetPasswordRevokesAPITokens(t *testing.T) {
	st := testkit.OpenStore(t)
	ctx := context.Background()
	user, team, err := st.CreateUserWithPersonalTeam(ctx, "reset-revoke@example.com", "Reset", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(ctx, `
		INSERT INTO api_tokens (user_id, team_id, name, token_hash, token_prefix, abilities)
		VALUES ($1, $2, 'ci', $3, 'dfin_test', ARRAY['read'])`,
		user.ID, team.ID, store.HashToken("dfin_test_secret")); err != nil {
		t.Fatal(err)
	}
	if err := st.CreatePasswordResetToken(ctx, user.Email, "reset-token-plain", time.Hour); err != nil {
		t.Fatal(err)
	}
	a := &API{Cfg: &config.Config{}, Store: st}
	body := strings.NewReader(`{"token":"reset-token-plain","password":"new-password-123"}`)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/reset-password", body)
	rec := httptest.NewRecorder()
	a.handleResetPassword(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("reset status %d body %s", rec.Code, rec.Body.String())
	}
	var n int
	if err := st.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM api_tokens WHERE user_id = $1`, user.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("api tokens survived password reset: %d", n)
	}
}

// POST /auth/step-up: wrong password fails and does not refresh; correct
// password refreshes the window for that session token only.
func TestHandleStepUp(t *testing.T) {
	st := testkit.OpenStore(t)
	ctx := context.Background()
	hash, err := crypto.HashPassword("correct-password-1")
	if err != nil {
		t.Fatal(err)
	}
	user, _, err := st.CreateUserWithPersonalTeam(ctx, "stepup@example.com", "Step", hash)
	if err != nil {
		t.Fatal(err)
	}
	a := &API{Cfg: &config.Config{}, Store: st}
	const tok = "stepup-session-token"
	defer globalStepUp.forget(tok)
	mkReq := func(body string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/step-up", strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: "dockfin_session", Value: tok})
		c := context.WithValue(r.Context(), ctxUser, user)
		c = context.WithValue(c, ctxSession, &store.Session{ID: uuid.New(), UserID: user.ID})
		return r.WithContext(c)
	}
	rec := httptest.NewRecorder()
	a.handleStepUp(rec, mkReq(`{"password":"wrong-password"}`))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password status %d body %s", rec.Code, rec.Body.String())
	}
	if globalStepUp.fresh(tok) {
		t.Fatal("failed step-up must not refresh window")
	}
	rec = httptest.NewRecorder()
	a.handleStepUp(rec, mkReq(`{"password":"correct-password-1"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("correct password status %d body %s", rec.Code, rec.Body.String())
	}
	if !globalStepUp.fresh(tok) {
		t.Fatal("successful step-up must refresh window")
	}
	// API-token synthetic session can never step up.
	r := mkReq(`{"password":"correct-password-1"}`)
	c := context.WithValue(r.Context(), ctxSession, &store.Session{ID: uuid.Nil, UserID: user.ID})
	rec = httptest.NewRecorder()
	a.handleStepUp(rec, r.WithContext(c))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("api token step-up status %d", rec.Code)
	}
}

// Route-level step-up wiring: a stale session cannot mint an API token
// (403 step_up_required) until POST /auth/step-up refreshes it.
func TestStepUpRouteGateApiTokenCreate(t *testing.T) {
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
	client := &http.Client{Timeout: 5 * time.Second}
	ownerToken := registerOwner(t, client, srv.URL)
	// Registration marks strong auth; forget it to simulate a session
	// older than stepUpWindow.
	globalStepUp.forget(ownerToken)
	defer globalStepUp.forget(ownerToken)

	do := func(path string, body map[string]any) (int, map[string]any) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+ownerToken)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		var parsed map[string]any
		_ = json.Unmarshal(raw, &parsed)
		return res.StatusCode, parsed
	}

	code, body := do("/api/v1/api-tokens", map[string]any{"name": "ci", "abilities": []string{"read"}})
	if code != http.StatusForbidden || body["code"] != "step_up_required" {
		t.Fatalf("stale token create: %d %v, want 403 step_up_required", code, body)
	}
	code, body = do("/api/v1/auth/step-up", map[string]any{"password": "password12345"})
	if code != http.StatusOK {
		t.Fatalf("step-up: %d %v", code, body)
	}
	code, body = do("/api/v1/api-tokens", map[string]any{"name": "ci", "abilities": []string{"read"}})
	if code != http.StatusCreated {
		t.Fatalf("token create after step-up: %d %v, want 201", code, body)
	}
}
