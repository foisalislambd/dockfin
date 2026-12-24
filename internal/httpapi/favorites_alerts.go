package httpapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// ---- Favorites ------------------------------------------------------------

func (a *API) handleListFavorites(w http.ResponseWriter, r *http.Request) {
	favs, err := a.Store.ListFavorites(r.Context(), currentUser(r).ID, currentTeamID(r))
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	// A limited member must not learn names of resources outside their
	// project grants through a star placed before the grant changed.
	out := favs[:0]
	for _, f := range favs {
		if f.ResourceType == "server" {
			if !a.unrestrictedMember(r) {
				continue
			}
		} else if err := a.requireResourceAccess(r, f.ResourceType, f.ResourceID, false, false); err != nil {
			continue
		}
		out = append(out, f)
	}
	if out == nil {
		out = []store.Favorite{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"favorites": out})
}

func (a *API) handleToggleFavorite(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ResourceType string `json:"resource_type"`
		ResourceID   string `json:"resource_id"`
		Starred      *bool  `json:"starred"` // omit to toggle
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	rid, err := uuid.Parse(body.ResourceID)
	if err != nil || !store.FavoriteResourceTypes[body.ResourceType] {
		writeError(w, http.StatusBadRequest, "resource_type and resource_id required")
		return
	}
	if body.ResourceType == "server" {
		if !a.unrestrictedMember(r) {
			mapStoreErr(w, store.ErrNotFound)
			return
		}
	} else if err := a.requireResourceAccess(r, body.ResourceType, rid, false, false); err != nil {
		mapStoreErr(w, err)
		return
	}
	starred, err := a.Store.ToggleFavorite(r.Context(), currentUser(r).ID, currentTeamID(r), body.ResourceType, rid, body.Starred)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"resource_type": body.ResourceType, "resource_id": rid, "starred": starred,
	})
}

// ---- Alert rules ----------------------------------------------------------

var alertKinds = map[string]bool{
	"cpu": true, "memory": true,
	"container_down": true, "container_unhealthy": true,
}

type alertRuleBody struct {
	Name             string   `json:"name"`
	Kind             string   `json:"kind"`
	ThresholdPercent *float64 `json:"threshold_percent"`
	ServerID         string   `json:"server_id"`
	ResourceType     string   `json:"resource_type"`
	ResourceID       string   `json:"resource_id"`
	Channels         []string `json:"channels"`
	Enabled          *bool    `json:"enabled"`
	CooldownMinutes  *int     `json:"cooldown_minutes"`
}

func (b alertRuleBody) toRule(teamID uuid.UUID) (*store.AlertRule, string) {
	rule := &store.AlertRule{
		TeamID: teamID, Name: strings.TrimSpace(b.Name),
		Kind:             strings.ToLower(strings.TrimSpace(b.Kind)),
		ThresholdPercent: b.ThresholdPercent,
		Channels:         []string{},
		Enabled:          true, CooldownMinutes: 60,
	}
	if rule.Name == "" || len(rule.Name) > 120 || strings.ContainsAny(rule.Name, "\r\n\x00") {
		return nil, "name required (max 120 characters, single line)"
	}
	if !alertKinds[rule.Kind] {
		return nil, "kind must be cpu, memory, container_down or container_unhealthy"
	}
	if rule.Kind == "cpu" || rule.Kind == "memory" {
		if b.ThresholdPercent == nil || *b.ThresholdPercent <= 0 || *b.ThresholdPercent > 100 {
			return nil, "threshold_percent must be between 1 and 100"
		}
	} else {
		rule.ThresholdPercent = nil
	}
	if b.ServerID != "" {
		id, err := uuid.Parse(b.ServerID)
		if err != nil {
			return nil, "invalid server_id"
		}
		rule.ServerID = &id
	}
	if b.ResourceID != "" {
		id, err := uuid.Parse(b.ResourceID)
		if err != nil {
			return nil, "invalid resource_id"
		}
		switch b.ResourceType {
		case "application", "database", "service":
			rule.ResourceType = b.ResourceType
			rule.ResourceID = &id
		default:
			return nil, "resource_type must be application, database or service"
		}
	}
	seen := map[string]bool{}
	for _, c := range b.Channels {
		c = strings.ToLower(strings.TrimSpace(c))
		if c == "" || seen[c] {
			continue
		}
		if !validNotificationChannel(c) {
			return nil, "unknown notification channel: " + c
		}
		seen[c] = true
		rule.Channels = append(rule.Channels, c)
	}
	if b.Enabled != nil {
		rule.Enabled = *b.Enabled
	}
	if b.CooldownMinutes != nil {
		if *b.CooldownMinutes < 1 || *b.CooldownMinutes > 10080 {
			return nil, "cooldown_minutes must be between 1 and 10080"
		}
		rule.CooldownMinutes = *b.CooldownMinutes
	}
	return rule, ""
}

func (a *API) handleListAlertRules(w http.ResponseWriter, r *http.Request) {
	if !requireTeamAdmin(w, r) {
		return
	}
	rules, err := a.Store.ListAlertRules(r.Context(), currentTeamID(r))
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"alert_rules": rules})
}

func (a *API) handleCreateAlertRule(w http.ResponseWriter, r *http.Request) {
	if !requireTeamAdmin(w, r) {
		return
	}
	var body alertRuleBody
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	rule, msg := body.toRule(currentTeamID(r))
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if existing, err := a.Store.ListAlertRules(r.Context(), currentTeamID(r)); err == nil && len(existing) >= 100 {
		writeError(w, http.StatusBadRequest, "at most 100 alert rules per team")
		return
	}
	created, err := a.Store.CreateAlertRule(r.Context(), rule)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (a *API) handleUpdateAlertRule(w http.ResponseWriter, r *http.Request) {
	if !requireTeamAdmin(w, r) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "ruleID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body alertRuleBody
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	rule, msg := body.toRule(currentTeamID(r))
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	rule.ID = id
	updated, err := a.Store.UpdateAlertRule(r.Context(), rule)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (a *API) handleDeleteAlertRule(w http.ResponseWriter, r *http.Request) {
	if !requireTeamAdmin(w, r) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "ruleID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := a.Store.DeleteAlertRule(r.Context(), currentTeamID(r), id); err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// handleListNotificationDeliveries is the delivery-history table behind
// the Notifications page (team admin, like channel config).
func (a *API) handleListNotificationDeliveries(w http.ResponseWriter, r *http.Request) {
	if !requireTeamAdmin(w, r) {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	w.Header().Set("Cache-Control", "no-store")
	rows, err := a.Store.ListNotificationDeliveries(r.Context(), currentTeamID(r), limit)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": rows})
}
