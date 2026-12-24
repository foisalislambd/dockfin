package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/config"
	"github.com/dockfin/dockfin/internal/crypto"
	"github.com/dockfin/dockfin/internal/git"
	"github.com/dockfin/dockfin/internal/oidc"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2"
)

const oauthStateCookie = "dockfin_oauth_state"
const oauthPKCECookie = "dockfin_oauth_pkce"

func (a *API) handleCreateTeam(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.Name) == "" || len(strings.TrimSpace(body.Name)) > 200 {
		writeError(w, http.StatusBadRequest, "name required")
		return
	}
	team, err := a.Store.CreateTeam(r.Context(), currentUser(r).ID, strings.TrimSpace(body.Name), body.Description)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"team": team})
}

func (a *API) handleOauthProviders(w http.ResponseWriter, r *http.Request) {
	list, err := a.Store.ListEnabledOauthProviders(r.Context())
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": list})
}

func (a *API) handleOauthStart(w http.ResponseWriter, r *http.Request) {
	provider := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "provider")))
	m, err := a.Store.GetOauthSettingMaterial(r.Context(), provider)
	if err != nil {
		if err == store.ErrNotFound {
			writeError(w, http.StatusNotFound, "unknown provider")
			return
		}
		mapStoreErr(w, err)
		return
	}
	if !m.Enabled {
		writeError(w, http.StatusNotFound, "provider not enabled")
		return
	}
	spec, err := buildOauthProviderSpec(r.Context(), provider, m)
	if err != nil {
		// Spec errors can embed the configured issuer/base URL and the
		// discovery response; keep detail in the log only. This endpoint
		// is unauthenticated.
		if a.Logger != nil {
			a.Logger.Warn("oauth provider spec failed", "provider", provider, "error", err.Error())
		}
		writeError(w, http.StatusBadGateway, "oauth provider is not available")
		return
	}
	conf := &oauth2.Config{
		ClientID:     m.ClientID,
		ClientSecret: m.ClientSecret,
		Endpoint:     oauth2.Endpoint{AuthURL: spec.AuthURL, TokenURL: spec.TokenURL},
		RedirectURL:  oauthRedirectURI(a.Cfg, m, provider),
		Scopes:       spec.Scopes,
	}
	state, err := crypto.RandomToken(24)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	secure := cookieSecureForRequest(r, a.Cfg)
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookie,
		Value:    oauthStateCookieValue(provider, state),
		Path:     "/",
		MaxAge:   600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
	var authOpts []oauth2.AuthCodeOption
	if provider == "oidc" {
		verifier := oauth2.GenerateVerifier()
		http.SetCookie(w, &http.Cookie{
			Name:     oauthPKCECookie,
			Value:    verifier,
			Path:     "/",
			MaxAge:   600,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   secure,
		})
		authOpts = append(authOpts, oauth2.S256ChallengeOption(verifier))
	} else {
		// Never send a leftover OIDC verifier to GitHub/GitLab/etc. token endpoints.
		http.SetCookie(w, &http.Cookie{
			Name:     oauthPKCECookie,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   secure,
		})
	}
	http.Redirect(w, r, conf.AuthCodeURL(state, authOpts...), http.StatusFound)
}

