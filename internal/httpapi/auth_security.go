package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dockfin/dockfin/internal/crypto"
	"github.com/dockfin/dockfin/internal/mailer"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
)

// requireSessionAuth rejects API-token authentication for account-security
// mutations. The 2FA routes sit outside the enforceAPITokenPolicy group, so
// without this check even a read-only API token could set up, enable, or
// disable the owner's TOTP. A real session has a non-nil session id; API
// tokens get a synthetic session with uuid.Nil (see requireAuth).
func requireSessionAuth(w http.ResponseWriter, r *http.Request) bool {
	sess, _ := r.Context().Value(ctxSession).(*store.Session)
	if sess == nil || sess.ID == uuid.Nil {
		writeError(w, http.StatusForbidden, "session authentication required")
		return false
	}
	return true
}

// --- Step-up re-authentication ---
//
// A bare session cookie must not be enough to mint API tokens, enrol a
// passkey, change TOTP, or mutate instance settings: a hijacked session
// would otherwise become permanent. Sensitive actions require a strong
// authentication (password, TOTP, passkey, or OAuth sign-in) within
// stepUpWindow. API tokens can never step up (they have no session).
//
// State is keyed by the session-token hash and held in-process: after a
// restart or on another replica the entry is simply absent, which fails
// safe (the user is asked to re-authenticate once). Persisting
// sessions.last_strong_auth_at in the store is the multi-replica upgrade;
// see the residual report for the exact store proposal.
const stepUpWindow = 10 * time.Minute

type stepUpStore struct {
	mu     sync.Mutex
	strong map[string]time.Time // session token hash -> last strong auth
	now    func() time.Time
}

var globalStepUp = &stepUpStore{strong: map[string]time.Time{}, now: time.Now}

func (s *stepUpStore) mark(token string) {
	if token == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.strong) > 10000 {
		cut := s.now().Add(-stepUpWindow)
		for k, t := range s.strong {
			if t.Before(cut) {
				delete(s.strong, k)
			}
		}
	}
	s.strong[store.HashToken(token)] = s.now()
}

func (s *stepUpStore) fresh(token string) bool {
	if token == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.strong[store.HashToken(token)]
	if !ok {
		return false
	}
	if s.now().Sub(t) > stepUpWindow {
		delete(s.strong, store.HashToken(token))
		return false
	}
	return true
}

func (s *stepUpStore) forget(token string) {
	if token == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.strong, store.HashToken(token))
}

// requestSessionToken returns the browser session token (cookie first,
// then Bearer) for step-up bookkeeping.
func requestSessionToken(r *http.Request) string {
	if tok := cookieSessionToken(r); tok != "" {
		return tok
	}
	return bearerAuthToken(r)
}

// markStrongAuth records a fresh strong authentication for a session
// token. Called at session issuance (password/TOTP/passkey/OAuth login,
// registration) and after a successful step-up.
func markStrongAuth(token string) { globalStepUp.mark(token) }

// strongAuthFresh reports whether this request's session authenticated
// strongly within stepUpWindow. API-token requests are never fresh.
func strongAuthFresh(r *http.Request) bool {
	sess, _ := r.Context().Value(ctxSession).(*store.Session)
	if sess == nil || sess.ID == uuid.Nil {
		return false
	}
	return globalStepUp.fresh(requestSessionToken(r))
}

func writeStepUpRequired(w http.ResponseWriter) {
	writeJSON(w, http.StatusForbidden, map[string]string{
		"error": "recent authentication required",
		"code":  "step_up_required",
	})
}

// requireStepUp gates a sensitive handler on recent strong auth. The
// dashboard detects code=step_up_required, prompts for password/TOTP via
// POST /auth/step-up, and retries the original request once.
func requireStepUp(w http.ResponseWriter, r *http.Request) bool {
	if !requireSessionAuth(w, r) {
		return false
	}
	if !strongAuthFresh(r) {
		writeStepUpRequired(w)
		return false
	}
	return true
}

