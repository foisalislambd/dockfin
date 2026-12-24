package httpapi

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	return h.Hijack()
}

func (a *API) auditMutations(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions ||
			r.URL.Path == "/api/v1/mcp" {
			// MCP tools/call writes its own category="mcp" audit row per
			// call; a generic mutation row per JSON-RPC POST would double it.
			next.ServeHTTP(w, r)
			return
		}
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(sw, r)

		teamID := currentTeamID(r)
		var uid *uuid.UUID
		if u, ok := r.Context().Value(ctxUser).(*store.User); ok && u != nil {
			id := u.ID
			uid = &id
		}
		action, rtype, rid := auditFromPath(r.Method, r.URL.Path)
		category, summary := classifyAudit(r.Method, r.URL.Path, action, rtype)
		if sw.code >= 400 {
			summary += " (failed)"
		}
		email := ""
		if u, ok := r.Context().Value(ctxUser).(*store.User); ok && u != nil {
			email = u.Email
		}
		auditCtx, auditCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer auditCancel()
		path := r.URL.Path
		if len(path) > 512 {
			path = path[:512]
		}
		ua := r.UserAgent()
		if len(ua) > 512 {
			ua = ua[:512]
		}
		_ = a.Store.InsertAuditLog(auditCtx, store.AuditLog{
			TeamID:       teamID,
			UserID:       uid,
			ActorEmail:   email,
			Method:       r.Method,
			Path:         path,
			Action:       action,
			Category:     category,
			Summary:      summary,
			ResourceType: rtype,
			ResourceID:   rid,
			StatusCode:   sw.code,
			IP:           a.rateLimitIP(r),
			UserAgent:    ua,
		})
	})
}

func (a *API) recordAuth(r *http.Request, user *store.User, email, action, summary string, status int) {
	if a == nil || a.Store == nil || r == nil {
		return
	}
	// Email/user-agent are attacker-controlled on failed logins; bound
	// what lands in the audit table.
	trunc := func(s string, n int) string {
		if len(s) > n {
			return s[:n]
		}
		return s
	}
	row := store.AuditLog{
		Method:       r.Method,
		Path:         r.URL.Path,
		Action:       action,
		Category:     "auth",
		Summary:      summary,
		ResourceType: "auth",
		ActorEmail:   trunc(strings.TrimSpace(email), 254),
		StatusCode:   status,
		IP:           a.rateLimitIP(r),
		UserAgent:    trunc(r.UserAgent(), 512),
	}
	if user != nil {
		id := user.ID
		row.UserID = &id
		if row.ActorEmail == "" {
			row.ActorEmail = user.Email
		}
	}
	// Auth events are instance-scoped (no team): fanning them out to every
	// team the user belongs to leaked login emails/IPs to unrelated team
	// admins. Only instance admins see unscoped auth rows.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = a.Store.InsertAuditLog(ctx, row)
}

func (a *API) startMaintenance() {
	if a == nil {
		return
	}
	a.maintOnce.Do(func() {
		if a.Store == nil {
			return
		}
		go func() {
			a.pruneMaintenance()
			ticker := time.NewTicker(time.Hour)
			defer ticker.Stop()
			for range ticker.C {
				a.pruneMaintenance()
			}
		}()
	})
}

func (a *API) pruneMaintenance() {
	if a == nil || a.Store == nil {
		return
	}
	days := 90
	if a.Cfg != nil {
		days = a.Cfg.AuditRetentionDays
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := a.Store.PruneAuditLogs(ctx, days); err != nil && a.Logger != nil {
		a.Logger.Warn("audit retention prune failed", "error", err.Error())
	}
	if a.Cfg != nil && a.Cfg.RateLimitStore == "postgres" {
		if err := a.Store.PruneRateLimitHits(ctx); err != nil && a.Logger != nil {
			a.Logger.Warn("rate limit prune failed", "error", err.Error())
		}
	}
}

func (a *API) handleListAuditLogs(w http.ResponseWriter, r *http.Request) {
	if !isTeamAdmin(r) {
		writeError(w, http.StatusForbidden, "admin or owner role required")
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	page, err := a.Store.QueryAuditLogs(r.Context(), store.AuditQuery{
		TeamID:              currentTeamID(r),
		Action:              q.Get("action"),
		Category:            q.Get("category"),
		ResourceType:        q.Get("resource_type"),
		Query:               q.Get("q"),
		Limit:               limit,
		Offset:              offset,
		IncludeUnscopedAuth: a.isInstanceAdmin(r),
	})
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"audit_logs": page.Logs,
		"total":      page.Total,
		"limit":      page.Limit,
		"offset":     page.Offset,
	})
}