func (a *API) handleOauthCallback(w http.ResponseWriter, r *http.Request) {
	provider := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "provider")))
	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
	if code == "" || state == "" {
		writeError(w, http.StatusBadRequest, "code and state required")
		return
	}
	cookie, err := r.Cookie(oauthStateCookie)
	if err != nil || cookie.Value == "" || !secureTokenEqual(cookie.Value, oauthStateCookieValue(provider, state)) {
		writeError(w, http.StatusBadRequest, "invalid or expired state")
		return
	}
	secure := cookieSecureForRequest(r, a.Cfg)
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
	var pkce string
	if c, err := r.Cookie(oauthPKCECookie); err == nil {
		pkce = c.Value
	}
	http.SetCookie(w, &http.Cookie{
		Name:     oauthPKCECookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})

	m, err := a.Store.GetOauthSettingMaterial(r.Context(), provider)
	if err != nil || !m.Enabled {
		writeError(w, http.StatusNotFound, "provider not enabled")
		return
	}
	spec, err := buildOauthProviderSpec(r.Context(), provider, m)
	if err != nil {
		if a.Logger != nil {
			a.Logger.Warn("oauth provider spec failed", "provider", provider, "error", err.Error())
		}
		writeError(w, http.StatusBadGateway, "oauth provider is not available")
		return
	}
	conf := &oauth2.Config{
		ClientID:     m.ClientID,
		ClientSecret: m.ClientSecret,
		Endpoint:     oauth2.Endpoint{AuthURL: spec.AuthURL, TokenURL: spec.TokenURL},
		RedirectURL:  oauthRedirectURI(a.Cfg, m, provider),
		Scopes:       spec.Scopes,
	}
	exchOpts, exchErr := oauthPKCEExchangeOptions(provider, pkce)
	if exchErr != nil {
		writeError(w, http.StatusBadRequest, exchErr.Error())
		return
	}
	// Bound the provider round-trips: this route has no request timeout,
	// so a hanging IdP would otherwise pin the goroutine indefinitely.
	// Provider error bodies are logged, never returned: they can contain
	// internal endpoints or echo credential material.
	exchCtx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	tok, err := conf.Exchange(exchCtx, code, exchOpts...)
	if err != nil {
		if a.Logger != nil {
			a.Logger.Warn("oauth exchange failed", "provider", provider, "error", err.Error())
		}
		writeError(w, http.StatusBadGateway, "oauth exchange failed")
		return
	}
	profile, err := fetchOauthProfile(exchCtx, conf, tok, spec.UserInfoURL, provider, spec.TrustEmail)
	if err != nil {
		if a.Logger != nil {
			a.Logger.Warn("oauth profile fetch failed", "provider", provider, "error", err.Error())
		}
		writeError(w, http.StatusBadGateway, "failed to fetch profile")
		return
	}
	profile.Email = strings.ToLower(strings.TrimSpace(profile.Email))
	if profile.ID == "" {
		writeError(w, http.StatusBadGateway, "provider did not return a user id")
		return
	}
	if profile.Email == "" {
		writeError(w, http.StatusBadGateway, "provider did not return an email address")
		return
	}
	// Provider-controlled strings land in users/audit rows; bound them.
	if len(profile.Email) > 254 || !strings.Contains(profile.Email, "@") ||
		strings.ContainsAny(profile.Email, " \t\r\n") {
		writeError(w, http.StatusBadGateway, "provider returned an invalid email address")
		return
	}
	if len(profile.Name) > 200 {
		profile.Name = profile.Name[:200]
	}

	user, err := a.Store.FindOauthAccountUser(r.Context(), provider, profile.ID)
	if err != nil && err != store.ErrNotFound {
		mapStoreErr(w, err)
		return
	}
	if user == nil {
		existing, _, existErr := a.Store.GetUserByEmail(r.Context(), profile.Email)
		autoJoinRoot := false
		switch {
		case existErr == nil:
			if !profile.EmailVerified {
				writeError(w, http.StatusForbidden, "provider email is not verified; cannot link to an existing account")
				return
			}
			user = existing
		case existErr == store.ErrNotFound:
			if !profile.EmailVerified && !profile.RegisterUnverified {
				writeError(w, http.StatusForbidden, "provider email is not verified")
				return
			}
			enabled, regErr := a.Store.RegistrationEnabled(r.Context())
			if regErr != nil {
				mapStoreErr(w, regErr)
				return
			}
			st, stErr := a.Store.GetInstanceSettings(r.Context())
			if stErr != nil {
				mapStoreErr(w, stErr)
				return
			}
			if !enabled {
				if provider != "oidc" || !st.OIDCAllowRegister {
					writeError(w, http.StatusForbidden, "registration disabled")
					return
				}
			}
			name := profile.Name
			if name == "" {
				name = profile.Email
			}
			// OAuth must not bypass the first-account setup token.
			// Providers are normally configured by an existing admin, but
			// a restored/pre-seeded database could have one enabled on an
			// instance with no users yet. Hold registerMu across the
			// count + create so this cannot race password registration.
			releaseRegister := a.acquireRegisterLock(r)
			// Recheck inside the lock: registration may have been disabled
			// (or locked by the first password registration) between the
			// check above and acquiring it.
			if enabledNow, regErr := a.Store.RegistrationEnabled(r.Context()); regErr != nil {
				releaseRegister()
				mapStoreErr(w, regErr)
				return
			} else if !enabledNow && (provider != "oidc" || !st.OIDCAllowRegister) {
				releaseRegister()
				writeError(w, http.StatusForbidden, "registration disabled")
				return
			}
			usersBefore, countErr := a.Store.CountUsers(r.Context())
			if countErr != nil {
				releaseRegister()
				mapStoreErr(w, countErr)
				return
			}
			if a.setupTokenRequired(usersBefore) {
				releaseRegister()
				writeSetupTokenRequired(w)
				return
			}
			newUser, _, createErr := a.Store.CreateUserOAuth(r.Context(), profile.Email, name)
			if createErr != nil {
				releaseRegister()
				mapStoreErr(w, createErr)
				return
			}
			if usersBefore == 0 {
				_ = a.lockRegistrationAfterFirstUser(r.Context(), usersBefore)
			}
			releaseRegister()
			user = newUser
			if !profile.EmailVerified {
				// Fresh account from an unverified provider email: allowed
				// (never linked to an existing account), but audit-marked.
				a.recordAuth(r, user, user.Email, "oauth_register_unverified",
					"Account created via "+provider+" with unverified email", http.StatusCreated)
			}
			autoJoinRoot = provider == "oidc" && st.OIDCAutoJoinRoot
		default:
			mapStoreErr(w, existErr)
			return
		}
		if linkErr := a.Store.LinkOauthAccount(r.Context(), user.ID, provider, profile.ID, profile.Email); linkErr != nil {
			mapStoreErr(w, linkErr)
			return
		}
		if autoJoinRoot {
			_ = a.Store.AddUserToOldestNonPersonalTeam(r.Context(), user.ID)
		}
	}

	hasTOTP, err := a.Store.UserHasTOTP(r.Context(), user.ID)
	if err != nil {
		// Fail closed: a store error must never skip the second factor.
		mapStoreErr(w, err)
		return
	}
	if hasTOTP {
		challenge, err := a.Store.CreateAuthChallenge(r.Context(), user.ID, "totp", 5*time.Minute)
		if err != nil {
			mapStoreErr(w, err)
			return
		}
		http.Redirect(w, r, "/login?challenge_id="+challenge.ID.String(), http.StatusFound)
		return
	}

	if _, _, err := a.issueSession(w, r, user); err != nil {
		mapStoreErr(w, err)
		return
	}
	a.recordAuth(r, user, user.Email, "login", "Signed in via "+provider, http.StatusOK)
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}