// requireStepUpForSession gates secret-export/reveal handlers: a browser
// session must have fresh strong auth, so a hijacked cookie alone cannot
// exfiltrate plaintext secrets or a sealed bundle. API tokens pass: they
// are already ability-gated (read:sensitive/write/root) at the policy
// layer and cannot step up.
func requireStepUpForSession(w http.ResponseWriter, r *http.Request) bool {
	sess, _ := r.Context().Value(ctxSession).(*store.Session)
	if sess == nil || sess.ID == uuid.Nil {
		return true
	}
	if !strongAuthFresh(r) {
		writeStepUpRequired(w)
		return false
	}
	return true
}

// requireStepUpMiddleware is the route-level form for handlers outside
// the auth files (API-token minting, passkey register/delete, instance
// settings mutations). Wire it in api.go after requireSession.
func (a *API) requireStepUpMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requireStepUp(w, r) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handleStepUp re-authenticates the current session with password or a
// TOTP code, refreshing the step-up window. Throttled like a login.
// OAuth-only accounts with neither password nor TOTP cannot step up this
// way; signing in again (fresh session) is their path, and the response
// code says so explicitly instead of a generic failure.
func (a *API) handleStepUp(w http.ResponseWriter, r *http.Request) {
	if !requireSessionAuth(w, r) {
		return
	}
	user := currentUser(r)
	key := "step-up:" + user.ID.String()
	throttle := a.loginThrottle()
	if !throttle.allow(r.Context(), key) {
		writeError(w, http.StatusTooManyRequests, "too many attempts")
		return
	}
	var body struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	hash, hashErr := a.Store.GetUserPasswordHash(r.Context(), user.ID)
	secret, totpEnabled, _ := a.Store.GetUserTOTPSecret(r.Context(), user.ID)
	hasPassword := hashErr == nil && hash != ""
	hasTOTP := totpEnabled && secret != ""
	if !hasPassword && !hasTOTP {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "sign in again to confirm this action",
			"code":  "step_up_unavailable",
		})
		return
	}
	verified := false
	if body.Password != "" && hasPassword && crypto.VerifyPassword(hash, body.Password) {
		verified = true
	}
	if !verified && strings.TrimSpace(body.Code) != "" && hasTOTP &&
		totp.Validate(strings.TrimSpace(body.Code), secret) &&
		!a.totpCodeReplayed(r.Context(), user.ID, strings.TrimSpace(body.Code)) {
		verified = true
	}
	if !verified {
		throttle.fail(r.Context(), key)
		a.recordAuth(r, user, user.Email, "step_up_failed", "Step-up authentication failed", http.StatusUnauthorized)
		writeError(w, http.StatusUnauthorized, "invalid password or code")
		return
	}
	throttle.clear(r.Context(), key)
	markStrongAuth(requestSessionToken(r))
	a.recordAuth(r, user, user.Email, "step_up", "Step-up authentication", http.StatusOK)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "step_up_window_seconds": int(stepUpWindow.Seconds())})
}

// --- TOTP brute-force / replay guards (in-process) ---
//
// A 6-digit code with a ±1 period window has ~3 valid values per million,
// and the per-IP login throttle does not stop a distributed guess against
// one challenge, so failed attempts are also capped per challenge. A code
// that already completed a login is rejected if replayed inside its
// validity window. Both maps are small and self-expiring; a multi-replica
// deployment should move this state into the store.

const (
	maxChallengeFails = 5
	totpReplayWindow  = 2 * time.Minute
)

type totpGuard struct {
	mu       sync.Mutex
	fails    map[uuid.UUID]int
	usedCode map[string]time.Time
}

var globalTOTPGuard = &totpGuard{
	fails:    map[uuid.UUID]int{},
	usedCode: map[string]time.Time{},
}

// challengeFailed records a failed attempt and reports whether the
// challenge has exhausted its attempts and must be invalidated.
func (g *totpGuard) challengeFailed(id uuid.UUID) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.fails) > 10000 {
		g.fails = map[uuid.UUID]int{}
	}
	g.fails[id]++
	return g.fails[id] >= maxChallengeFails
}

