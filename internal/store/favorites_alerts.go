package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ---- Favorites ------------------------------------------------------------

var FavoriteResourceTypes = map[string]bool{
	"project": true, "environment": true, "application": true,
	"database": true, "service": true, "server": true,
}

type Favorite struct {
	ResourceType  string     `json:"resource_type"`
	ResourceID    uuid.UUID  `json:"resource_id"`
	Name          string     `json:"name"`
	Status        string     `json:"status,omitempty"`
	ProjectID     *uuid.UUID `json:"project_id,omitempty"`
	EnvironmentID *uuid.UUID `json:"environment_id,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

// ToggleFavorite stars/unstars a resource for one user in one team and
// returns the new starred state. The resource must belong to the team.
func (s *Store) ToggleFavorite(ctx context.Context, userID, teamID uuid.UUID, resourceType string, resourceID uuid.UUID, starred *bool) (bool, error) {
	if !FavoriteResourceTypes[resourceType] {
		return false, ErrNotFound
	}
	table := map[string]string{
		"project": "projects", "environment": "environments",
		"application": "applications", "database": "databases",
		"service": "services", "server": "servers",
	}[resourceType]
	if err := verifyOwned(ctx, s.Pool, table, teamID, resourceID); err != nil {
		return false, err
	}
	if starred == nil || *starred {
		// Bound per-user stars so toggle spam cannot bloat the table
		// (list already caps at 200). Re-starring an existing row is fine.
		var n int
		if err := s.Pool.QueryRow(ctx, `
			SELECT count(*) FROM user_favorites WHERE user_id=$1 AND team_id=$2
		`, userID, teamID).Scan(&n); err == nil && n >= 500 {
			var exists bool
			_ = s.Pool.QueryRow(ctx, `
				SELECT EXISTS(SELECT 1 FROM user_favorites
					WHERE user_id=$1 AND team_id=$2 AND resource_type=$3 AND resource_id=$4)
			`, userID, teamID, resourceType, resourceID).Scan(&exists)
			if !exists {
				return false, ErrConflict
			}
		}
	}
	if starred == nil {
		// Toggle: delete first; if nothing was deleted, insert.
		tag, err := s.Pool.Exec(ctx, `
			DELETE FROM user_favorites
			WHERE user_id=$1 AND team_id=$2 AND resource_type=$3 AND resource_id=$4
		`, userID, teamID, resourceType, resourceID)
		if err != nil {
			return false, err
		}
		if tag.RowsAffected() > 0 {
			return false, nil
		}
		_, err = s.Pool.Exec(ctx, `
			INSERT INTO user_favorites (user_id, team_id, resource_type, resource_id)
			VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING
		`, userID, teamID, resourceType, resourceID)
		return err == nil, err
	}
	if *starred {
		_, err := s.Pool.Exec(ctx, `
			INSERT INTO user_favorites (user_id, team_id, resource_type, resource_id)
			VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING
		`, userID, teamID, resourceType, resourceID)
		return err == nil, err
	}
	_, err := s.Pool.Exec(ctx, `
		DELETE FROM user_favorites
		WHERE user_id=$1 AND team_id=$2 AND resource_type=$3 AND resource_id=$4
	`, userID, teamID, resourceType, resourceID)
	return false, err
}

// ListFavorites resolves each star to its current name/status so the UI can
// link straight to it. Stars whose resource was deleted (or moved to
// another team) drop out of the list.
func (s *Store) ListFavorites(ctx context.Context, userID, teamID uuid.UUID) ([]Favorite, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT f.resource_type, f.resource_id, f.created_at,
		       COALESCE(p.name, e.name, a.name, d.name, sv.name, srv.name, ''),
		       COALESCE(a.status, d.status, sv.status, ''),
		       COALESCE(e.project_id, ea.project_id, ed.project_id, esv.project_id),
		       CASE WHEN f.resource_type='environment' THEN f.resource_id END,
		       a.environment_id, d.environment_id, sv.environment_id
		FROM user_favorites f
		LEFT JOIN projects p     ON f.resource_type='project'     AND p.id=f.resource_id AND p.team_id=f.team_id
		LEFT JOIN environments e ON f.resource_type='environment' AND e.id=f.resource_id AND e.team_id=f.team_id
		LEFT JOIN applications a ON f.resource_type='application' AND a.id=f.resource_id AND a.team_id=f.team_id AND a.deleted_at IS NULL
		LEFT JOIN environments ea ON ea.id=a.environment_id
		LEFT JOIN databases d    ON f.resource_type='database'    AND d.id=f.resource_id AND d.team_id=f.team_id AND d.deleted_at IS NULL
		LEFT JOIN environments ed ON ed.id=d.environment_id
		LEFT JOIN services sv    ON f.resource_type='service'     AND sv.id=f.resource_id AND sv.team_id=f.team_id AND sv.deleted_at IS NULL
		LEFT JOIN environments esv ON esv.id=sv.environment_id
		LEFT JOIN servers srv    ON f.resource_type='server'      AND srv.id=f.resource_id AND srv.team_id=f.team_id
		WHERE f.user_id=$1 AND f.team_id=$2
		ORDER BY f.created_at DESC
		LIMIT 200
	`, userID, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Favorite{}
	for rows.Next() {
		var f Favorite
		var envSelf, appEnv, dbEnv, svcEnv *uuid.UUID
		if err := rows.Scan(&f.ResourceType, &f.ResourceID, &f.CreatedAt, &f.Name, &f.Status,
			&f.ProjectID, &envSelf, &appEnv, &dbEnv, &svcEnv); err != nil {
			return nil, err
		}
		if f.Name == "" {
			continue // resource deleted / moved away
		}
		switch {
		case envSelf != nil:
			f.EnvironmentID = envSelf
		case appEnv != nil:
			f.EnvironmentID = appEnv
		case dbEnv != nil:
			f.EnvironmentID = dbEnv
		case svcEnv != nil:
			f.EnvironmentID = svcEnv
		}
		if f.ResourceType == "project" {
			id := f.ResourceID
			f.ProjectID = &id
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ---- Alert rules ----------------------------------------------------------

type AlertRule struct {
	ID               uuid.UUID  `json:"id"`
	TeamID           uuid.UUID  `json:"team_id"`
	Name             string     `json:"name"`
	Kind             string     `json:"kind"` // cpu | memory | container_down | container_unhealthy
	ThresholdPercent *float64   `json:"threshold_percent,omitempty"`
	ServerID         *uuid.UUID `json:"server_id,omitempty"`
	ResourceType     string     `json:"resource_type,omitempty"`
	ResourceID       *uuid.UUID `json:"resource_id,omitempty"`
	Channels         []string   `json:"channels"`
	Enabled          bool       `json:"enabled"`
	CooldownMinutes  int        `json:"cooldown_minutes"`
	Firing           bool       `json:"firing"`
	LastFiredAt      *time.Time `json:"last_fired_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

const alertRuleCols = `id, team_id, name, kind, threshold_percent, server_id,
	COALESCE(resource_type,''), resource_id, channels, enabled, cooldown_minutes,
	firing, last_fired_at, created_at, updated_at`

func scanAlertRule(scan func(...any) error) (*AlertRule, error) {
	var r AlertRule
	err := scan(&r.ID, &r.TeamID, &r.Name, &r.Kind, &r.ThresholdPercent, &r.ServerID,
		&r.ResourceType, &r.ResourceID, &r.Channels, &r.Enabled, &r.CooldownMinutes,
		&r.Firing, &r.LastFiredAt, &r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if r.Channels == nil {
		r.Channels = []string{}
	}
	return &r, nil
}

func (s *Store) validateAlertTarget(ctx context.Context, r *AlertRule) error {
	if r.ServerID != nil {
		if err := verifyOwned(ctx, s.Pool, "servers", r.TeamID, *r.ServerID); err != nil {
			return err
		}
	}
	if r.ResourceID != nil {
		if err := verifyResourceOwned(ctx, s.Pool, r.TeamID, r.ResourceType, *r.ResourceID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) CreateAlertRule(ctx context.Context, r *AlertRule) (*AlertRule, error) {
	if err := s.validateAlertTarget(ctx, r); err != nil {
		return nil, err
	}
	// Bound scheduler/notification fan-out per team.
	var existing int
	if err := s.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM alert_rules WHERE team_id=$1`, r.TeamID).Scan(&existing); err != nil {
		return nil, err
	}
	if existing >= 100 {
		return nil, ErrConflict
	}
	if r.Channels == nil {
		r.Channels = []string{}
	}
	var resourceType any
	if r.ResourceType != "" {
		resourceType = r.ResourceType
	}
	return scanAlertRule(s.Pool.QueryRow(ctx, `
		INSERT INTO alert_rules (team_id, name, kind, threshold_percent, server_id,
			resource_type, resource_id, channels, enabled, cooldown_minutes)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		RETURNING `+alertRuleCols,
		r.TeamID, r.Name, r.Kind, r.ThresholdPercent, r.ServerID,
		resourceType, r.ResourceID, r.Channels, r.Enabled, r.CooldownMinutes).Scan)
}

func (s *Store) UpdateAlertRule(ctx context.Context, r *AlertRule) (*AlertRule, error) {
	if err := s.validateAlertTarget(ctx, r); err != nil {
		return nil, err
	}
	if r.Channels == nil {
		r.Channels = []string{}
	}
	var resourceType any
	if r.ResourceType != "" {
		resourceType = r.ResourceType
	}
	out, err := scanAlertRule(s.Pool.QueryRow(ctx, `
		UPDATE alert_rules SET name=$3, kind=$4, threshold_percent=$5, server_id=$6,
			resource_type=$7, resource_id=$8, channels=$9, enabled=$10,
			cooldown_minutes=$11, updated_at=NOW(),
			firing=FALSE, last_fired_at=NULL
		WHERE id=$1 AND team_id=$2
		RETURNING `+alertRuleCols,
		r.ID, r.TeamID, r.Name, r.Kind, r.ThresholdPercent, r.ServerID,
		resourceType, r.ResourceID, r.Channels, r.Enabled, r.CooldownMinutes).Scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return out, err
}

func (s *Store) ListAlertRules(ctx context.Context, teamID uuid.UUID) ([]AlertRule, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT `+alertRuleCols+` FROM alert_rules WHERE team_id=$1 ORDER BY created_at
	`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AlertRule{}
	for rows.Next() {
		r, err := scanAlertRule(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// ListEnabledAlertRules is the scheduler's cross-team view.
func (s *Store) ListEnabledAlertRules(ctx context.Context) ([]AlertRule, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT `+alertRuleCols+` FROM alert_rules WHERE enabled=TRUE ORDER BY team_id, created_at
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AlertRule{}
	for rows.Next() {
		r, err := scanAlertRule(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *Store) DeleteAlertRule(ctx context.Context, teamID, id uuid.UUID) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM alert_rules WHERE id=$1 AND team_id=$2`, id, teamID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ClaimAlertFire atomically transitions a rule into firing (or re-stamps
// it after cooldown) so concurrent scheduler replicas cannot both send
// the same alert. Returns false when another replica claimed first.
func (s *Store) ClaimAlertFire(ctx context.Context, rule AlertRule, now time.Time) (bool, error) {
	cooldown := rule.CooldownMinutes
	if cooldown <= 0 {
		cooldown = 60
	}
	tag, err := s.Pool.Exec(ctx, `
		UPDATE alert_rules
		SET firing=TRUE, last_fired_at=NOW(), last_evaluated_at=NOW()
		WHERE id=$1 AND enabled=TRUE AND (
			firing=FALSE OR last_fired_at IS NULL
			OR last_fired_at <= $2::timestamptz - ($3::int * INTERVAL '1 minute'))
	`, rule.ID, now, cooldown)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ClaimAlertResolve atomically transitions firing -> resolved; only the
// replica that wins sends the resolved notice.
func (s *Store) ClaimAlertResolve(ctx context.Context, id uuid.UUID) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `
		UPDATE alert_rules SET firing=FALSE, last_evaluated_at=NOW()
		WHERE id=$1 AND firing=TRUE
	`, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// TouchAlertRuleEvaluated stamps last_evaluated_at only if the firing
// state still matches what the evaluator read, so a stale replica cannot
// resurrect a rule another replica just resolved (or vice versa).
func (s *Store) TouchAlertRuleEvaluated(ctx context.Context, id uuid.UUID, firing bool) error {
	_, err := s.Pool.Exec(ctx, `
		UPDATE alert_rules SET last_evaluated_at=NOW()
		WHERE id=$1 AND firing=$2
	`, id, firing)
	return err
}

// SetAlertRuleState records an evaluation outcome. fired=true stamps
// last_fired_at (the cooldown clock).
func (s *Store) SetAlertRuleState(ctx context.Context, id uuid.UUID, firing, fired bool) error {
	_, err := s.Pool.Exec(ctx, `
		UPDATE alert_rules
		SET firing=$2, last_evaluated_at=NOW(),
		    last_fired_at=CASE WHEN $3 THEN NOW() ELSE last_fired_at END
		WHERE id=$1
	`, id, firing, fired)
	return err
}

// ---- Alert observations ---------------------------------------------------

type ServerMetricSnapshot struct {
	ServerID         uuid.UUID
	ServerName       string
	CPUPercent       float64
	MemoryUsedBytes  int64
	MemoryTotalBytes int64
	RecordedAt       time.Time
}

func (m ServerMetricSnapshot) MemoryPercent() float64 {
	if m.MemoryTotalBytes <= 0 {
		return 0
	}
	return float64(m.MemoryUsedBytes) * 100 / float64(m.MemoryTotalBytes)
}

// LatestServerMetrics returns the newest sentinel sample per server in the
// team (servers without samples are omitted).
func (s *Store) LatestServerMetrics(ctx context.Context, teamID uuid.UUID) ([]ServerMetricSnapshot, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT srv.id, srv.name, m.cpu_percent, m.memory_used_bytes,
		       m.memory_total_bytes, m.recorded_at
		FROM servers srv
		JOIN LATERAL (
			SELECT cpu_percent, memory_used_bytes, memory_total_bytes, recorded_at
			FROM server_metrics WHERE server_id=srv.id
			ORDER BY recorded_at DESC LIMIT 1
		) m ON true
		WHERE srv.team_id=$1
	`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ServerMetricSnapshot{}
	for rows.Next() {
		var m ServerMetricSnapshot
		if err := rows.Scan(&m.ServerID, &m.ServerName, &m.CPUPercent,
			&m.MemoryUsedBytes, &m.MemoryTotalBytes, &m.RecordedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

type ResourceStatus struct {
	ResourceType string
	ResourceID   uuid.UUID
	Name         string
	Status       string
}

// ResourceStatuses lists app/database/service statuses for container
// down/unhealthy alert evaluation.
func (s *Store) ResourceStatuses(ctx context.Context, teamID uuid.UUID) ([]ResourceStatus, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT 'application', id, name, status FROM applications
			WHERE team_id=$1 AND deleted_at IS NULL
		UNION ALL
		SELECT 'database', id, name, status FROM databases
			WHERE team_id=$1 AND deleted_at IS NULL
		UNION ALL
		SELECT 'service', id, name, status FROM services
			WHERE team_id=$1 AND deleted_at IS NULL
	`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ResourceStatus{}
	for rows.Next() {
		var r ResourceStatus
		if err := rows.Scan(&r.ResourceType, &r.ResourceID, &r.Name, &r.Status); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---- Notification deliveries ----------------------------------------------

type NotificationDelivery struct {
	ID          uuid.UUID  `json:"id"`
	TeamID      uuid.UUID  `json:"team_id"`
	Channel     string     `json:"channel"`
	EventType   string     `json:"event_type"`
	Title       string     `json:"title"`
	Status      string     `json:"status"` // sent | failed
	Error       string     `json:"error,omitempty"`
	AlertRuleID *uuid.UUID `json:"alert_rule_id,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

func (s *Store) InsertNotificationDelivery(ctx context.Context, d NotificationDelivery) error {
	if s == nil || s.Pool == nil {
		return nil
	}
	// Byte-slicing could split a rune and make the INSERT fail on
	// invalid UTF-8; error text is redacted like other persisted errors.
	title := truncate(d.Title, 300)
	errText := redactTruncate(d.Error, 500)
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO notification_deliveries
			(team_id, channel, event_type, title, status, error, alert_rule_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
	`, d.TeamID, d.Channel, d.EventType, title, d.Status, errText, d.AlertRuleID)
	if err == nil {
		// Opportunistic retention: keep the newest 1000 rows per team.
		_, _ = s.Pool.Exec(ctx, `
			DELETE FROM notification_deliveries
			WHERE team_id=$1 AND id NOT IN (
				SELECT id FROM notification_deliveries
				WHERE team_id=$1 ORDER BY created_at DESC LIMIT 1000)
		`, d.TeamID)
	}
	return err
}

func (s *Store) ListNotificationDeliveries(ctx context.Context, teamID uuid.UUID, limit int) ([]NotificationDelivery, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT id, team_id, channel, event_type, title, status, error, alert_rule_id, created_at
		FROM notification_deliveries WHERE team_id=$1
		ORDER BY created_at DESC LIMIT $2
	`, teamID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []NotificationDelivery{}
	for rows.Next() {
		var d NotificationDelivery
		if err := rows.Scan(&d.ID, &d.TeamID, &d.Channel, &d.EventType, &d.Title,
			&d.Status, &d.Error, &d.AlertRuleID, &d.CreatedAt); err != nil {
			return nil, err
		}
		d.Error = strings.TrimSpace(d.Error)
		out = append(out, d)
	}
	return out, rows.Err()
}
