package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ServerOpsSettings holds Coolify-style sentinel / cleanup / edge settings.
type ServerOpsSettings struct {
	SentinelEnabled                   bool     `json:"sentinel_enabled"`
	SentinelToken                     string   `json:"sentinel_token,omitempty"`
	SentinelMetricsRefreshRateSeconds int      `json:"sentinel_metrics_refresh_rate_seconds"`
	DockerCleanupFrequency            string   `json:"docker_cleanup_frequency"`
	DockerCleanupThreshold            int      `json:"docker_cleanup_threshold"`
	ForceDockerCleanup                bool     `json:"force_docker_cleanup"`
	CloudflareTunnelToken             string   `json:"cloudflare_tunnel_token,omitempty"`
	CloudflareTunnelEnabled           bool     `json:"cloudflare_tunnel_enabled"`
	LogDrainEnabled                   bool     `json:"log_drain_enabled"`
	LogDrainType                      string   `json:"log_drain_type,omitempty"`
	LogDrainConfig                    string   `json:"log_drain_config,omitempty"`
	CACertificate                     string   `json:"ca_certificate,omitempty"`
	TerminalACLUserIDs                []string `json:"terminal_acl_user_ids"`
	TrafficAnalyticsEnabled           bool     `json:"traffic_analytics_enabled"`
	TrafficSampleThreshold            int      `json:"traffic_sample_threshold"`
	TrafficRetentionDays              int      `json:"traffic_retention_days"`
	TrafficIPMode                     string   `json:"traffic_ip_mode"`
	DiskUsageNotificationThreshold    int      `json:"disk_usage_notification_threshold"`
	ProxyCatchallEnabled              bool     `json:"proxy_catchall_enabled"`
	ProxyCatchallURL                  string   `json:"proxy_catchall_url"`
	ProxyCatchallPermanent            bool     `json:"proxy_catchall_permanent"`
}

// storedSecretPrefix marks server_settings secret columns encrypted at
// rest. Legacy rows without the prefix are plaintext and still readable;
// they are re-encrypted on the next SetServerOpsSettings.
const storedSecretPrefix = "enc:v1:"

// serverSecretAAD binds a server_settings secret to its server + column,
// so a ciphertext cannot be swapped between servers or fields.
func serverSecretAAD(serverID uuid.UUID, field string) string {
	return "server-secret:" + serverID.String() + ":" + field
}

func (s *Store) encryptStoredSecret(serverID uuid.UUID, field, plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	enc, err := s.encryptStringAAD(plain, serverSecretAAD(serverID, field))
	if err != nil {
		return "", err
	}
	return storedSecretPrefix + enc, nil
}

// DecryptStoredServerToken decrypts a raw server_settings secret column
// value (sentinel_token, cloudflare_tunnel_token, log_drain_config).
// Legacy plaintext values pass through; a prefixed value that fails to
// decrypt is an error (fail closed, never compare against ciphertext).
func (s *Store) DecryptStoredServerToken(stored string) (string, error) {
	if !strings.HasPrefix(stored, storedSecretPrefix) {
		return stored, nil
	}
	return s.decryptString(strings.TrimPrefix(stored, storedSecretPrefix))
}

// DecryptStoredServerSecret is DecryptStoredServerToken bound to the
// server + column the value was read from. Pre-AAD rows still open via
// the transitional empty-AAD fallback in decryptStringAAD.
func (s *Store) DecryptStoredServerSecret(serverID uuid.UUID, field, stored string) (string, error) {
	if !strings.HasPrefix(stored, storedSecretPrefix) {
		return stored, nil
	}
	return s.decryptStringAAD(strings.TrimPrefix(stored, storedSecretPrefix), serverSecretAAD(serverID, field))
}