func (g *totpGuard) challengeDone(id uuid.UUID) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.fails, id)
}

// codeReplayed reports whether this exact code already completed a login
// for the user inside the replay window, recording it if not.
func (g *totpGuard) codeReplayed(userID uuid.UUID, code string) bool {
	sum := sha256.Sum256([]byte(userID.String() + ":" + code))
	key := hex.EncodeToString(sum[:])
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, t := range g.usedCode {
		if now.Sub(t) > totpReplayWindow {
			delete(g.usedCode, k)
		}
	}
	if _, seen := g.usedCode[key]; seen {
		return true
	}
	g.usedCode[key] = now
	return false
}

// totpChallengeFailed records a failed 2FA attempt against the challenge
// and reports whether it must be burned. With the Postgres rate store the
// count is shared across replicas; otherwise the in-process guard is used.
func (a *API) totpChallengeFailed(ctx context.Context, id uuid.UUID) bool {
	throttle := a.loginThrottle()
	if throttle.db() {
		bucket := authBucketKey("totp-challenge:" + id.String())
		if err := throttle.dbRecord(ctx, bucket); err == nil {
			if n, err := throttle.dbCount(ctx, bucket, 5*time.Minute); err == nil {
				return n >= maxChallengeFails
			}
		}
	}
	return globalTOTPGuard.challengeFailed(id)
}

// totpCodeReplayed reports whether this code already completed an
// authentication for the user inside the replay window, recording it if
// not. Shared via Postgres when the rate store is configured.
func (a *API) totpCodeReplayed(ctx context.Context, userID uuid.UUID, code string) bool {
	throttle := a.loginThrottle()
	if throttle.db() {
		sum := sha256.Sum256([]byte(userID.String() + ":" + code))
		bucket := authBucketKey("totp-used:" + hex.EncodeToString(sum[:]))
		if n, err := throttle.dbCount(ctx, bucket, totpReplayWindow); err == nil {
			if n > 0 {
				return true
			}
			_ = throttle.dbRecord(ctx, bucket)
			return false
		}
	}
	return globalTOTPGuard.codeReplayed(userID, code)
}