// --- provider configuration ---

type oauthProviderSpec struct {
	AuthURL     string
	TokenURL    string
	UserInfoURL string
	Scopes      []string
	// TrustEmail marks providers whose email claim may be treated as
	// verified for account linking even without an explicit verified
	// flag (a single-tenant Azure app: the tenant admin controls mail).
	TrustEmail bool
}

// validateOauthBaseURL checks an operator-configured provider base URL
// before the client secret / access token are sent to it. Metadata and
// link-local hosts are refused, as are embedded credentials, queries, and
// fragments that would silently change the endpoint being called.
func validateOauthBaseURL(base string) error {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("oauth base url is not allowed")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("oauth base url is not allowed")
	}
	if git.BlockedFetchHost(u.Hostname()) {
		return fmt.Errorf("oauth base url is not allowed")
	}
	return nil
}

func buildOauthProviderSpec(ctx context.Context, provider string, m *store.OauthMaterial) (*oauthProviderSpec, error) {
	switch provider {
	case "github":
		return &oauthProviderSpec{
			AuthURL:     "https://github.com/login/oauth/authorize",
			TokenURL:    "https://github.com/login/oauth/access_token",
			UserInfoURL: "https://api.github.com/user",
			Scopes:      []string{"read:user", "user:email"},
		}, nil
	case "gitlab":
		base := strings.TrimRight(strings.TrimSpace(m.BaseURL), "/")
		if base == "" {
			base = "https://gitlab.com"
		}
		if err := validateOauthBaseURL(base); err != nil {
			return nil, fmt.Errorf("gitlab base url is not allowed")
		}
		return &oauthProviderSpec{
			AuthURL:     base + "/oauth/authorize",
			TokenURL:    base + "/oauth/token",
			UserInfoURL: base + "/api/v4/user",
			Scopes:      []string{"read_user"},
		}, nil
	case "bitbucket":
		return &oauthProviderSpec{
			AuthURL:     "https://bitbucket.org/site/oauth2/authorize",
			TokenURL:    "https://bitbucket.org/site/oauth2/access_token",
			UserInfoURL: "https://api.bitbucket.org/2.0/user",
			Scopes:      []string{"account", "email"},
		}, nil
	case "google":
		return &oauthProviderSpec{
			AuthURL:     "https://accounts.google.com/o/oauth2/v2/auth",
			TokenURL:    "https://oauth2.googleapis.com/token",
			UserInfoURL: "https://openidconnect.googleapis.com/v1/userinfo",
			Scopes:      []string{"openid", "email", "profile"},
		}, nil
	case "azure":
		tenant := strings.TrimSpace(m.Tenant)
		if tenant == "" {
			tenant = "common"
		}
		if tenant != url.PathEscape(tenant) {
			return nil, fmt.Errorf("azure tenant is not allowed")
		}
		// With a multi-tenant endpoint (common/organizations/consumers)
		// anyone can register a tenant and set an arbitrary mail claim,
		// so the email must not be trusted for linking to an existing
		// account. A specific tenant's mail is admin-controlled.
		trust := tenant != "common" && tenant != "organizations" && tenant != "consumers"
		return &oauthProviderSpec{
			AuthURL:     fmt.Sprintf("https://login.microsoftonline.com/%s/oauth2/v2.0/authorize", tenant),
			TokenURL:    fmt.Sprintf("https://login.microsoftonline.com/%s/oauth2/v2.0/token", tenant),
			UserInfoURL: "https://graph.microsoft.com/v1.0/me",
			Scopes:      []string{"openid", "email", "profile", "User.Read"},
			TrustEmail:  trust,
		}, nil
	case "discord":
		return &oauthProviderSpec{
			AuthURL:     "https://discord.com/api/oauth2/authorize",
			TokenURL:    "https://discord.com/api/oauth2/token",
			UserInfoURL: "https://discord.com/api/users/@me",
			Scopes:      []string{"identify", "email"},
		}, nil
	case "authentik", "clerk", "infomaniak", "zitadel":
		base := strings.TrimRight(strings.TrimSpace(m.BaseURL), "/")
		if base == "" {
			return nil, fmt.Errorf("base_url is not configured for %s", provider)
		}
		if err := validateOauthBaseURL(base); err != nil {
			return nil, fmt.Errorf("base_url is not allowed for %s", provider)
		}
		// Keep hardcoded /oauth/* paths — these vendors often do not serve
		// discovery at the configured base URL.
		return &oauthProviderSpec{
			AuthURL:     base + "/oauth/authorize",
			TokenURL:    base + "/oauth/token",
			UserInfoURL: base + "/oauth/userinfo",
			Scopes:      []string{"openid", "email", "profile"},
		}, nil
	case "oidc":
		doc, err := oidc.Fetch(ctx, m.BaseURL)
		if err != nil {
			return nil, err
		}
		return &oauthProviderSpec{
			AuthURL:     doc.AuthorizationEndpoint,
			TokenURL:    doc.TokenEndpoint,
			UserInfoURL: doc.UserinfoEndpoint,
			Scopes:      []string{"openid", "email", "profile"},
		}, nil
	default:
		return nil, fmt.Errorf("unsupported oauth provider %q", provider)
	}
}