type DockerCleanupExecution struct {
	ID         uuid.UUID  `json:"id"`
	TeamID     uuid.UUID  `json:"team_id"`
	ServerID   uuid.UUID  `json:"server_id"`
	Status     string     `json:"status"`
	Message    string     `json:"message"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

type ServerProxyConfiguration struct {
	ID        uuid.UUID `json:"id"`
	TeamID    uuid.UUID `json:"team_id"`
	ServerID  uuid.UUID `json:"server_id"`
	Name      string    `json:"name"`
	Value     string    `json:"value"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (s *Store) GetServerOpsSettings(ctx context.Context, teamID, serverID uuid.UUID) (*ServerOpsSettings, error) {
	if _, err := s.GetServer(ctx, teamID, serverID); err != nil {
		return nil, err
	}
	var out ServerOpsSettings
	var acl json.RawMessage
	err := s.Pool.QueryRow(ctx, `
		SELECT COALESCE(sentinel_enabled,false), COALESCE(sentinel_token,''),
		       COALESCE(sentinel_metrics_refresh_rate_seconds, 30),
		       COALESCE(NULLIF(docker_cleanup_frequency,''),'0 0 * * *'),
		       COALESCE(docker_cleanup_threshold, 80),
		       COALESCE(force_docker_cleanup, false),
		       COALESCE(cloudflare_tunnel_token,''),
		       COALESCE(cloudflare_tunnel_enabled, false),
		       COALESCE(log_drain_enabled, false),
		       COALESCE(log_drain_type,''),
		       COALESCE(log_drain_config,''),
		       COALESCE(ca_certificate,''),
		       COALESCE(terminal_acl_user_ids, '[]'::jsonb),
		       COALESCE(traffic_analytics_enabled, false),
		       COALESCE(traffic_sample_threshold, 0),
		       COALESCE(traffic_retention_days, 7),
		       COALESCE(NULLIF(traffic_ip_mode,''), 'anonymized'),
		       COALESCE(disk_usage_notification_threshold, 80),
		       COALESCE(proxy_catchall_enabled, false),
		       COALESCE(proxy_catchall_url, ''),
		       COALESCE(proxy_catchall_permanent, false)
		FROM server_settings WHERE server_id=$1
	`, serverID).Scan(
		&out.SentinelEnabled, &out.SentinelToken, &out.SentinelMetricsRefreshRateSeconds,
		&out.DockerCleanupFrequency, &out.DockerCleanupThreshold, &out.ForceDockerCleanup,
		&out.CloudflareTunnelToken, &out.CloudflareTunnelEnabled,
		&out.LogDrainEnabled, &out.LogDrainType, &out.LogDrainConfig,
		&out.CACertificate, &acl,
		&out.TrafficAnalyticsEnabled, &out.TrafficSampleThreshold, &out.TrafficRetentionDays, &out.TrafficIPMode,
		&out.DiskUsageNotificationThreshold, &out.ProxyCatchallEnabled, &out.ProxyCatchallURL, &out.ProxyCatchallPermanent,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return &ServerOpsSettings{
			DockerCleanupFrequency:            "0 0 * * *",
			DockerCleanupThreshold:            80,
			SentinelMetricsRefreshRateSeconds: 30,
			TerminalACLUserIDs:                []string{},
			TrafficRetentionDays:              7,
			TrafficIPMode:                     "anonymized",
			DiskUsageNotificationThreshold:    80,
		}, nil
	}
	if err != nil {
		return nil, err
	}
	for _, field := range []struct {
		name string
		dst  *string
	}{
		{"sentinel_token", &out.SentinelToken},
		{"cloudflare_tunnel_token", &out.CloudflareTunnelToken},
		{"log_drain_config", &out.LogDrainConfig},
	} {
		plain, err := s.DecryptStoredServerSecret(serverID, field.name, *field.dst)
		if err != nil {
			return nil, err
		}
		*field.dst = plain
	}
	_ = json.Unmarshal(acl, &out.TerminalACLUserIDs)
	if out.TerminalACLUserIDs == nil {
		out.TerminalACLUserIDs = []string{}
	}
	if out.TrafficRetentionDays <= 0 {
		out.TrafficRetentionDays = 7
	}
	if out.TrafficIPMode == "" {
		out.TrafficIPMode = "anonymized"
	}
	if out.DiskUsageNotificationThreshold <= 0 {
		out.DiskUsageNotificationThreshold = 80
	}
	return &out, nil
}

func (s *Store) SetServerOpsSettings(ctx context.Context, teamID, serverID uuid.UUID, in ServerOpsSettings) error {
	if _, err := s.GetServer(ctx, teamID, serverID); err != nil {
		return err
	}
	freq := strings.TrimSpace(in.DockerCleanupFrequency)
	if freq == "" {
		freq = "0 0 * * *"
	}
	refresh := in.SentinelMetricsRefreshRateSeconds
	if refresh <= 0 {
		refresh = 30
	}
	thresh := in.DockerCleanupThreshold
	if thresh <= 0 {
		thresh = 80
	}
	acl, _ := json.Marshal(in.TerminalACLUserIDs)
	if len(in.TerminalACLUserIDs) == 0 {
		acl = []byte("[]")
	}
	retention := in.TrafficRetentionDays
	if retention <= 0 {
		retention = 7
	}
	mode := in.TrafficIPMode
	if mode == "" {
		mode = "anonymized"
	}
	threshold := in.TrafficSampleThreshold
	if threshold < 0 {
		threshold = 0
	}
	diskNotify := in.DiskUsageNotificationThreshold
	if diskNotify <= 0 || diskNotify > 100 {
		diskNotify = 80
	}
	if refresh > 3600 {
		refresh = 3600
	}
	if thresh > 100 {
		thresh = 100
	}
	if retention > 365 {
		retention = 365
	}
	if mode != "full" && mode != "anonymized" && mode != "off" {
		mode = "anonymized"
	}
	// Terminal ACL may only name current team members.
	if len(in.TerminalACLUserIDs) > 0 {
		ids := in.TerminalACLUserIDs
		if len(ids) > 100 {
			ids = ids[:100]
		}
		rows, err := s.Pool.Query(ctx, `
			SELECT user_id::text FROM team_members
			WHERE team_id=$1 AND user_id::text = ANY($2::text[])
		`, teamID, ids)
		if err != nil {
			return err
		}
		allowed := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			allowed = append(allowed, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		acl, _ = json.Marshal(allowed)
	}
	sentinelEnc, err := s.encryptStoredSecret(serverID, "sentinel_token", in.SentinelToken)
	if err != nil {
		return err
	}
	cloudflareEnc, err := s.encryptStoredSecret(serverID, "cloudflare_tunnel_token", in.CloudflareTunnelToken)
	if err != nil {
		return err
	}
	logDrainEnc, err := s.encryptStoredSecret(serverID, "log_drain_config", in.LogDrainConfig)
	if err != nil {
		return err
	}
	tag, err := s.Pool.Exec(ctx, `
		UPDATE server_settings SET
			sentinel_enabled=$2,
			sentinel_token=$3,
			sentinel_metrics_refresh_rate_seconds=$4,
			docker_cleanup_frequency=$5,
			docker_cleanup_threshold=$6,
			force_docker_cleanup=$7,
			cloudflare_tunnel_token=$8,
			cloudflare_tunnel_enabled=$9,
			log_drain_enabled=$10,
			log_drain_type=$11,
			log_drain_config=$12,
			ca_certificate=$13,
			terminal_acl_user_ids=$14,
			traffic_analytics_enabled=$15,
			traffic_sample_threshold=$16,
			traffic_retention_days=$17,
			traffic_ip_mode=$18,
			disk_usage_notification_threshold=$19,
			proxy_catchall_enabled=$20,
			proxy_catchall_url=$21,
			proxy_catchall_permanent=$22,
			updated_at=NOW()
		WHERE server_id=$1
	`, serverID, in.SentinelEnabled, sentinelEnc, refresh, freq, thresh, in.ForceDockerCleanup,
		cloudflareEnc, in.CloudflareTunnelEnabled,
		in.LogDrainEnabled, in.LogDrainType, logDrainEnc,
		in.CACertificate, acl,
		in.TrafficAnalyticsEnabled, threshold, retention, mode,
		diskNotify, in.ProxyCatchallEnabled, strings.TrimSpace(in.ProxyCatchallURL), in.ProxyCatchallPermanent)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) CreateDockerCleanupExecution(ctx context.Context, teamID, serverID uuid.UUID) (*DockerCleanupExecution, error) {
	if err := verifyOwned(ctx, s.Pool, "servers", teamID, serverID); err != nil {
		return nil, err
	}
	var e DockerCleanupExecution
	err := s.Pool.QueryRow(ctx, `
		INSERT INTO docker_cleanup_executions (team_id, server_id, status)
		VALUES ($1,$2,'running')
		RETURNING id, team_id, server_id, status, message, started_at, finished_at, created_at
	`, teamID, serverID).Scan(
		&e.ID, &e.TeamID, &e.ServerID, &e.Status, &e.Message, &e.StartedAt, &e.FinishedAt, &e.CreatedAt,
	)
	return &e, err
}

func (s *Store) FinishDockerCleanupExecution(ctx context.Context, id uuid.UUID, status, message string) error {
	if status != "finished" && status != "failed" {
		status = "failed"
	}
	_, err := s.Pool.Exec(ctx, `
		UPDATE docker_cleanup_executions
		SET status=$2, message=$3, finished_at=NOW()
		WHERE id=$1 AND status='running' 
	`, id, status, redactTruncate(message, 4000))
	return err
}

func (s *Store) ListDockerCleanupExecutions(ctx context.Context, teamID, serverID uuid.UUID, limit int) ([]DockerCleanupExecution, error) {
	limit = clampListLimit(limit, 50, 200)
	rows, err := s.Pool.Query(ctx, `
		SELECT id, team_id, server_id, status, message, started_at, finished_at, created_at
		FROM docker_cleanup_executions
		WHERE team_id=$1 AND server_id=$2
		ORDER BY started_at DESC
		LIMIT $3
	`, teamID, serverID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DockerCleanupExecution
	for rows.Next() {
		var e DockerCleanupExecution
		if err := rows.Scan(&e.ID, &e.TeamID, &e.ServerID, &e.Status, &e.Message, &e.StartedAt, &e.FinishedAt, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListDockerCleanupExecutionsForTeam returns recent docker cleanup executions across all servers
// for a team, optionally filtered by status (e.g. "failed"). Used by the Settings > Scheduled
// Jobs "recent issues" view.
func (s *Store) ListDockerCleanupExecutionsForTeam(ctx context.Context, teamID uuid.UUID, status string, limit int) ([]DockerCleanupExecution, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `
		SELECT id, team_id, server_id, status, message, started_at, finished_at, created_at
		FROM docker_cleanup_executions
		WHERE team_id = $1`
	args := []any{teamID}
	if status != "" {
		args = append(args, status)
		q += fmt.Sprintf(" AND status = $%d", len(args))
	}
	args = append(args, limit)
	q += fmt.Sprintf(" ORDER BY started_at DESC LIMIT $%d", len(args))
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DockerCleanupExecution
	for rows.Next() {
		var e DockerCleanupExecution
		if err := rows.Scan(&e.ID, &e.TeamID, &e.ServerID, &e.Status, &e.Message, &e.StartedAt, &e.FinishedAt, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if out == nil {
		out = []DockerCleanupExecution{}
	}
	return out, rows.Err()
}

// ListServersForDockerCleanup returns servers whose cleanup cron matches the current minute.
func (s *Store) ListServersForDockerCleanup(ctx context.Context) ([]struct {
	TeamID    uuid.UUID
	ServerID  uuid.UUID
	Frequency string
	Force     bool
}, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT s.team_id, s.id, COALESCE(NULLIF(ss.docker_cleanup_frequency,''),'0 0 * * *'),
		       COALESCE(ss.force_docker_cleanup, false)
		FROM servers s
		JOIN server_settings ss ON ss.server_id = s.id
		WHERE s.is_usable = TRUE
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []struct {
		TeamID    uuid.UUID
		ServerID  uuid.UUID
		Frequency string
		Force     bool
	}
	for rows.Next() {
		var row struct {
			TeamID    uuid.UUID
			ServerID  uuid.UUID
			Frequency string
			Force     bool
		}
		if err := rows.Scan(&row.TeamID, &row.ServerID, &row.Frequency, &row.Force); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (s *Store) ListServerProxyConfigurations(ctx context.Context, teamID, serverID uuid.UUID) ([]ServerProxyConfiguration, error) {
	if _, err := s.GetServer(ctx, teamID, serverID); err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT id, team_id, server_id, name, value, created_at, updated_at
		FROM server_proxy_configurations
		WHERE team_id=$1 AND server_id=$2
		ORDER BY name
	`, teamID, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ServerProxyConfiguration
	for rows.Next() {
		var c ServerProxyConfiguration
		if err := rows.Scan(&c.ID, &c.TeamID, &c.ServerID, &c.Name, &c.Value, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) UpsertServerProxyConfiguration(ctx context.Context, teamID, serverID uuid.UUID, name, value string) (*ServerProxyConfiguration, error) {
	if _, err := s.GetServer(ctx, teamID, serverID); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("name required")
	}
	if len(value) > 64<<10 {
		return nil, errors.New("proxy configuration too large (max 64 KiB)")
	}
	var c ServerProxyConfiguration
	err := s.Pool.QueryRow(ctx, `
		INSERT INTO server_proxy_configurations (team_id, server_id, name, value)
		VALUES ($1,$2,$3,$4)
		ON CONFLICT (server_id, name) DO UPDATE
		SET value=EXCLUDED.value, updated_at=NOW()
		WHERE server_proxy_configurations.team_id = EXCLUDED.team_id
		RETURNING id, team_id, server_id, name, value, created_at, updated_at
	`, teamID, serverID, name, value).Scan(
		&c.ID, &c.TeamID, &c.ServerID, &c.Name, &c.Value, &c.CreatedAt, &c.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &c, err
}

func (s *Store) DeleteServerProxyConfiguration(ctx context.Context, teamID, serverID, id uuid.UUID) error {
	tag, err := s.Pool.Exec(ctx, `
		DELETE FROM server_proxy_configurations WHERE id=$1 AND team_id=$2 AND server_id=$3
	`, id, teamID, serverID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