// handleLogin2FA completes a password login that required a second factor.
func (a *API) handleLogin2FA(w http.ResponseWriter, r *http.Request) {
	ip := a.rateLimitIP(r)
	throttle := a.loginThrottle()
	if !throttle.allow(r.Context(), ip) {
		writeError(w, http.StatusTooManyRequests, "too many login attempts")
		return
	}
	var body struct {
		ChallengeID  string `json:"challenge_id"`
		Code         string `json:"code"`
		RecoveryCode string `json:"recovery_code"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	challengeID, err := uuid.Parse(strings.TrimSpace(body.ChallengeID))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid challenge_id")
		return
	}
	challenge, err := a.Store.GetAuthChallenge(r.Context(), challengeID)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid or expired challenge")
		return
	}
	if challenge.Kind != "totp" {
		writeError(w, http.StatusUnauthorized, "invalid or expired challenge")
		return
	}
	user, err := a.Store.GetUserByID(r.Context(), challenge.UserID)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid or expired challenge")
		return
	}

	acct := accountLimitKey(user.Email)
	if !throttle.allowLimit(r.Context(), acct, loginAccountMax) {
		writeError(w, http.StatusTooManyRequests, "too many login attempts")
		return
	}

	ok := false
	code := strings.TrimSpace(body.Code)
	recovery := strings.TrimSpace(body.RecoveryCode)
	if code != "" {
		secret, enabled, err := a.Store.GetUserTOTPSecret(r.Context(), user.ID)
		if err == nil && enabled && secret != "" && totp.Validate(code, secret) {
			// A code stays valid for up to ~90s; do not let an observed
			// code be replayed for a second login inside that window.
			ok = !a.totpCodeReplayed(r.Context(), user.ID, code)
		}
	} else if recovery != "" {
		consumed, err := a.Store.ConsumeRecoveryCode(r.Context(), user.ID, recovery)
		ok = err == nil && consumed
	}
	if !ok {
		throttle.fail(r.Context(), ip)
		throttle.fail(r.Context(), acct)
		if a.totpChallengeFailed(r.Context(), challengeID) {
			// Distributed guessing against one challenge: burn it after
			// a few failures instead of relying on per-IP throttling.
			_, _ = a.Store.ConsumeAuthChallenge(r.Context(), challengeID)
			globalTOTPGuard.challengeDone(challengeID)
		}
		a.recordAuth(r, user, user.Email, "login_failed", "Two-factor sign-in failed", http.StatusUnauthorized)
		writeError(w, http.StatusUnauthorized, "invalid code")
		return
	}
	// One-time use: consume the login challenge regardless of code vs
	// recovery code path. Fail closed if it was already consumed (a
	// concurrent request won the race): issuing a session anyway would
	// let one challenge mint two sessions with two valid codes.
	if _, err := a.Store.ConsumeAuthChallenge(r.Context(), challengeID); err != nil {
		if a.Logger != nil {
			a.Logger.Warn("consume auth challenge failed", "error", err.Error())
		}
		writeError(w, http.StatusUnauthorized, "invalid or expired challenge")
		return
	}
	globalTOTPGuard.challengeDone(challengeID)
	throttle.clear(r.Context(), acct)

	_, teams, err := a.issueSession(w, r, user)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	a.recordAuth(r, user, user.Email, "login", "Signed in with two-factor authentication", http.StatusOK)
	writeJSON(w, http.StatusOK, map[string]any{"user": user, "team": teams[0], "teams": teams})
}

// handleTOTPSetup generates (and stores, pending) a new TOTP secret for the current user.
func (a *API) handleTOTPSetup(w http.ResponseWriter, r *http.Request) {
	if !requireStepUp(w, r) {
		return
	}
	user := currentUser(r)
	if enabled, err := a.Store.UserHasTOTP(r.Context(), user.ID); err != nil {
		mapStoreErr(w, err)
		return
	} else if enabled {
		writeError(w, http.StatusConflict, "2fa already enabled; disable first")
		return
	}
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      "Dockfin",
		AccountName: user.Email,
	})
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.Store.SetUserTOTPSecret(r.Context(), user.ID, key.Secret()); err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"secret":      key.Secret(),
		"otpauth_url": key.URL(),
	})
}

// handleTOTPEnable verifies the setup code and turns on TOTP, returning one-time recovery codes.
func (a *API) handleTOTPEnable(w http.ResponseWriter, r *http.Request) {
	if !requireStepUp(w, r) {
		return
	}
	user := currentUser(r)
	// Code guessing against the pending secret is throttled like a login;
	// step-up alone does not bound attempts inside its window.
	enableKey := "totp-enable:" + user.ID.String()
	throttle := a.loginThrottle()
	if !throttle.allow(r.Context(), enableKey) {
		writeError(w, http.StatusTooManyRequests, "too many attempts")
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.Code) == "" {
		writeError(w, http.StatusBadRequest, "code required")
		return
	}
	secret, enabled, err := a.Store.GetUserTOTPSecret(r.Context(), user.ID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if enabled {
		// Re-enabling would silently rotate recovery codes.
		writeError(w, http.StatusConflict, "2fa already enabled; disable first")
		return
	}
	if secret == "" {
		writeError(w, http.StatusBadRequest, "run 2fa setup first")
		return
	}
	if !totp.Validate(strings.TrimSpace(body.Code), secret) {
		throttle.fail(r.Context(), enableKey)
		writeError(w, http.StatusUnauthorized, "invalid code")
		return
	}
	throttle.clear(r.Context(), enableKey)
	codes, err := generateRecoveryCodes(8)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.Store.EnableUserTOTP(r.Context(), user.ID, codes); err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "enabled", "recovery_codes": codes})
}

// handleTOTPDisable turns off TOTP after verifying the user's password or a valid TOTP code.
func (a *API) handleTOTPDisable(w http.ResponseWriter, r *http.Request) {
	if !requireSessionAuth(w, r) {
		return
	}
	user := currentUser(r)
	// Brute-forcing the 6-digit code (or the password) to strip 2FA off an
	// account must be throttled like a login.
	disableKey := "totp-disable:" + user.ID.String()
	throttle := a.loginThrottle()
	if !throttle.allow(r.Context(), disableKey) {
		writeError(w, http.StatusTooManyRequests, "too many attempts")
		return
	}
	var body struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	verified := false
	if body.Password != "" {
		hash, err := a.Store.GetUserPasswordHash(r.Context(), user.ID)
		if err == nil && hash != "" && crypto.VerifyPassword(hash, body.Password) {
			verified = true
		}
	}
	if !verified && strings.TrimSpace(body.Code) != "" {
		secret, enabled, err := a.Store.GetUserTOTPSecret(r.Context(), user.ID)
		if err == nil && enabled && secret != "" && totp.Validate(strings.TrimSpace(body.Code), secret) {
			verified = true
		}
	}
	if !verified {
		throttle.fail(r.Context(), disableKey)
		writeError(w, http.StatusUnauthorized, "password or code required")
		return
	}
	throttle.clear(r.Context(), disableKey)
	markStrongAuth(requestSessionToken(r))
	if err := a.Store.DisableUserTOTP(r.Context(), user.ID); err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "disabled"})
}

// handleTOTPStatus reports whether the current user has TOTP enabled.
func (a *API) handleTOTPStatus(w http.ResponseWriter, r *http.Request) {
	enabled, err := a.Store.UserHasTOTP(r.Context(), currentUser(r).ID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": enabled})
}

func generateRecoveryCodes(n int) ([]string, error) {
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		t, err := crypto.RandomToken(10) // 80-bit recovery codes (was 40-bit)
		if err != nil {
			return nil, err
		}
		out = append(out, strings.ToUpper(strings.TrimRight(t, "=")))
	}
	return out, nil
}

// handleForgotPassword always returns a generic 200 to avoid leaking account existence.
func (a *API) handleForgotPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email string `json:"email"`
	}
	_ = decodeJSON(r, &body)
	defer writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})

	email := strings.TrimSpace(body.Email)
	if email == "" {
		return
	}
	// Cap reset requests per IP and per address (still answering the same
	// generic 200) so this cannot bomb an inbox or spam the audit log
	// from rotating IPs. The route middleware only limits per IP.
	ipKey := "forgot-ip:" + a.rateLimitIP(r)
	emailKey := "forgot-email:" + strings.ToLower(email)
	throttle := a.forgotThrottle()
	if !throttle.allow(r.Context(), ipKey) || !throttle.allow(r.Context(), emailKey) {
		return
	}
	throttle.fail(r.Context(), ipKey)
	throttle.fail(r.Context(), emailKey)
	user, _, err := a.Store.GetUserByEmail(r.Context(), email)
	if err != nil {
		a.recordAuth(r, nil, email, "password_reset_requested", "Password reset requested", http.StatusOK)
		return
	}
	a.recordAuth(r, user, user.Email, "password_reset_requested", "Password reset requested", http.StatusOK)
	inst, err := a.Store.GetInstanceSettings(r.Context())
	if err != nil || (!inst.SMTPEnabled && !inst.ResendEnabled) {
		return
	}
	if inst.SMTPFromAddress == "" {
		return
	}
	base := strings.TrimRight(strings.TrimSpace(inst.PublicURL), "/")
	if base == "" && a.Cfg != nil {
		base = strings.TrimRight(strings.TrimSpace(a.Cfg.PublicURL), "/")
	}
	if base == "" {
		// No usable link target: do not mint a reset token nobody receives.
		return
	}
	token, err := crypto.RandomToken(32)
	if err != nil {
		return
	}
	if err := a.Store.CreatePasswordResetToken(r.Context(), user.Email, token, time.Hour); err != nil {
		if a.Logger != nil {
			a.Logger.Warn("create password reset token failed", "error", err.Error())
		}
		return
	}
	link := base + "/reset-password?token=" + token
	msg := mailer.Message{
		FromName: inst.SMTPFromName,
		From:     inst.SMTPFromAddress,
		To:       []string{user.Email},
		Subject:  "Reset your Dockfin password",
		Body:     fmt.Sprintf("Click the link below to reset your Dockfin password:\n\n%s\n\nThis link expires in 1 hour. If you did not request this, you can ignore this email.", link),
	}
	smtpUser, smtpPass, resendKey, err := a.Store.SMTPMaterial(r.Context())
	if err != nil {
		return
	}
	// Send off the request path: a synchronous SMTP round-trip only for
	// existing accounts would leak account existence through timing, and
	// a slow mail server would stall the (generic) response.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		var sendErr error
		if inst.ResendEnabled {
			if resendKey == "" {
				return
			}
			sendErr = mailer.SendResend(ctx, resendKey, msg)
		} else {
			if inst.SMTPHost == "" {
				return
			}
			timeout := 30
			if inst.SMTPTimeout != nil {
				timeout = *inst.SMTPTimeout
			}
			sendErr = mailer.SendSMTP(ctx, mailer.SMTPConfig{
				Host:       inst.SMTPHost,
				Port:       inst.SMTPPort,
				Encryption: inst.SMTPEncryption,
				Username:   smtpUser,
				Password:   smtpPass,
				TimeoutSec: timeout,
			}, msg)
		}
		if sendErr != nil && a.Logger != nil {
			a.Logger.Warn("send password reset email failed", "error", sendErr.Error())
		}
	}()
}

// handleResetPassword completes a password reset given a valid token.
func (a *API) handleResetPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Token == "" || len(body.Password) < 8 || len(body.Password) > maxPasswordBytes {
		writeError(w, http.StatusBadRequest, "token and password (min 8) required")
		return
	}
	email, err := a.Store.ConsumePasswordResetToken(r.Context(), body.Token)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid or expired token")
		return
	}
	user, _, err := a.Store.GetUserByEmail(r.Context(), email)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	hash, err := crypto.HashPassword(body.Password)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.Store.UpdatePassword(r.Context(), user.ID, hash); err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.Store.DeleteSessionsForUser(r.Context(), user.ID); err != nil && a.Logger != nil {
		// Old sessions surviving a password reset is a security issue;
		// at minimum make it visible in the server log.
		a.Logger.Warn("delete sessions after password reset failed", "error", err.Error())
	}
	// API tokens are bearer credentials minted under the old password's
	// authority; a reset (often after compromise) must revoke them too.
	// Passkeys are kept: they are a separate possession factor, and
	// deleting them on an email-only reset would lock out legitimate
	// owners without removing an attacker's already-known password.
	if a.Store != nil && a.Store.Pool != nil {
		if _, err := a.Store.Pool.Exec(r.Context(),
			`DELETE FROM api_tokens WHERE user_id = $1`, user.ID); err != nil && a.Logger != nil {
			a.Logger.Warn("revoke api tokens after password reset failed", "error", err.Error())
		}
		// MCP tokens (2.6.1) are the same class of bearer credential and
		// can carry destructive/admin scopes; a reset must revoke them too.
		if _, err := a.Store.Pool.Exec(r.Context(),
			`DELETE FROM mcp_tokens WHERE user_id = $1`, user.ID); err != nil && a.Logger != nil {
			a.Logger.Warn("revoke mcp tokens after password reset failed", "error", err.Error())
		}
		// Pending 2FA challenges were minted under the old password.
		if _, err := a.Store.Pool.Exec(r.Context(),
			`DELETE FROM auth_challenges WHERE user_id = $1`, user.ID); err != nil && a.Logger != nil {
			a.Logger.Warn("delete auth challenges after password reset failed", "error", err.Error())
		}
	}
	a.recordAuth(r, user, user.Email, "password_reset", "Password reset", http.StatusOK)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