// oauthPKCEExchangeOptions applies PKCE only for the generic OIDC provider.
// Other providers must not send code_verifier (leftover cookies would break GitHub/GitLab).
func oauthPKCEExchangeOptions(provider, pkce string) ([]oauth2.AuthCodeOption, error) {
	if provider != "oidc" {
		return nil, nil
	}
	if pkce == "" {
		return nil, fmt.Errorf("missing PKCE verifier")
	}
	return []oauth2.AuthCodeOption{oauth2.VerifierOption(pkce)}, nil
}

func oauthStateCookieValue(provider, state string) string {
	return provider + ":" + state
}

func oauthRedirectURI(cfg *config.Config, m *store.OauthMaterial, provider string) string {
	if u := strings.TrimSpace(m.RedirectURI); u != "" {
		return u
	}
	base := ""
	if cfg != nil {
		base = strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/")
	}
	return base + "/api/v1/auth/oauth/" + provider + "/callback"
}

// --- profile fetching ---

type oauthProfile struct {
	ID            string
	Email         string
	Name          string
	EmailVerified bool
	// RegisterUnverified allows creating a NEW account with an unverified
	// provider email (never linking to an existing one). Used for Azure
	// multi-tenant sign-in, where Graph returns no verified flag.
	RegisterUnverified bool
}

