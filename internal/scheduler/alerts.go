package scheduler

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/notify"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

// Alert-rule evaluation. Observations come from data Dockfin already has:
// sentinel host samples (server_metrics) for CPU/memory thresholds and the
// stored resource status for container down/unhealthy. A rule fires on the
// transition into breach, re-fires after its cooldown while still
// breaching, and sends one resolved notice on recovery.

type alertObservation struct {
	Breaching bool
	Detail    string // human-readable, no secrets
	HasData   bool   // false = no sample/status yet; never fires or resolves
}

func isDownStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "exited", "dead", "failed", "error", "crashed":
		return true
	}
	return false
}

func isUnhealthyStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	return strings.Contains(s, "unhealthy") || s == "degraded"
}

// observeAlert is the pure evaluation core (unit-tested without a DB).
func observeAlert(rule store.AlertRule, metrics []store.ServerMetricSnapshot, resources []store.ResourceStatus, now time.Time) alertObservation {
	switch rule.Kind {
	case "cpu", "memory":
		if rule.ThresholdPercent == nil {
			return alertObservation{}
		}
		threshold := *rule.ThresholdPercent
		var worst *store.ServerMetricSnapshot
		var worstPct float64
		for i := range metrics {
			m := &metrics[i]
			if rule.ServerID != nil && m.ServerID != *rule.ServerID {
				continue
			}
			// Stale sentinel data must not fire (or hold) an alert.
			if age := now.Sub(m.RecordedAt); age > 15*time.Minute || age < -5*time.Minute {
				continue
			}
			pct := m.CPUPercent
			if rule.Kind == "memory" {
				pct = m.MemoryPercent()
			}
			if worst == nil || pct > worstPct {
				worst, worstPct = m, pct
			}
		}
		if worst == nil {
			return alertObservation{}
		}
		label := "CPU"
		if rule.Kind == "memory" {
			label = "Memory"
		}
		return alertObservation{
			HasData:   true,
			Breaching: worstPct >= threshold,
			Detail:    fmt.Sprintf("%s on %s is %.1f%% (threshold %.0f%%)", label, worst.ServerName, worstPct, threshold),
		}
	case "container_down", "container_unhealthy":
		var bad []string
		seen := false
		for _, r := range resources {
			if rule.ResourceID != nil && (r.ResourceID != *rule.ResourceID || r.ResourceType != rule.ResourceType) {
				continue
			}
			seen = true
			if rule.Kind == "container_down" && isDownStatus(r.Status) {
				bad = append(bad, fmt.Sprintf("%s %s is %s", r.ResourceType, r.Name, r.Status))
			}
			if rule.Kind == "container_unhealthy" && isUnhealthyStatus(r.Status) {
				bad = append(bad, fmt.Sprintf("%s %s is %s", r.ResourceType, r.Name, r.Status))
			}
		}
		if !seen {
			return alertObservation{}
		}
		if len(bad) > 5 {
			bad = append(bad[:5], fmt.Sprintf("…and %d more", len(bad)-5))
		}
		return alertObservation{
			HasData:   true,
			Breaching: len(bad) > 0,
			Detail:    strings.Join(bad, "; "),
		}
	}
	return alertObservation{}
}

type alertAction int

const (
	alertNone alertAction = iota
	alertFire
	alertResolve
)

// nextAlertAction is the transition/cooldown state machine.
func nextAlertAction(rule store.AlertRule, obs alertObservation, now time.Time) alertAction {
	if !obs.HasData {
		return alertNone
	}
	if obs.Breaching {
		if !rule.Firing {
			return alertFire
		}
		if rule.LastFiredAt == nil {
			return alertFire
		}
		cooldown := time.Duration(rule.CooldownMinutes) * time.Minute
		if cooldown <= 0 {
			cooldown = time.Hour
		}
		if now.Sub(*rule.LastFiredAt) >= cooldown {
			return alertFire
		}
		return alertNone
	}
	if rule.Firing {
		return alertResolve
	}
	return alertNone
}

func (r *Runner) runAlertRules(ctx context.Context) {
	rules, err := r.Store.ListEnabledAlertRules(ctx)
	if err != nil {
		r.Logger.Error("list alert rules", "err", err)
		return
	}
	if len(rules) == 0 {
		return
	}
	now := time.Now().UTC()
	// Group by team so metric/status loads happen once per team.
	byTeam := map[uuid.UUID][]store.AlertRule{}
	for _, rule := range rules {
		byTeam[rule.TeamID] = append(byTeam[rule.TeamID], rule)
	}
	disp := &notify.Dispatcher{Store: r.Store}
	for teamID, teamRules := range byTeam {
		metrics, err := r.Store.LatestServerMetrics(ctx, teamID)
		if err != nil {
			r.Logger.Error("alert metrics", "team", teamID, "err", err)
			continue
		}
		resources, err := r.Store.ResourceStatuses(ctx, teamID)
		if err != nil {
			r.Logger.Error("alert resources", "team", teamID, "err", err)
			continue
		}
		for _, rule := range teamRules {
			obs := observeAlert(rule, metrics, resources, now)
			switch nextAlertAction(rule, obs, now) {
			case alertFire:
				// Claim before sending: replicas racing this tick must
				// not each deliver the same alert.
				claimed, cerr := r.Store.ClaimAlertFire(ctx, rule, now)
				if cerr != nil {
					r.Logger.Error("alert claim", "rule", rule.ID, "err", cerr)
					continue
				}
				if !claimed {
					continue
				}
				disp.SendToChannels(ctx, teamID, rule.Channels, notify.Event{
					Type:        "alert_firing",
					Title:       "Alert firing: " + rule.Name,
					Message:     obs.Detail,
					Critical:    true,
					AlertRuleID: rule.ID.String(),
				})
			case alertResolve:
				claimed, cerr := r.Store.ClaimAlertResolve(ctx, rule.ID)
				if cerr != nil {
					r.Logger.Error("alert claim", "rule", rule.ID, "err", cerr)
					continue
				}
				if !claimed {
					continue
				}
				disp.SendToChannels(ctx, teamID, rule.Channels, notify.Event{
					Type:        "alert_resolved",
					Title:       "Alert resolved: " + rule.Name,
					Message:     "The condition has cleared. " + obs.Detail,
					AlertRuleID: rule.ID.String(),
				})
			default:
				if obs.HasData {
					_ = r.Store.TouchAlertRuleEvaluated(ctx, rule.ID, rule.Firing)
				}
			}
		}
	}
}
