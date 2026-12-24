package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"

	"github.com/dockfin/dockfin/internal/crypto"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

// registerMu serializes account creation so the first-account bootstrap and
// the "lock registration after the first user" rule cannot be raced by two
// concurrent registrations that both observe an empty instance. It is a
// process lock: a multi-replica deployment still needs the store-level
// guarantee, but the shipped control plane is a single process.
var registerMu sync.Mutex

// acquireRegisterLock takes registerMu plus, when a database is
// available, a Postgres session advisory lock on a dedicated connection
// so the first-account bootstrap / registration-lock rule also holds
// across replicas. The returned release func must be called exactly
// once. If the advisory lock cannot be taken, the process lock alone is
// used (single-replica behavior, logged).
func (a *API) acquireRegisterLock(r *http.Request) func() {
	registerMu.Lock()
	release := func() { registerMu.Unlock() }
	if a == nil || a.Store == nil || a.Store.Pool == nil {
		return release
	}
	conn, err := a.Store.Pool.Acquire(r.Context())
	if err != nil {
		if a.Logger != nil {
			a.Logger.Warn("register advisory lock acquire failed", "error", err.Error())
		}
		return release
	}
	if _, err := conn.Exec(r.Context(),
		`SELECT pg_advisory_lock(hashtextextended('dockfin:register', 0))`); err != nil {
		conn.Release()
		if a.Logger != nil {
			a.Logger.Warn("register advisory lock failed", "error", err.Error())
		}
		return release
	}
	return func() {
		_, _ = conn.Exec(r.Context(),
			`SELECT pg_advisory_unlock(hashtextextended('dockfin:register', 0))`)
		conn.Release()
		registerMu.Unlock()
	}
}

const maxPasswordBytes = 1024

// setupTokenRequired reports whether creating the first account must
// present DOCKFIN_SETUP_TOKEN. Once any user exists the token is
// irrelevant (registration is locked, and an admin re-enabling it must
// not resurrect the setup gate).
// lockRegistrationAfterFirstUser closes open registration once the
// instance has its first account, matching password first-register.
func (a *API) lockRegistrationAfterFirstUser(ctx context.Context, usersBefore int) bool {
	if usersBefore != 0 || a == nil || a.Store == nil {
		return false
	}
	if err := a.Store.SetRegistrationEnabled(ctx, false); err != nil {
		if a.Logger != nil {
			a.Logger.Warn("failed to disable registration after first user", "error", err.Error())
		}
		return false
	}
	return true
}

func (a *API) setupTokenRequired(usersBefore int) bool {
	return a.Cfg != nil && a.Cfg.SetupToken != "" && usersBefore == 0
}

// writeSetupTokenRequired is the machine-readable 403 the register UI
// detects to reveal the setup-token field. Other errors keep the plain
// {"error": msg} shape from writeError.
func writeSetupTokenRequired(w http.ResponseWriter) {
	writeJSON(w, http.StatusForbidden, map[string]string{
		"error": "setup token required",
		"code":  "setup_token_required",
	})
}

// validEmailAddress reports whether s is a single bare email address
// (no display name, no whitespace, exactly one @ with non-empty sides).
func validEmailAddress(s string) bool {
	if s == "" || len(s) > 254 || strings.ContainsAny(s, " \t\r\n") {
		return false
	}
	addr, err := mail.ParseAddress(s)
	if err != nil || addr.Address != s {
		return false
	}
	at := strings.LastIndex(s, "@")
	return at > 0 && at < len(s)-1
}

// issueSession creates a new session for user, sets the session cookie, and
// returns the session token plus the user's teams (first entry is the active team).
// Shared by password login, 2FA login, and OAuth login.
func (a *API) issueSession(w http.ResponseWriter, r *http.Request, user *store.User) (string, []store.Team, error) {
	teams, err := a.Store.ListTeamsForUser(r.Context(), user.ID)
	if err != nil {
		return "", nil, err
	}
	if len(teams) == 0 {
		return "", nil, fmt.Errorf("no team")
	}
	token, err := crypto.RandomToken(32)
	if err != nil {
		return "", nil, err
	}
	expires := time.Now().Add(a.Cfg.SessionTTL)
	if err := a.Store.CreateSession(r.Context(), user.ID, teams[0].ID, token, expires); err != nil {
		return "", nil, err
	}
	setSessionCookie(w, r, a.Cfg, token, expires)
	// Session issuance follows a strong authentication (password, TOTP,
	// passkey, or OAuth), so the step-up window starts now.
	markStrongAuth(token)
	return token, teams, nil
}

