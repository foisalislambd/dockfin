package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/dockfin/dockfin/internal/crypto"
	"github.com/dockfin/dockfin/internal/envvars"
	"github.com/dockfin/dockfin/internal/git"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) handleListEnvVars(w http.ResponseWriter, r *http.Request) {
	resourceType := r.URL.Query().Get("resource_type")
	rid, err := uuid.Parse(r.URL.Query().Get("resource_id"))
	if err != nil || resourceType == "" {
		writeError(w, http.StatusBadRequest, "resource_type and resource_id required")
		return
	}
	teamID := currentTeamID(r)
	if err := a.assertEnvVarResource(r, teamID, resourceType, rid); err != nil {
		mapStoreErr(w, err)
		return
	}
	// Coolify: once compose is loaded, Environment Variables auto-fill
	// SERVICE_* keys. That sync creates/deletes rows, so a view-only
	// grant must not trigger it from a GET.
	if resourceType == "application" && a.requireManageAccess(r, resourceType, rid) == nil {
		a.ensureApplicationComposeEnv(r.Context(), teamID, rid)
	}
	reveal := r.URL.Query().Get("reveal") == "1"
	if reveal {
		if !requireStepUpForSession(w, r) {
			return
		}
		// Plaintext secrets require a manage grant (or admin/unrestricted);
		// a view/deploy grant must not be able to read them back.
		if err := a.requireManageAccess(r, resourceType, rid); err != nil {
			mapStoreErr(w, err)
			return
		}
	}
	vars, err := a.Store.ListEnvVars(r.Context(), teamID, resourceType, rid, reveal)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if reveal {
		// Bulk plaintext reveal is audited like export/single reveal.
		w.Header().Set("Cache-Control", "no-store")
	}
	for i := range vars {
		if vars[i].IsLocked {
			// Locked values are write-only, even for manage reveal.
			vars[i].Value = ""
		}
	}
	if previewQ := r.URL.Query().Get("is_preview"); previewQ == "true" || previewQ == "1" || previewQ == "false" || previewQ == "0" {
		want := previewQ == "true" || previewQ == "1"
		filtered := vars[:0]
		for _, v := range vars {
			if v.IsPreview == want {
				filtered = append(filtered, v)
			}
		}
		vars = filtered
	}
	if reveal {
		// Bulk plaintext reveal is audited like single reveal/export
		// (count only, never values).
		n := 0
		for _, v := range vars {
			if !v.IsLocked && v.HasValue {
				n++
			}
		}
		a.recordEnvReveal(r, resourceType, rid.String(), fmt.Sprintf("(bulk reveal of %d variables)", n))
	}
	writeJSON(w, http.StatusOK, map[string]any{"environment_variables": vars})
}

