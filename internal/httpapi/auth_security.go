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

// handleLogin2FA completes a password login that required a second factor.
func (a *API) handleLogin2FA(w http.ResponseWriter, r *http.Request) {
	ip := a.rateLimitIP(r)
	if !globalLoginLimiter.allow(ip) {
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
	if !globalLoginLimiter.allowLimit(acct, loginAccountMax) {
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
			ok = !globalTOTPGuard.codeReplayed(user.ID, code)
		}
	} else if recovery != "" {
		consumed, err := a.Store.ConsumeRecoveryCode(r.Context(), user.ID, recovery)
		ok = err == nil && consumed
	}
	if !ok {
		globalLoginLimiter.fail(ip)
		globalLoginLimiter.fail(acct)
		if globalTOTPGuard.challengeFailed(challengeID) {
			// Distributed guessing against one challenge: burn it after
			// a few failures instead of relying on per-IP throttling.
			_, _ = a.Store.ConsumeAuthChallenge(r.Context(), challengeID)
			globalTOTPGuard.challengeDone(challengeID)
		}
		a.recordAuth(r, user, user.Email, "login_failed", "Two-factor sign-in failed", http.StatusUnauthorized)
		writeError(w, http.StatusUnauthorized, "invalid code")
		return
	}
	// One-time use: consume the login challenge regardless of code vs recovery code path.
	if _, err := a.Store.ConsumeAuthChallenge(r.Context(), challengeID); err != nil && a.Logger != nil {
		a.Logger.Warn("consume auth challenge failed", "error", err.Error())
	}
	globalTOTPGuard.challengeDone(challengeID)
	globalLoginLimiter.clear(acct)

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
	if !requireSessionAuth(w, r) {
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
	if !requireSessionAuth(w, r) {
		return
	}
	user := currentUser(r)
	var body struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.Code) == "" {
		writeError(w, http.StatusBadRequest, "code required")
		return
	}
	secret, _, err := a.Store.GetUserTOTPSecret(r.Context(), user.ID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if secret == "" {
		writeError(w, http.StatusBadRequest, "run 2fa setup first")
		return
	}
	if !totp.Validate(strings.TrimSpace(body.Code), secret) {
		writeError(w, http.StatusUnauthorized, "invalid code")
		return
	}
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
	if !globalLoginLimiter.allow(disableKey) {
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
		globalLoginLimiter.fail(disableKey)
		writeError(w, http.StatusUnauthorized, "password or code required")
		return
	}
	globalLoginLimiter.clear(disableKey)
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
	if !forgotPasswordLimiter.allow(ipKey) || !forgotPasswordLimiter.allow(emailKey) {
		return
	}
	forgotPasswordLimiter.fail(ipKey)
	forgotPasswordLimiter.fail(emailKey)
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
	a.recordAuth(r, user, user.Email, "password_reset", "Password reset", http.StatusOK)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