func classifyAudit(method, path, action, resourceType string) (category, summary string) {
	p := strings.ToLower(path)
	human := map[string]string{
		"applications": "application", "databases": "database", "services": "service",
		"projects": "project", "servers": "server", "environments": "environment",
		"domains": "domain", "backups": "backup", "deployments": "deployment",
		"teams": "team", "team": "team", "settings": "settings", "storages": "storage",
		"notifications": "notification settings", "keys": "SSH key",
		"destinations": "destination", "tags": "tag", "tokens": "API token",
		"mcp-tokens": "MCP token", "git-sources": "git source",
		"shared-variables": "shared variables", "environment-variables": "environment variables",
		"volumes": "volume", "tasks": "scheduled task", "webhooks": "webhook",
	}[resourceType]
	if human == "" {
		human = strings.TrimSpace(strings.ReplaceAll(resourceType, "-", " "))
	}
	// Sub-resource actions read better than "Created applications".
	sub := map[string]string{
		"domains": "domain", "backups": "backup", "backup": "backup",
		"environment-variables": "environment variables", "env": "environment variables",
		"volumes": "volume", "tasks": "scheduled task", "webhooks": "webhook",
		"tags": "tag", "start": "start", "stop": "stop", "restart": "restart",
		"restore": "restore", "import": "import", "export": "export",
	}
	verb := map[string]string{
		http.MethodPost: "Created", http.MethodPut: "Updated",
		http.MethodPatch: "Updated", http.MethodDelete: "Deleted",
	}[method]
	if verb == "" {
		verb = method
	}
	switch {
	case strings.Contains(p, "/auth/"):
		return "auth", "Authentication " + action
	case strings.HasSuffix(p, "/deploy"):
		return "deploy", "Queued a deployment"
	case strings.HasSuffix(p, "/image-upgrade"):
		return "deploy", "Queued an image upgrade or rebuild"
	case strings.HasSuffix(p, "/candidates"):
		return "resource", "Checked newer image tags"
	case strings.HasSuffix(p, "/transfer"):
		return "access", "Transferred a server to another team"
	case strings.HasSuffix(p, "/rollback"):
		return "deploy", "Rolled back a deployment"
	case strings.HasSuffix(p, "/freeze"):
		return "deploy", "Updated the deploy freeze"
	case strings.Contains(p, "/team/members") && method == http.MethodPatch:
		return "access", "Changed a member role"
	case strings.Contains(p, "/team/members") && method == http.MethodDelete:
		return "access", "Removed a team member"
	case strings.Contains(p, "/invitations"):
		return "access", "Updated a team invitation"
	case strings.Contains(p, "/settings"):
		return "settings", "Updated instance settings"
	case sub[action] != "" && action != resourceType:
		if action == "start" || action == "stop" || action == "restart" {
			return "resource", verb + " " + human + " (" + action + ")"
		}
		return "resource", verb + " " + sub[action] + " on " + human
	default:
		return "resource", strings.TrimSpace(verb + " " + human)
	}
}

func auditFromPath(method, path string) (action, resourceType, resourceID string) {
	action = method
	path = strings.TrimPrefix(path, "/api/v1")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		return action, "", ""
	}
	resourceType = parts[0]
	if len(parts) >= 2 && looksUUID(parts[1]) {
		resourceID = parts[1]
	}
	if len(parts) >= 3 && !looksUUID(parts[len(parts)-1]) {
		action = parts[len(parts)-1]
	}
	return action, resourceType, resourceID
}

func looksUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}