// recordEnvReveal audits a single-variable plaintext reveal. The value
// itself is never logged; only the key name.
func (a *API) recordEnvReveal(r *http.Request, resourceType, varID, key string) {
	if a == nil || a.Store == nil {
		return
	}
	row := store.AuditLog{
		TeamID:       currentTeamID(r),
		Method:       r.Method,
		Path:         r.URL.Path,
		Action:       "reveal",
		Category:     "resource",
		Summary:      "Revealed environment variable " + key,
		ResourceType: resourceType,
		ResourceID:   varID,
		StatusCode:   http.StatusOK,
		IP:           a.rateLimitIP(r),
		UserAgent:    r.UserAgent(),
	}
	if u := currentUser(r); u != nil {
		id := u.ID
		row.UserID = &id
		row.ActorEmail = u.Email
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = a.Store.InsertAuditLog(ctx, row)
}

// handleRevealEnvVar returns one variable's plaintext so list views can
// stay masked (has_value only) until the user explicitly reveals a row.
func (a *API) handleRevealEnvVar(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "varID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if !requireStepUpForSession(w, r) {
		return
	}
	teamID := currentTeamID(r)
	typ, rid, err := a.Store.EnvVarTarget(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.requireManageAccess(r, typ, rid); err != nil {
		mapStoreErr(w, err)
		return
	}
	v, err := a.Store.GetEnvVar(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if v.IsLocked {
		writeError(w, http.StatusForbidden, "environment variable is locked")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	a.recordEnvReveal(r, "env-vars", id.String(), v.Key)
	writeJSON(w, http.StatusOK, map[string]any{"id": v.ID, "key": v.Key, "value": v.Value, "has_value": v.HasValue})
}

// handleRevealSharedEnvVar is the shared-variable counterpart; reveal
// requires the same authorization as list reveal=1 for the scope.
func (a *API) handleRevealSharedEnvVar(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "varID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if !requireStepUpForSession(w, r) {
		return
	}
	teamID := currentTeamID(r)
	v, err := a.Store.GetSharedEnvVar(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.authorizeSharedEnv(r, teamID, v.ScopeType, v.ScopeID, false, true); err != nil {
		mapStoreErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	a.recordEnvReveal(r, "shared-env-vars", id.String(), v.Key)
	writeJSON(w, http.StatusOK, map[string]any{"id": v.ID, "key": v.Key, "value": v.Value, "has_value": v.HasValue})
}

func (a *API) handleUpsertEnvVar(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ResourceType  string `json:"resource_type"`
		ResourceID    string `json:"resource_id"`
		Key           string `json:"key"`
		Value         string `json:"value"`
		IsRuntime     *bool  `json:"is_runtime"`
		IsBuildtime   *bool  `json:"is_buildtime"`
		IsLiteral     bool   `json:"is_literal"`
		IsMultiline   bool   `json:"is_multiline"`
		IsLocked      bool   `json:"is_locked"`
		IsPreview     bool   `json:"is_preview"`
		IsBuildSecret *bool  `json:"is_build_secret"`
		Comment       string `json:"comment"`
		KeepValue     bool   `json:"keep_value"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	rid, err := uuid.Parse(body.ResourceID)
	if err != nil || body.ResourceType == "" || body.Key == "" {
		writeError(w, http.StatusBadRequest, "resource_type, resource_id, key required")
		return
	}
	if !envvars.ValidEnvKey(body.Key) {
		writeError(w, http.StatusBadRequest, "invalid environment variable key")
		return
	}
	teamID := currentTeamID(r)
	if err := a.assertEnvVarResource(r, teamID, body.ResourceType, rid); err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.requireManageAccess(r, body.ResourceType, rid); err != nil {
		mapStoreErr(w, err)
		return
	}
	runtime := true
	if body.IsRuntime != nil {
		runtime = *body.IsRuntime
	}
	// Default runtime-only: build args persist in image history, so a
	// secret must not become buildtime unless explicitly requested
	// (public frontend keys are the exception).
	buildtime := isPublicBuildEnvKey(body.Key)
	if body.IsBuildtime != nil {
		buildtime = *body.IsBuildtime
	}
	buildSecret := false
	if body.IsBuildSecret != nil {
		buildSecret = *body.IsBuildSecret
	}
	// Multiline implies literal (Coolify).
	literal := body.IsLiteral || body.IsMultiline
	v, err := a.Store.UpsertEnvVar(r.Context(), teamID, body.ResourceType, rid, store.UpsertEnvVarInput{
		Key:           body.Key,
		Value:         body.Value,
		Runtime:       runtime,
		Buildtime:     buildtime,
		Literal:       literal,
		Multiline:     body.IsMultiline,
		Locked:        body.IsLocked,
		IsPreview:     body.IsPreview,
		IsBuildSecret: buildSecret,
		Comment:       body.Comment,
		KeepValue:     body.KeepValue,
	})
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	// Never echo plaintext from a write: a keep_value upsert would
	// otherwise return the stored secret, bypassing the step-up +
	// audit gate on reveal/export. has_value still reports presence.
	v.Value = ""
	writeJSON(w, http.StatusOK, v)
}

func (a *API) handleLockEnvVar(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "varID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body struct {
		Locked *bool `json:"locked"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Locked == nil {
		writeError(w, http.StatusBadRequest, "locked required")
		return
	}
	teamID := currentTeamID(r)
	typ, rid, err := a.Store.EnvVarTarget(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.requireManageAccess(r, typ, rid); err != nil {
		mapStoreErr(w, err)
		return
	}
	v, err := a.Store.SetEnvVarLocked(r.Context(), teamID, id, *body.Locked)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	// Unlocking must not return the plaintext either (same reveal gate).
	v.Value = ""
	writeJSON(w, http.StatusOK, v)
}

func (a *API) handleDeleteEnvVar(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "varID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	teamID := currentTeamID(r)
	typ, rid, err := a.Store.EnvVarTarget(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.requireManageAccess(r, typ, rid); err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.Store.DeleteEnvVar(r.Context(), teamID, id); err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (a *API) handleCancelDeployment(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "deploymentID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := a.requireResourceAccess(r, "deployment", id, true, false); err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.Store.CancelDeployment(r.Context(), currentTeamID(r), id); err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
}

func (a *API) handleSetWebhookSecret(w http.ResponseWriter, r *http.Request) {
	appID, err := uuid.Parse(chi.URLParam(r, "appID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body struct {
		Secret string `json:"secret"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if body.Secret != "" && len(body.Secret) < 16 {
		writeError(w, http.StatusBadRequest, "webhook secret must be at least 16 characters")
		return
	}
	if body.Secret == "" {
		body.Secret, _ = crypto.RandomToken(24)
	}
	if err := a.Store.SetWebhookSecret(r.Context(), currentTeamID(r), appID, body.Secret); err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"secret": body.Secret})
}

func (a *API) handleListSharedEnv(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope_type")
	if scope == "" {
		scope = "team"
	}
	var scopeID *uuid.UUID
	if s := r.URL.Query().Get("scope_id"); s != "" {
		id, err := uuid.Parse(s)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid scope_id")
			return
		}
		scopeID = &id
	}
	reveal := r.URL.Query().Get("reveal") == "1"
	if reveal && !requireStepUpForSession(w, r) {
		return
	}
	if err := a.authorizeSharedEnv(r, currentTeamID(r), scope, scopeID, false, reveal); err != nil {
		mapStoreErr(w, err)
		return
	}
	vars, err := a.Store.ListSharedEnv(r.Context(), currentTeamID(r), scope, scopeID, reveal)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if reveal {
		w.Header().Set("Cache-Control", "no-store")
		n := 0
		for _, v := range vars {
			if v.HasValue {
				n++
			}
		}
		scopeRef := scope
		if scopeID != nil {
			scopeRef = scopeID.String()
		}
		a.recordEnvReveal(r, "shared-env-vars", scopeRef, fmt.Sprintf("(bulk reveal of %d shared variables)", n))
	}
	writeJSON(w, http.StatusOK, map[string]any{"shared_environment_variables": vars})
}

func (a *API) handleUpsertSharedEnv(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ScopeType string `json:"scope_type"`
		ScopeID   string `json:"scope_id"`
		Key       string `json:"key"`
		Value     string `json:"value"`
		IsLiteral bool   `json:"is_literal"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Key == "" {
		writeError(w, http.StatusBadRequest, "key required")
		return
	}
	if !envvars.ValidEnvKey(body.Key) {
		writeError(w, http.StatusBadRequest, "invalid environment variable key")
		return
	}
	if body.ScopeType == "" {
		body.ScopeType = "team"
	}
	var scopeID *uuid.UUID
	if body.ScopeID != "" {
		id, err := uuid.Parse(body.ScopeID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid scope_id")
			return
		}
		scopeID = &id
	}
	teamID := currentTeamID(r)
	if err := a.authorizeSharedEnv(r, teamID, body.ScopeType, scopeID, true, true); err != nil {
		mapStoreErr(w, err)
		return
	}
	v, err := a.Store.UpsertSharedEnv(r.Context(), teamID, body.ScopeType, scopeID, body.Key, body.Value, body.IsLiteral)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	v.Value = "" // writes never echo plaintext (see handleUpsertEnvVar)
	writeJSON(w, http.StatusOK, v)
}

func (a *API) assertSharedEnvScope(r *http.Request, teamID uuid.UUID, scopeType string, scopeID *uuid.UUID) error {
	switch scopeType {
	case "team":
		if scopeID != nil {
			return store.ErrNotFound
		}
		return nil
	case "project":
		if scopeID == nil {
			return store.ErrNotFound
		}
		_, err := a.Store.GetProject(r.Context(), teamID, *scopeID)
		return err
	case "environment":
		if scopeID == nil {
			return store.ErrNotFound
		}
		_, err := a.Store.GetEnvironment(r.Context(), teamID, *scopeID)
		return err
	case "server":
		if scopeID == nil {
			return store.ErrNotFound
		}
		_, err := a.Store.GetServer(r.Context(), teamID, *scopeID)
		return err
	default:
		return store.ErrNotFound
	}
}

// authorizeSharedEnv enforces project ACL on shared env vars. Team- and
// server-scoped values are injected into every deploy on that scope, so
// they require an unrestricted member (admin or non-limited); project and
// environment scopes require a grant on that project, manage to write or
// reveal plaintext.
func (a *API) authorizeSharedEnv(r *http.Request, teamID uuid.UUID, scopeType string, scopeID *uuid.UUID, write, reveal bool) error {
	if err := a.assertSharedEnvScope(r, teamID, scopeType, scopeID); err != nil {
		return err
	}
	switch scopeType {
	case "team", "server":
		if !a.unrestrictedMember(r) {
			return store.ErrNotFound
		}
		return nil
	case "project":
		if write || reveal {
			return a.requireManageAccess(r, "project", *scopeID)
		}
		return a.requireResourceAccess(r, "project", *scopeID, false, false)
	case "environment":
		if write || reveal {
			return a.requireManageAccess(r, "environment", *scopeID)
		}
		return a.requireResourceAccess(r, "environment", *scopeID, false, false)
	default:
		return store.ErrNotFound
	}
}

func (a *API) assertEnvVarResource(r *http.Request, teamID uuid.UUID, resourceType string, resourceID uuid.UUID) error {
	write := r.Method != http.MethodGet && r.Method != http.MethodHead
	switch resourceType {
	case "application", "database", "service":
		var err error
		switch resourceType {
		case "application":
			_, err = a.Store.GetApplication(r.Context(), teamID, resourceID)
		case "database":
			_, err = a.Store.GetDatabase(r.Context(), teamID, resourceID)
		default:
			_, err = a.Store.GetService(r.Context(), teamID, resourceID)
		}
		if err != nil {
			return err
		}
		return a.requireResourceAccess(r, resourceType, resourceID, write, r.Method == http.MethodDelete)
	default:
		return store.ErrNotFound
	}
}

// verifyWebhookAuth requires a configured webhook secret unless unsigned
// webhooks are explicitly allowed (DOCKFIN_ALLOW_UNSIGNED_WEBHOOKS=1).
func (a *API) verifyWebhookAuth(r *http.Request, appID uuid.UUID, body []byte) error {
	secret, err := a.Store.GetWebhookSecret(r.Context(), appID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return errUnauthorizedWebhook
	}
	if secret == "" {
		if a.Cfg != nil && a.Cfg.AllowUnsignedWebhooks {
			return nil
		}
		return errUnauthorizedWebhook
	}
	if sig := r.Header.Get("X-Hub-Signature-256"); sig != "" {
		if !git.VerifyGitHubSignature(secret, body, sig) {
			return errUnauthorizedWebhook
		}
		return nil
	}
	if sig := r.Header.Get("X-Hub-Signature"); sig != "" {
		if !git.VerifyGitHubSignature(secret, body, sig) {
			return errUnauthorizedWebhook
		}
		return nil
	}
	if tok := r.Header.Get("X-Gitlab-Token"); tok != "" {
		if !secureTokenEqual(secret, tok) {
			return errUnauthorizedWebhook
		}
		return nil
	}
	if q := r.URL.Query().Get("secret"); q != "" {
		// Query secrets leak to logs; keep for compatibility but constant-time compare.
		if !secureTokenEqual(secret, q) {
			return errUnauthorizedWebhook
		}
		return nil
	}
	return errUnauthorizedWebhook
}

var errUnauthorizedWebhook = errStr("invalid webhook signature")

type errStr string

func (e errStr) Error() string { return string(e) }