func (a *API) handleRegister(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email      string `json:"email"`
		Name       string `json:"name"`
		Password   string `json:"password"`
		SetupToken string `json:"setup_token"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	body.Email = strings.ToLower(strings.TrimSpace(body.Email))
	body.Name = strings.TrimSpace(body.Name)
	if !validEmailAddress(body.Email) || body.Name == "" || len(body.Name) > 200 ||
		len(body.Password) < 8 || len(body.Password) > maxPasswordBytes {
		writeError(w, http.StatusBadRequest, "valid email, name, and password (min 8) required")
		return
	}
	// Cheap pre-check so a closed instance does not burn argon2 work on
	// unauthenticated requests; the authoritative check repeats in the lock.
	if enabled, err := a.Store.RegistrationEnabled(r.Context()); err == nil && !enabled {
		writeError(w, http.StatusForbidden, "registration disabled")
		return
	}
	// Hash before taking the lock: argon2 is deliberately slow and must not
	// serialize (or stall) concurrent registrations behind it.
	hash, err := crypto.HashPassword(body.Password)
	if err != nil {
		mapStoreErr(w, err)
		return
	}

	// The enabled check, the user count, creation, and locking registration
	// after the first account must be atomic with respect to other
	// registrations. Without this, two concurrent first registrations both
	// see an empty instance and both get accounts (and the install-server
	// bootstrap) before registration is locked.
	releaseRegister := a.acquireRegisterLock(r)
	enabled, err := a.Store.RegistrationEnabled(r.Context())
	if err != nil {
		releaseRegister()
		mapStoreErr(w, err)
		return
	}
	if !enabled {
		releaseRegister()
		writeError(w, http.StatusForbidden, "registration disabled")
		return
	}
	// First account on this instance gets the install VPS auto-registered
	// and open registration is locked until an admin re-enables it.
	usersBefore, countErr := a.Store.CountUsers(r.Context())
	if countErr != nil {
		releaseRegister()
		mapStoreErr(w, countErr)
		return
	}
	// First-account gate, checked inside registerMu so a concurrent
	// registration cannot slip between the count and creation. The
	// first account becomes instance admin with host-root reach, so a
	// scanner beating the owner to a fresh panel must not claim it.
	if a.setupTokenRequired(usersBefore) &&
		!secureTokenEqual(a.Cfg.SetupToken, strings.TrimSpace(body.SetupToken)) {
		releaseRegister()
		writeSetupTokenRequired(w)
		return
	}
	user, team, err := a.Store.CreateUserWithPersonalTeam(r.Context(), body.Email, body.Name, hash)
	if err != nil {
		releaseRegister()
		mapStoreErr(w, err)
		return
	}
	registrationLocked := a.lockRegistrationAfterFirstUser(r.Context(), usersBefore)
	releaseRegister()
	a.recordAuth(r, user, user.Email, "register", "Registered an account", http.StatusCreated)
	token, err := crypto.RandomToken(32)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	expires := time.Now().Add(a.Cfg.SessionTTL)
	if err := a.Store.CreateSession(r.Context(), user.ID, team.ID, token, expires); err != nil {
		mapStoreErr(w, err)
		return
	}
	setSessionCookie(w, r, a.Cfg, token, expires)
	markStrongAuth(token)

	// Session token travels only in the HttpOnly cookie, never JSON.
	resp := map[string]any{"user": user, "team": team}
	if registrationLocked {
		resp["registration_disabled"] = true
	}
	if usersBefore == 0 {
		if a.Cfg.BootstrapSelf {
			if boot, err := a.bootstrapSelfServer(r.Context(), team.ID, true); err == nil {
				resp["server"] = boot.Server
				resp["bootstrap"] = boot
			} else {
				// Bootstrap errors can carry SSH/host internals; keep the
				// detail in the server log, not the API response.
				if a.Logger != nil {
					a.Logger.Warn("auto-bootstrap self server failed", "error", err.Error())
				}
				resp["bootstrap_error"] = "auto-bootstrap failed; see server logs"
			}
		}
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (a *API) handleRegistrationStatus(w http.ResponseWriter, r *http.Request) {
	enabled, err := a.Store.RegistrationEnabled(r.Context())
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	setupRequired := false
	if a.Cfg != nil && a.Cfg.SetupToken != "" {
		users, err := a.Store.CountUsers(r.Context())
		if err != nil {
			mapStoreErr(w, err)
			return
		}
		setupRequired = a.setupTokenRequired(users)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"registration_enabled": enabled,
		"setup_token_required": setupRequired,
	})
}

func (a *API) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := a.rateLimitIP(r)
	throttle := a.loginThrottle()
	if !throttle.allow(r.Context(), ip) {
		writeError(w, http.StatusTooManyRequests, "too many login attempts")
		return
	}
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	body.Email = strings.TrimSpace(body.Email)
	// Per-account bucket in addition to per-IP: rotating source IPs must
	// not give unlimited guesses against one account.
	acct := accountLimitKey(body.Email)
	if !throttle.allowLimit(r.Context(), acct, loginAccountMax) {
		writeError(w, http.StatusTooManyRequests, "too many login attempts")
		return
	}
	user, hash, err := a.Store.GetUserByEmail(r.Context(), body.Email)
	if err != nil || hash == "" {
		// Burn similar CPU as a real verify to reduce user-enumeration timing signal.
		// An empty hash means an OAuth-only account — password login must be rejected.
		_, _ = crypto.HashPassword("dockfin-login-timing-pad")
		throttle.fail(r.Context(), ip)
		throttle.fail(r.Context(), acct)
		if user != nil && hash == "" {
			a.recordAuth(r, user, user.Email, "login_failed", "Password login rejected", http.StatusUnauthorized)
		} else {
			a.recordAuth(r, nil, body.Email, "login_failed", "Sign-in failed", http.StatusUnauthorized)
		}
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	if !crypto.VerifyPassword(hash, body.Password) {
		throttle.fail(r.Context(), ip)
		throttle.fail(r.Context(), acct)
		a.recordAuth(r, user, user.Email, "login_failed", "Sign-in failed", http.StatusUnauthorized)
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	// Clear only this account's bucket; the shared IP bucket must survive
	// a success or it could be reset at will (see loginLimiter.clear).
	throttle.clear(r.Context(), acct)

	hasTOTP, err := a.Store.UserHasTOTP(r.Context(), user.ID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if hasTOTP {
		challenge, err := a.Store.CreateAuthChallenge(r.Context(), user.ID, "totp", 5*time.Minute)
		if err != nil {
			mapStoreErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "2fa_required", "challenge_id": challenge.ID})
		return
	}

	_, teams, err := a.issueSession(w, r, user)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	a.recordAuth(r, user, user.Email, "login", "Signed in", http.StatusOK)
	writeJSON(w, http.StatusOK, map[string]any{"user": user, "team": teams[0], "teams": teams})
}

func (a *API) handleLogout(w http.ResponseWriter, r *http.Request) {
	// sessionToken prefers the Bearer token, so deleting only that would
	// leave the cookie session alive server-side when both are present
	// (e.g. an API client sharing a browser profile). Delete both.
	seen := map[string]bool{}
	for _, tok := range []string{bearerAuthToken(r), cookieSessionToken(r)} {
		if tok == "" || seen[tok] {
			continue
		}
		seen[tok] = true
		globalStepUp.forget(tok)
		if err := a.Store.DeleteSession(r.Context(), tok); err != nil && a.Logger != nil {
			a.Logger.Warn("logout session delete failed", "error", err.Error())
		}
	}
	clearSessionCookie(w, r, a.Cfg)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// cookieSessionToken returns the dockfin_session cookie value, if any.
func cookieSessionToken(r *http.Request) string {
	if c, err := r.Cookie("dockfin_session"); err == nil {
		return c.Value
	}
	return ""
}

func (a *API) handleMe(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	sess := currentSession(r)
	teams, err := a.Store.ListTeamsForUser(r.Context(), user.ID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	var current *store.Team
	for i := range teams {
		if sess.CurrentTeamID != nil && teams[i].ID == *sess.CurrentTeamID {
			current = &teams[i]
			break
		}
	}
	if current == nil && len(teams) > 0 {
		current = &teams[0]
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": user, "team": current, "teams": teams, "is_instance_admin": a.isInstanceAdmin(r), "strong_auth_fresh": strongAuthFresh(r)})
}

func (a *API) handleSwitchTeam(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TeamID string `json:"team_id"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	teamID, err := uuid.Parse(body.TeamID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid team_id")
		return
	}
	user := currentUser(r)
	if _, err := a.Store.UserRoleOnTeam(r.Context(), user.ID, teamID); err != nil {
		writeError(w, http.StatusForbidden, "not a team member")
		return
	}
	sess := currentSession(r)
	if sess.ID == uuid.Nil {
		writeError(w, http.StatusBadRequest, "cannot switch team with API token auth")
		return
	}
	if err := a.Store.SetCurrentTeam(r.Context(), sess.ID, teamID); err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *API) handleListTeams(w http.ResponseWriter, r *http.Request) {
	teams, err := a.Store.ListTeamsForUser(r.Context(), currentUser(r).ID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"teams": teams})
}