func fetchOauthProfile(ctx context.Context, conf *oauth2.Config, tok *oauth2.Token, userInfoURL, provider string, trustEmail bool) (*oauthProfile, error) {
	client := conf.Client(ctx, tok)
	raw, err := fetchOauthJSON(ctx, client, userInfoURL, provider)
	if err != nil {
		return nil, err
	}

	profile := &oauthProfile{}
	switch provider {
	case "github":
		profile.ID = rawOauthStr(raw, "id")
		profile.Name = rawOauthStr(raw, "name")
		if profile.Name == "" {
			profile.Name = rawOauthStr(raw, "login")
		}
		profile.Email = fetchGithubPrimaryEmail(ctx, client)
		profile.EmailVerified = profile.Email != ""
	case "gitlab":
		profile.ID = rawOauthStr(raw, "id")
		profile.Email = rawOauthStr(raw, "email")
		profile.Name = rawOauthStr(raw, "name")
		profile.EmailVerified = rawOauthStr(raw, "confirmed_at") != "" || rawOauthBool(raw, "email_verified")
	case "bitbucket":
		profile.ID = rawOauthStr(raw, "uuid")
		profile.Name = rawOauthStr(raw, "display_name")
		profile.Email, profile.EmailVerified = fetchBitbucketPrimaryEmail(ctx, client)
	case "discord":
		profile.ID = rawOauthStr(raw, "id")
		profile.Email = rawOauthStr(raw, "email")
		profile.Name = rawOauthStr(raw, "username")
		profile.EmailVerified = rawOauthBool(raw, "verified")
	case "google":
		profile.ID = rawOauthStr(raw, "sub")
		profile.Email = rawOauthStr(raw, "email")
		profile.Name = rawOauthStr(raw, "name")
		profile.EmailVerified = rawOauthBool(raw, "email_verified")
	case "azure":
		profile.ID = rawOauthStr(raw, "id")
		profile.Email = rawOauthStr(raw, "mail")
		if profile.Email == "" {
			profile.Email = rawOauthStr(raw, "userPrincipalName")
		}
		profile.Name = rawOauthStr(raw, "displayName")
		// Graph /me has no email-verified flag. Only a single-tenant app
		// (trustEmail) may link by email; multi-tenant sign-in may create
		// a fresh account but never take over an existing one.
		profile.EmailVerified = trustEmail && profile.Email != ""
		profile.RegisterUnverified = profile.Email != ""
	case "oidc":
		profile.ID = rawOauthStr(raw, "sub")
		profile.Email = rawOauthStr(raw, "email")
		profile.Name = rawOauthStr(raw, "name")
		// A missing email_verified claim is NOT verification: an IdP that
		// omits it may let users assert arbitrary emails, so it must never
		// link into an existing account. Only an explicit true counts.
		// A fresh account may still be created (registration-gated) and is
		// audit-marked as unverified, mirroring Azure multi-tenant.
		profile.EmailVerified = rawOauthBool(raw, "email_verified")
		profile.RegisterUnverified = profile.Email != ""
	default: // generic OIDC-style userinfo (authentik, clerk, infomaniak, zitadel, ...)
		profile.ID = rawOauthStr(raw, "sub")
		profile.Email = rawOauthStr(raw, "email")
		profile.Name = rawOauthStr(raw, "name")
		profile.EmailVerified = rawOauthBool(raw, "email_verified")
	}
	return profile, nil
}

func fetchOauthJSON(ctx context.Context, client *http.Client, url, provider string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if provider == "github" {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func rawOauthStr(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return fmt.Sprintf("%.0f", t)
	default:
		// Booleans/objects/arrays are never a valid id, email, or name;
		// stringifying them could collide distinct provider accounts.
		return ""
	}
}

func rawOauthBool(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(t, "true") || t == "1"
	default:
		return false
	}
}

func fetchGithubPrimaryEmail(ctx context.Context, client *http.Client) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user/emails", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return ""
	}
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&emails); err != nil {
		return ""
	}
	for _, e := range emails {
		if e.Primary && e.Verified {
			return e.Email
		}
	}
	for _, e := range emails {
		if e.Verified {
			return e.Email
		}
	}
	return ""
}

func fetchBitbucketPrimaryEmail(ctx context.Context, client *http.Client) (string, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.bitbucket.org/2.0/user/emails", nil)
	if err != nil {
		return "", false
	}
	res, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return "", false
	}
	var payload struct {
		Values []struct {
			Email       string `json:"email"`
			IsPrimary   bool   `json:"is_primary"`
			IsConfirmed bool   `json:"is_confirmed"`
		} `json:"values"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&payload); err != nil {
		return "", false
	}
	for _, e := range payload.Values {
		if e.IsPrimary && e.IsConfirmed {
			return e.Email, true
		}
	}
	for _, e := range payload.Values {
		if e.IsConfirmed {
			return e.Email, true
		}
	}
	return "", false
}
