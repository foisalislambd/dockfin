package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/envvars"
	"github.com/dockfin/dockfin/internal/services"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

// Bulk .env import/export for application/database/service env vars and
// shared env vars. Values are never logged, audited or returned by import
// (preview/apply responses carry key names and counts only); export is the
// one plaintext path and is step-up + manage gated like reveal.

const (
	maxEnvImportBytes = 256 << 10 // 256 KiB of dotenv text
	maxEnvImportVars  = 500
)

type envImportResult struct {
	DryRun        bool     `json:"dry_run"`
	Mode          string   `json:"mode"`
	Total         int      `json:"total"`
	Created       int      `json:"created"`
	Updated       int      `json:"updated"`
	Skipped       int      `json:"skipped"`
	Unchanged     int      `json:"unchanged"`
	SkippedLocked int      `json:"skipped_locked"`
	NewKeys       []string `json:"new_keys"`
	ChangedKeys   []string `json:"changed_keys"`
	UnchangedKeys []string `json:"unchanged_keys"`
	LockedKeys    []string `json:"locked_keys"`
}

var envImportLine = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_.]*)\s*=(.*)$`)
var envImportBareKey = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_.]*)\s*$`)

// parseEnvImport normalizes common dotenv paste shapes (export prefix,
// spaces around =, bare KEY lines, BOM, CRLF) and then defers to
// services.ParseEnvFile for quoting/comment semantics.
func parseEnvImport(content string) (map[string]string, []string, error) {
	if len(content) > maxEnvImportBytes {
		return nil, nil, fmt.Errorf("env content too large (max %d KiB)", maxEnvImportBytes>>10)
	}
	content = strings.TrimPrefix(content, "\ufeff")
	var lines []string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			lines = append(lines, line)
			continue
		}
		if m := envImportLine.FindStringSubmatch(line); m != nil {
			lines = append(lines, m[1]+"="+m[2])
			continue
		}
		if m := envImportBareKey.FindStringSubmatch(line); m != nil {
			lines = append(lines, m[1]+"=")
			continue
		}
		lines = append(lines, line) // let ParseEnvFile reject it
	}
	parsed, err := services.ParseEnvFile(strings.Join(lines, "\n"))
	if err != nil {
		return nil, nil, fmt.Errorf("invalid .env content: check each line is KEY=value")
	}
	if len(parsed) == 0 {
		return nil, nil, fmt.Errorf("no variables found in .env content")
	}
	if len(parsed) > maxEnvImportVars {
		return nil, nil, fmt.Errorf("too many variables (max %d per import)", maxEnvImportVars)
	}
	keys := make([]string, 0, len(parsed))
	for k, v := range parsed {
		if !envvars.ValidEnvKey(k) {
			return nil, nil, fmt.Errorf("invalid environment variable key %q", k)
		}
		if len(v) > 64<<10 {
			return nil, nil, fmt.Errorf("value for %s is too large", k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return parsed, keys, nil
}

func normalizeEnvImportMode(mode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "overwrite":
		return "overwrite", nil
	case "skip":
		return "skip", nil
	default:
		return "", fmt.Errorf("mode must be overwrite or skip")
	}
}

func newEnvImportResult(mode string, dryRun bool, total int) *envImportResult {
	return &envImportResult{
		DryRun: dryRun, Mode: mode, Total: total,
		NewKeys: []string{}, ChangedKeys: []string{},
		UnchangedKeys: []string{}, LockedKeys: []string{},
	}
}

// envImportOptions controls runtime/buildtime flags on import. Nil means
// "default for new vars, preserve for existing"; a set value forces the
// flag on every imported variable. Frontend migration shapes
// (NEXT_PUBLIC_*/VITE_* next to a backend + Postgres) need buildtime=true
// or the values never reach the browser bundle.
type envImportOptions struct {
	Runtime   *bool
	Buildtime *bool
}

// isPublicBuildEnvKey reports keys frameworks inline into frontend bundles
// at build time; they are marked buildtime on import unless the caller
// explicitly forces buildtime off.
func isPublicBuildEnvKey(key string) bool {
	for _, prefix := range []string{"NEXT_PUBLIC_", "VITE_", "REACT_APP_", "PUBLIC_", "NUXT_PUBLIC_", "GATSBY_"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// importEnvVars applies (or previews) a dotenv import on one resource.
// Existing flags (runtime/buildtime/literal/comment/…) are preserved on
// overwrite unless opts forces them; locked variables are never
// overwritten in either mode.
func (a *API) importEnvVars(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID, content, mode string, dryRun, isPreview bool, opts envImportOptions) (*envImportResult, error) {
	mode, err := normalizeEnvImportMode(mode)
	if err != nil {
		return nil, err
	}
	parsed, keys, err := parseEnvImport(content)
	if err != nil {
		return nil, err
	}
	existing, err := a.Store.ListEnvVars(ctx, teamID, resourceType, resourceID, true)
	if err != nil {
		return nil, err
	}
	byKey := map[string]store.EnvVar{}
	for _, v := range existing {
		if v.IsPreview == isPreview {
			byKey[v.Key] = v
		}
	}
	res := newEnvImportResult(mode, dryRun, len(keys))
	for _, k := range keys {
		value := parsed[k]
		cur, exists := byKey[k]
		// A same-value var whose runtime/buildtime flags do not match the
		// requested import options still needs the flag fix applied.
		flagMismatch := exists && ((opts.Runtime != nil && cur.IsRuntime != *opts.Runtime) ||
			(opts.Buildtime != nil && cur.IsBuildtime != *opts.Buildtime) ||
			(opts.Buildtime == nil && isPublicBuildEnvKey(k) && !cur.IsBuildtime))
		switch {
		case exists && cur.IsLocked:
			res.SkippedLocked++
			res.LockedKeys = append(res.LockedKeys, k)
			continue
		case exists && cur.Value == value && !flagMismatch:
			res.Unchanged++
			res.UnchangedKeys = append(res.UnchangedKeys, k)
			continue
		case exists && mode == "skip" && cur.Value != value:
			res.Skipped++
			res.ChangedKeys = append(res.ChangedKeys, k)
			continue
		case exists:
			res.Updated++
			res.ChangedKeys = append(res.ChangedKeys, k)
		default:
			res.Created++
			res.NewKeys = append(res.NewKeys, k)
		}
		if dryRun {
			continue
		}
		in := store.UpsertEnvVarInput{
			Key: k, Value: value, Runtime: true, Buildtime: isPublicBuildEnvKey(k),
			Literal: strings.Contains(value, "\n"), Multiline: strings.Contains(value, "\n"),
			IsPreview: isPreview,
		}
		if exists {
			in.Runtime, in.Buildtime = cur.IsRuntime, cur.IsBuildtime
			in.Literal, in.Multiline = cur.IsLiteral, cur.IsMultiline
			in.IsBuildSecret, in.Comment = cur.IsBuildSecret, cur.Comment
			if strings.Contains(value, "\n") {
				in.Literal, in.Multiline = true, true
			}
		}
		if isPublicBuildEnvKey(k) && opts.Buildtime == nil {
			in.Buildtime = true
		}
		if opts.Runtime != nil {
			in.Runtime = *opts.Runtime
		}
		if opts.Buildtime != nil {
			in.Buildtime = *opts.Buildtime
		}
		if _, err := a.Store.UpsertEnvVar(ctx, teamID, resourceType, resourceID, in); err != nil {
			return res, err
		}
	}
	return res, nil
}

// exportEnvVars renders dotenv text. Locked variables are write-only and
// are excluded (counted in lockedSkipped), never exported.
func (a *API) exportEnvVars(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID, isPreview bool) (string, int, int, error) {
	vars, err := a.Store.ListEnvVars(ctx, teamID, resourceType, resourceID, true)
	if err != nil {
		return "", 0, 0, err
	}
	out := map[string]string{}
	locked := 0
	for _, v := range vars {
		if v.IsPreview != isPreview {
			continue
		}
		if v.IsLocked {
			locked++
			continue
		}
		out[v.Key] = v.Value
	}
	return services.FormatEnvFile(out), len(out), locked, nil
}

func (a *API) importSharedEnvVars(ctx context.Context, teamID uuid.UUID, scopeType string, scopeID *uuid.UUID, content, mode string, dryRun bool) (*envImportResult, error) {
	mode, err := normalizeEnvImportMode(mode)
	if err != nil {
		return nil, err
	}
	parsed, keys, err := parseEnvImport(content)
	if err != nil {
		return nil, err
	}
	existing, err := a.Store.ListSharedEnv(ctx, teamID, scopeType, scopeID, true)
	if err != nil {
		return nil, err
	}
	byKey := map[string]store.SharedEnvVar{}
	for _, v := range existing {
		byKey[v.Key] = v
	}
	res := newEnvImportResult(mode, dryRun, len(keys))
	for _, k := range keys {
		value := parsed[k]
		cur, exists := byKey[k]
		switch {
		case exists && cur.Value == value:
			res.Unchanged++
			res.UnchangedKeys = append(res.UnchangedKeys, k)
			continue
		case exists && mode == "skip":
			res.Skipped++
			res.ChangedKeys = append(res.ChangedKeys, k)
			continue
		case exists:
			res.Updated++
			res.ChangedKeys = append(res.ChangedKeys, k)
		default:
			res.Created++
			res.NewKeys = append(res.NewKeys, k)
		}
		if dryRun {
			continue
		}
		literal := strings.Contains(value, "\n")
		if exists {
			literal = cur.IsLiteral || literal
		}
		if _, err := a.Store.UpsertSharedEnv(ctx, teamID, scopeType, scopeID, k, value, literal); err != nil {
			return res, err
		}
	}
	return res, nil
}

func (a *API) exportSharedEnvVars(ctx context.Context, teamID uuid.UUID, scopeType string, scopeID *uuid.UUID) (string, int, error) {
	vars, err := a.Store.ListSharedEnv(ctx, teamID, scopeType, scopeID, true)
	if err != nil {
		return "", 0, err
	}
	out := map[string]string{}
	for _, v := range vars {
		out[v.Key] = v.Value
	}
	return services.FormatEnvFile(out), len(out), nil
}

// auditEnvBulk records an import/export with counts only — never keys or
// values.
func (a *API) auditEnvBulk(r *http.Request, action, summary string) {
	if a == nil || a.Store == nil {
		return
	}
	row := store.AuditLog{
		TeamID: currentTeamID(r), Method: r.Method, Path: r.URL.Path,
		Action: action, Category: "resource", Summary: summary,
		ResourceType: "env-vars", StatusCode: http.StatusOK,
		IP: a.rateLimitIP(r), UserAgent: r.UserAgent(),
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

type envImportBody struct {
	ResourceType string `json:"resource_type"`
	ResourceID   string `json:"resource_id"`
	ScopeType    string `json:"scope_type"`
	ScopeID      string `json:"scope_id"`
	Content      string `json:"content"`
	Mode         string `json:"mode"`
	DryRun       bool   `json:"dry_run"`
	IsPreview    bool   `json:"is_preview"`
	IsRuntime    *bool  `json:"is_runtime"`
	IsBuildtime  *bool  `json:"is_buildtime"`
}

func writeEnvImportErr(w http.ResponseWriter, err error) {
	// Validation errors from parse/mode are client errors; store errors
	// keep their mapping. Distinguish by message prefix set above.
	msg := err.Error()
	for _, p := range []string{"env content", "invalid .env", "no variables", "too many", "invalid environment", "value for", "mode must"} {
		if strings.HasPrefix(msg, p) {
			writeError(w, http.StatusBadRequest, msg)
			return
		}
	}
	mapStoreErr(w, err)
}

func (a *API) handleImportEnvVars(w http.ResponseWriter, r *http.Request) {
	var body envImportBody
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	rid, err := uuid.Parse(body.ResourceID)
	if err != nil || body.ResourceType == "" {
		writeError(w, http.StatusBadRequest, "resource_type and resource_id required")
		return
	}
	if len(body.Content) > maxEnvImportBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "env content too large")
		return
	}
	if body.DryRun && !requireStepUpForSession(w, r) {
		// Preview distinguishes changed vs unchanged, i.e. it verifies
		// guesses against stored secrets; gate it like reveal.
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
	res, err := a.importEnvVars(r.Context(), teamID, body.ResourceType, rid, body.Content, body.Mode, body.DryRun, body.IsPreview, envImportOptions{Runtime: body.IsRuntime, Buildtime: body.IsBuildtime})
	if err != nil {
		writeEnvImportErr(w, err)
		return
	}
	if !body.DryRun {
		a.auditEnvBulk(r, "import", fmt.Sprintf("Imported env vars into %s: %d created, %d updated, %d skipped, %d unchanged, %d locked",
			body.ResourceType, res.Created, res.Updated, res.Skipped, res.Unchanged, res.SkippedLocked))
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *API) handleExportEnvVars(w http.ResponseWriter, r *http.Request) {
	resourceType := r.URL.Query().Get("resource_type")
	rid, err := uuid.Parse(r.URL.Query().Get("resource_id"))
	if err != nil || resourceType == "" {
		writeError(w, http.StatusBadRequest, "resource_type and resource_id required")
		return
	}
	if !requireStepUpForSession(w, r) {
		return
	}
	teamID := currentTeamID(r)
	if err := a.assertEnvVarResource(r, teamID, resourceType, rid); err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.requireManageAccess(r, resourceType, rid); err != nil {
		mapStoreErr(w, err)
		return
	}
	isPreview := r.URL.Query().Get("is_preview") == "true" || r.URL.Query().Get("is_preview") == "1"
	content, count, locked, err := a.exportEnvVars(r.Context(), teamID, resourceType, rid, isPreview)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	a.auditEnvBulk(r, "export", fmt.Sprintf("Exported %d env vars from %s (%d locked excluded)", count, resourceType, locked))
	if r.URL.Query().Get("format") == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename=".env"`)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(content)) // #nosec G705 -- text/plain attachment download with nosniff, never rendered as HTML
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"content": content, "count": count, "locked_skipped": locked,
	})
}

func parseSharedScope(scopeType, scopeID string) (string, *uuid.UUID, error) {
	if scopeType == "" {
		scopeType = "team"
	}
	if scopeID == "" {
		return scopeType, nil, nil
	}
	id, err := uuid.Parse(scopeID)
	if err != nil {
		return "", nil, err
	}
	return scopeType, &id, nil
}

func (a *API) handleImportSharedEnvVars(w http.ResponseWriter, r *http.Request) {
	var body envImportBody
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if len(body.Content) > maxEnvImportBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "env content too large")
		return
	}
	scopeType, scopeID, err := parseSharedScope(body.ScopeType, body.ScopeID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid scope_id")
		return
	}
	if body.DryRun && !requireStepUpForSession(w, r) {
		return
	}
	teamID := currentTeamID(r)
	if err := a.authorizeSharedEnv(r, teamID, scopeType, scopeID, true, true); err != nil {
		mapStoreErr(w, err)
		return
	}
	res, err := a.importSharedEnvVars(r.Context(), teamID, scopeType, scopeID, body.Content, body.Mode, body.DryRun)
	if err != nil {
		writeEnvImportErr(w, err)
		return
	}
	if !body.DryRun {
		a.auditEnvBulk(r, "import", fmt.Sprintf("Imported shared env vars (%s scope): %d created, %d updated, %d skipped, %d unchanged",
			scopeType, res.Created, res.Updated, res.Skipped, res.Unchanged))
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *API) handleExportSharedEnvVars(w http.ResponseWriter, r *http.Request) {
	if !requireStepUpForSession(w, r) {
		return
	}
	scopeType, scopeID, err := parseSharedScope(r.URL.Query().Get("scope_type"), r.URL.Query().Get("scope_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid scope_id")
		return
	}
	teamID := currentTeamID(r)
	if err := a.authorizeSharedEnv(r, teamID, scopeType, scopeID, false, true); err != nil {
		mapStoreErr(w, err)
		return
	}
	content, count, err := a.exportSharedEnvVars(r.Context(), teamID, scopeType, scopeID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	a.auditEnvBulk(r, "export", fmt.Sprintf("Exported %d shared env vars (%s scope)", count, scopeType))
	if r.URL.Query().Get("format") == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename=".env"`)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(content)) // #nosec G705 -- text/plain attachment download with nosniff, never rendered as HTML
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"content": content, "count": count, "locked_skipped": 0})
}
