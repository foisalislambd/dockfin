package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/envvars"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type EnvVar struct {
	ID            uuid.UUID `json:"id"`
	TeamID        uuid.UUID `json:"team_id"`
	ResourceType  string    `json:"resource_type"`
	ResourceID    uuid.UUID `json:"resource_id"`
	Key           string    `json:"key"`
	Value         string    `json:"value,omitempty"`
	HasValue      bool      `json:"has_value"`
	IsPreview     bool      `json:"is_preview"`
	IsRuntime     bool      `json:"is_runtime"`
	IsBuildtime   bool      `json:"is_buildtime"`
	IsLiteral     bool      `json:"is_literal"`
	IsMultiline   bool      `json:"is_multiline"`
	IsLocked      bool      `json:"is_locked"` // persisted as is_shown_once (Coolify lock)
	IsBuildSecret bool      `json:"is_build_secret"`
	Comment       string    `json:"comment"`
	CreatedAt     time.Time `json:"created_at"`
}

type SharedEnvVar struct {
	ID        uuid.UUID  `json:"id"`
	TeamID    uuid.UUID  `json:"team_id"`
	ScopeType string     `json:"scope_type"`
	ScopeID   *uuid.UUID `json:"scope_id"`
	Key       string     `json:"key"`
	Value     string     `json:"value,omitempty"`
	HasValue  bool       `json:"has_value"`
	IsLiteral bool       `json:"is_literal"`
	CreatedAt time.Time  `json:"created_at"`
}

// envVarAAD binds an environment variable ciphertext to its resource,
// key, and preview/production slot so rows cannot be swapped. Team is
// deliberately excluded: team transfer moves rows to another team with
// the resource identity unchanged (transfer_move.go).
// sharedEnvAAD binds a shared var to scope type + key. Scope id/team are
// excluded because transfer copies ciphertexts to a new scope/team
// (transfer_move.go); cross-key and cross-scope-type swaps still fail.
func sharedEnvAAD(scopeType, key string) string {
	return "shared-env:" + scopeType + ":" + key
}

// webhookSecretAAD binds an app/service webhook secret to its resource.
func webhookSecretAAD(kind string, id uuid.UUID) string {
	return "webhook-secret:" + kind + ":" + id.String()
}

func envVarAAD(resourceType string, resourceID uuid.UUID, key string, isPreview bool) string {
	slot := "production"
	if isPreview {
		slot = "preview"
	}
	return "envvar:" + resourceType + ":" + resourceID.String() + ":" + slot + ":" + key
}

func (s *Store) ListEnvVars(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID, reveal bool) ([]EnvVar, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT id, team_id, resource_type, resource_id, key, value_enc, is_preview, is_runtime, is_buildtime, is_literal, is_multiline, is_shown_once,
			COALESCE(is_build_secret, FALSE), comment, created_at
		FROM environment_variables
		WHERE team_id=$1 AND resource_type=$2 AND resource_id=$3
		ORDER BY sort_order, key
	`, teamID, resourceType, resourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EnvVar
	for rows.Next() {
		var v EnvVar
		var enc string
		if err := rows.Scan(&v.ID, &v.TeamID, &v.ResourceType, &v.ResourceID, &v.Key, &enc,
			&v.IsPreview, &v.IsRuntime, &v.IsBuildtime, &v.IsLiteral, &v.IsMultiline, &v.IsLocked, &v.IsBuildSecret, &v.Comment, &v.CreatedAt); err != nil {
			return nil, err
		}
		plain, err := s.decryptStringAAD(enc, envVarAAD(v.ResourceType, v.ResourceID, v.Key, v.IsPreview))
		if err != nil {
			return nil, err
		}
		v.HasValue = strings.TrimSpace(plain) != ""
		if reveal {
			v.Value = plain
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetEnvVar returns one variable with its decrypted value. Callers must
// authorize (manage access) and must not echo locked values.
func (s *Store) GetEnvVar(ctx context.Context, teamID, id uuid.UUID) (*EnvVar, error) {
	var v EnvVar
	var enc string
	err := s.Pool.QueryRow(ctx, `
		SELECT id, team_id, resource_type, resource_id, key, value_enc, is_preview, is_runtime, is_buildtime, is_literal, is_multiline, is_shown_once,
			COALESCE(is_build_secret, FALSE), comment, created_at
		FROM environment_variables WHERE team_id=$1 AND id=$2
	`, teamID, id).Scan(&v.ID, &v.TeamID, &v.ResourceType, &v.ResourceID, &v.Key, &enc,
		&v.IsPreview, &v.IsRuntime, &v.IsBuildtime, &v.IsLiteral, &v.IsMultiline, &v.IsLocked, &v.IsBuildSecret, &v.Comment, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	plain, err := s.decryptStringAAD(enc, envVarAAD(v.ResourceType, v.ResourceID, v.Key, v.IsPreview))
	if err != nil {
		return nil, err
	}
	v.Value = plain
	v.HasValue = strings.TrimSpace(plain) != ""
	return &v, nil
}

type UpsertEnvVarInput struct {
	Key           string
	Value         string
	Runtime       bool
	Buildtime     bool
	Literal       bool
	Multiline     bool
	Locked        bool
	IsPreview     bool
	IsBuildSecret bool
	Comment       string
	KeepValue     bool // when true, do not overwrite value_enc on conflict
	PreserveFlags bool // system sync: keep existing runtime/buildtime/literal/comment on conflict
	BypassLock    bool // system sync may update even when locked (e.g. SERVICE_URL_*)
}

// ErrEnvLocked is returned when updating a locked environment variable.
var ErrEnvLocked = errors.New("environment variable is locked")

func (s *Store) UpsertEnvVar(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID, in UpsertEnvVarInput) (*EnvVar, error) {
	// The resource must belong to this team; otherwise a caller could plant
	// variables on (or block keys of) another team's resource.
	if err := verifyResourceOwned(ctx, s.Pool, teamID, resourceType, resourceID); err != nil {
		return nil, err
	}
	var locked bool
	err := s.Pool.QueryRow(ctx, `
		SELECT is_shown_once FROM environment_variables
		WHERE team_id=$1 AND resource_type=$2 AND resource_id=$3 AND key=$4 AND is_preview=$5
	`, teamID, resourceType, resourceID, in.Key, in.IsPreview).Scan(&locked)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	// Locked vars cannot be edited (Coolify). KeepValue / BypassLock allow controlled system sync.
	if err == nil && locked && !in.KeepValue && !in.BypassLock {
		return nil, ErrEnvLocked
	}

	enc, err := s.encryptStringAAD(in.Value, envVarAAD(resourceType, resourceID, in.Key, in.IsPreview))
	if err != nil {
		return nil, err
	}
	// When bypassing lock for URL sync, treat row as unlocked for SET expressions.
	bypass := in.BypassLock
	var v EnvVar
	var encOut string
	err = s.Pool.QueryRow(ctx, `
		INSERT INTO environment_variables (team_id, resource_type, resource_id, key, value_enc, is_preview, is_runtime, is_buildtime, is_literal, is_multiline, is_shown_once, is_build_secret, comment)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (resource_type, resource_id, key, is_preview) DO UPDATE
		SET value_enc=CASE
		      WHEN $14 THEN environment_variables.value_enc
		      WHEN environment_variables.is_shown_once AND NOT $15 THEN environment_variables.value_enc
		      ELSE EXCLUDED.value_enc
		    END,
		    is_runtime=CASE WHEN $16 OR (environment_variables.is_shown_once AND NOT $15) THEN environment_variables.is_runtime ELSE EXCLUDED.is_runtime END,
		    is_buildtime=CASE WHEN $16 OR (environment_variables.is_shown_once AND NOT $15) THEN environment_variables.is_buildtime ELSE EXCLUDED.is_buildtime END,
		    is_literal=CASE WHEN $16 OR (environment_variables.is_shown_once AND NOT $15) THEN environment_variables.is_literal ELSE EXCLUDED.is_literal END,
		    is_multiline=CASE WHEN $16 OR (environment_variables.is_shown_once AND NOT $15) THEN environment_variables.is_multiline ELSE EXCLUDED.is_multiline END,
		    is_build_secret=CASE WHEN $16 OR (environment_variables.is_shown_once AND NOT $15) THEN environment_variables.is_build_secret ELSE EXCLUDED.is_build_secret END,
		    comment=CASE WHEN $16 OR (environment_variables.is_shown_once AND NOT $15) THEN environment_variables.comment ELSE EXCLUDED.comment END,
		    updated_at=NOW()
		WHERE environment_variables.team_id = EXCLUDED.team_id
		RETURNING id, team_id, resource_type, resource_id, key, value_enc, is_preview, is_runtime, is_buildtime, is_literal, is_multiline, is_shown_once, COALESCE(is_build_secret, FALSE), comment, created_at
	`, teamID, resourceType, resourceID, in.Key, enc, in.IsPreview, in.Runtime, in.Buildtime, in.Literal, in.Multiline, in.Locked, in.IsBuildSecret, in.Comment, in.KeepValue, bypass, in.PreserveFlags).Scan(
		&v.ID, &v.TeamID, &v.ResourceType, &v.ResourceID, &v.Key, &encOut, &v.IsPreview, &v.IsRuntime, &v.IsBuildtime, &v.IsLiteral, &v.IsMultiline, &v.IsLocked, &v.IsBuildSecret, &v.Comment, &v.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		// Conflict row belongs to another team.
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	plain, derr := s.decryptStringAAD(encOut, envVarAAD(v.ResourceType, v.ResourceID, v.Key, v.IsPreview))
	if derr != nil {
		return nil, derr
	}
	v.Value = plain
	v.HasValue = strings.TrimSpace(plain) != ""
	return &v, nil
}

func (s *Store) EnvVarTarget(ctx context.Context, teamID, id uuid.UUID) (string, uuid.UUID, error) {
	var typ string
	var rid uuid.UUID
	err := s.Pool.QueryRow(ctx, `SELECT resource_type, resource_id FROM environment_variables WHERE team_id=$1 AND id=$2`, teamID, id).Scan(&typ, &rid)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", uuid.Nil, ErrNotFound
	}
	return typ, rid, err
}

func (s *Store) SetEnvVarLocked(ctx context.Context, teamID, id uuid.UUID, locked bool) (*EnvVar, error) {
	var v EnvVar
	var enc string
	err := s.Pool.QueryRow(ctx, `
		UPDATE environment_variables
		SET is_shown_once=$3, updated_at=NOW()
		WHERE id=$1 AND team_id=$2
		RETURNING id, team_id, resource_type, resource_id, key, value_enc, is_preview, is_runtime, is_buildtime, is_literal, is_multiline, is_shown_once, COALESCE(is_build_secret, FALSE), comment, created_at
	`, id, teamID, locked).Scan(
		&v.ID, &v.TeamID, &v.ResourceType, &v.ResourceID, &v.Key, &enc, &v.IsPreview, &v.IsRuntime, &v.IsBuildtime, &v.IsLiteral, &v.IsMultiline, &v.IsLocked, &v.IsBuildSecret, &v.Comment, &v.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	plain, derr := s.decryptStringAAD(enc, envVarAAD(v.ResourceType, v.ResourceID, v.Key, v.IsPreview))
	if derr != nil {
		return nil, derr
	}
	v.Value = plain
	v.HasValue = strings.TrimSpace(plain) != ""
	return &v, nil
}

func (s *Store) DeleteEnvVar(ctx context.Context, teamID, id uuid.UUID) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM environment_variables WHERE id=$1 AND team_id=$2`, id, teamID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ResolvedEnvMap(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID, projectID, envID, serverID *uuid.UUID) (map[string]string, error) {
	return s.resolvedEnvMap(ctx, teamID, resourceType, resourceID, projectID, envID, serverID, false, false)
}

// ResolvedEnvMapPreview merges production + preview overrides (preview wins).
func (s *Store) ResolvedEnvMapPreview(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID, projectID, envID, serverID *uuid.UUID) (map[string]string, error) {
	return s.resolvedEnvMap(ctx, teamID, resourceType, resourceID, projectID, envID, serverID, true, false)
}

// ResolvedEnvMapPreviewOnly returns only is_preview variables, with no
// shared-scope or vault expansion. Public (fork) PR previews run
// untrusted code: production secrets must never reach them.
func (s *Store) ResolvedEnvMapPreviewOnly(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID) (map[string]string, error) {
	return s.resolvedEnvMap(ctx, teamID, resourceType, resourceID, nil, nil, nil, true, true)
}

func (s *Store) resolvedEnvMap(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID, projectID, envID, serverID *uuid.UUID, forPreview, previewOnly bool) (map[string]string, error) {
	vars, err := s.ListEnvVars(ctx, teamID, resourceType, resourceID, true)
	if err != nil {
		return nil, err
	}
	scopes, err := s.sharedScopes(ctx, teamID, projectID, envID, serverID)
	if err != nil {
		return nil, err
	}

	out := map[string]string{}
	literal := map[string]bool{}
	apply := func(previewOnly bool) {
		for _, v := range vars {
			if v.IsPreview != previewOnly {
				continue
			}
			if !v.IsRuntime {
				continue
			}
			if v.IsLiteral {
				out[v.Key] = v.Value
				literal[v.Key] = true
				continue
			}
			literal[v.Key] = false
			out[v.Key] = envvars.Resolve(v.Value, scopes)
		}
	}
	if previewOnly {
		// No shared-scope resolution either: a preview var referencing
		// {{team.SECRET}} must not pull production secrets into an
		// untrusted fork preview. Re-resolve without scopes.
		out = map[string]string{}
		for _, v := range vars {
			if v.IsPreview && v.IsRuntime {
				out[v.Key] = v.Value
			}
		}
		return out, nil
	}
	apply(false)
	if forPreview {
		apply(true)
	}
	if err := s.ApplyRemoteSecrets(ctx, teamID, resourceType, resourceID, out, literal); err != nil {
		return nil, err
	}
	return out, nil
}

// ApplySharedRefs replaces {{team.KEY}} / {{project.KEY}} / {{environment.KEY}} / {{server.KEY}}.
// Literal keys are left unchanged. A shared value may itself be {{vault.KEY}}; callers
// resolve remote secrets after this so that reference is expanded once.
func (s *Store) ApplySharedRefs(ctx context.Context, teamID uuid.UUID, projectID, envID, serverID *uuid.UUID, values map[string]string, literal map[string]bool) {
	// Best-effort wrapper kept for existing callers; new code should use
	// ApplySharedRefsErr so a failed scope load fails the deploy instead of
	// shipping unresolved {{team.*}} placeholders.
	_ = s.ApplySharedRefsErr(ctx, teamID, projectID, envID, serverID, values, literal)
}

// ApplySharedRefsErr is ApplySharedRefs with error propagation.
func (s *Store) ApplySharedRefsErr(ctx context.Context, teamID uuid.UUID, projectID, envID, serverID *uuid.UUID, values map[string]string, literal map[string]bool) error {
	scopes, err := s.sharedScopes(ctx, teamID, projectID, envID, serverID)
	if err != nil {
		return err
	}
	for key, value := range values {
		if literal[key] {
			continue
		}
		values[key] = envvars.Resolve(value, scopes)
	}
	return nil
}

func (s *Store) sharedScopes(ctx context.Context, teamID uuid.UUID, projectID, envID, serverID *uuid.UUID) (map[string]map[string]string, error) {
	scopes := map[string]map[string]string{
		"team":        {},
		"project":     {},
		"environment": {},
		"server":      {},
	}
	load := func(scopeType string, scopeID *uuid.UUID) error {
		if s.Pool == nil {
			return errors.New("store: pool not configured")
		}
		q := `SELECT key, value_enc FROM shared_environment_variables WHERE team_id=$1 AND scope_type=$2`
		args := []any{teamID, scopeType}
		if scopeID == nil {
			q += ` AND scope_id IS NULL`
		} else {
			q += ` AND scope_id=$3`
			args = append(args, *scopeID)
		}
		rows, err := s.Pool.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key, enc string
			if err := rows.Scan(&key, &enc); err != nil {
				return err
			}
			plain, err := s.decryptStringAAD(enc, sharedEnvAAD(scopeType, key))
			if err != nil {
				return err
			}
			scopes[scopeType][key] = plain
		}
		return rows.Err()
	}
	if err := load("team", nil); err != nil {
		return nil, err
	}
	if projectID != nil {
		if err := load("project", projectID); err != nil {
			return nil, err
		}
	}
	if envID != nil {
		if err := load("environment", envID); err != nil {
			return nil, err
		}
	}
	if serverID != nil {
		if err := load("server", serverID); err != nil {
			return nil, err
		}
	}
	return scopes, nil
}

// ApplyRemoteSecrets replaces {{vault.KEY}} in values. Literal keys are left unchanged.
// Nothing is fetched when no reference is present. Missing keys fail the caller
// so a placeholder is never written into a container.
func (s *Store) ApplyRemoteSecrets(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID, values map[string]string, literal map[string]bool) error {
	needs := false
	for key, value := range values {
		if literal[key] || !envvars.ContainsVaultRef(value) {
			continue
		}
		needs = true
		break
	}
	if !needs {
		return nil
	}
	if s.ResolveRemoteSecrets == nil {
		return fmt.Errorf("environment references {{vault.*}} but secret resolution is not configured")
	}
	secrets, err := s.ResolveRemoteSecrets(ctx, teamID, resourceType, resourceID)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("environment references {{vault.*}} but no secret manager is linked")
	}
	if err != nil {
		return err
	}
	var missing []string
	for key, value := range values {
		if literal[key] {
			continue
		}
		for _, name := range envvars.MissingVaultKeys(value, secrets) {
			missing = append(missing, key+"→"+name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("remote secret keys not found: %s", strings.Join(missing, ", "))
	}
	for key, value := range values {
		if literal[key] || !envvars.ContainsVaultRef(value) {
			continue
		}
		values[key] = envvars.SubstituteVault(value, secrets)
	}
	return nil
}

func (s *Store) UpsertSharedEnv(ctx context.Context, teamID uuid.UUID, scopeType string, scopeID *uuid.UUID, key, value string, literal bool) (*SharedEnvVar, error) {
	// Scope target must belong to this team (a foreign project/environment/
	// server scope would inject values into another team's deploys).
	switch scopeType {
	case "team":
		scopeID = nil
	case "project", "environment", "server":
		if scopeID == nil {
			return nil, ErrNotFound
		}
		table := map[string]string{"project": "projects", "environment": "environments", "server": "servers"}[scopeType]
		if err := verifyOwned(ctx, s.Pool, table, teamID, *scopeID); err != nil {
			return nil, err
		}
	default:
		return nil, ErrNotFound
	}
	enc, err := s.encryptStringAAD(value, sharedEnvAAD(scopeType, key))
	if err != nil {
		return nil, err
	}
	var v SharedEnvVar
	// Unique index uses COALESCE(scope_id, zero-uuid). Prefer update-then-insert for reliable upsert.
	err = s.Pool.QueryRow(ctx, `
		UPDATE shared_environment_variables
		SET value_enc=$5, is_literal=$6, updated_at=NOW()
		WHERE team_id=$1 AND scope_type=$2 AND key=$4
		  AND COALESCE(scope_id, '00000000-0000-0000-0000-000000000000'::uuid)
		    = COALESCE($3::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
		RETURNING id, team_id, scope_type, scope_id, key, is_literal, created_at
	`, teamID, scopeType, scopeID, key, enc, literal).Scan(
		&v.ID, &v.TeamID, &v.ScopeType, &v.ScopeID, &v.Key, &v.IsLiteral, &v.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		err = s.Pool.QueryRow(ctx, `
			INSERT INTO shared_environment_variables (team_id, scope_type, scope_id, key, value_enc, is_literal)
			VALUES ($1,$2,$3,$4,$5,$6)
			RETURNING id, team_id, scope_type, scope_id, key, is_literal, created_at
		`, teamID, scopeType, scopeID, key, enc, literal).Scan(
			&v.ID, &v.TeamID, &v.ScopeType, &v.ScopeID, &v.Key, &v.IsLiteral, &v.CreatedAt,
		)
		// Concurrent insert race: fall back to update.
		if err != nil && (strings.Contains(err.Error(), "shared_env_unique") || strings.Contains(err.Error(), "duplicate")) {
			err = s.Pool.QueryRow(ctx, `
				UPDATE shared_environment_variables
				SET value_enc=$5, is_literal=$6, updated_at=NOW()
				WHERE team_id=$1 AND scope_type=$2 AND key=$4
				  AND COALESCE(scope_id, '00000000-0000-0000-0000-000000000000'::uuid)
				    = COALESCE($3::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
				RETURNING id, team_id, scope_type, scope_id, key, is_literal, created_at
			`, teamID, scopeType, scopeID, key, enc, literal).Scan(
				&v.ID, &v.TeamID, &v.ScopeType, &v.ScopeID, &v.Key, &v.IsLiteral, &v.CreatedAt,
			)
		}
	}
	if err != nil {
		return nil, err
	}
	v.Value = value
	v.HasValue = strings.TrimSpace(value) != ""
	return &v, nil
}

func (s *Store) ListSharedEnv(ctx context.Context, teamID uuid.UUID, scopeType string, scopeID *uuid.UUID, reveal bool) ([]SharedEnvVar, error) {
	q := `SELECT id, team_id, scope_type, scope_id, key, value_enc, is_literal, created_at FROM shared_environment_variables WHERE team_id=$1 AND scope_type=$2`
	args := []any{teamID, scopeType}
	if scopeID == nil {
		q += ` AND scope_id IS NULL`
	} else {
		q += ` AND scope_id=$3`
		args = append(args, *scopeID)
	}
	q += ` ORDER BY key`
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SharedEnvVar
	for rows.Next() {
		var v SharedEnvVar
		var enc string
		if err := rows.Scan(&v.ID, &v.TeamID, &v.ScopeType, &v.ScopeID, &v.Key, &enc, &v.IsLiteral, &v.CreatedAt); err != nil {
			return nil, err
		}
		plain, err := s.decryptStringAAD(enc, sharedEnvAAD(v.ScopeType, v.Key))
		if err != nil {
			return nil, err
		}
		v.HasValue = strings.TrimSpace(plain) != ""
		if reveal {
			v.Value = plain
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetSharedEnvVar returns one shared variable with its decrypted value.
// Callers must authorize reveal access for its scope first.
func (s *Store) GetSharedEnvVar(ctx context.Context, teamID, id uuid.UUID) (*SharedEnvVar, error) {
	var v SharedEnvVar
	var enc string
	err := s.Pool.QueryRow(ctx, `
		SELECT id, team_id, scope_type, scope_id, key, value_enc, is_literal, created_at
		FROM shared_environment_variables WHERE team_id=$1 AND id=$2
	`, teamID, id).Scan(&v.ID, &v.TeamID, &v.ScopeType, &v.ScopeID, &v.Key, &enc, &v.IsLiteral, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	plain, err := s.decryptStringAAD(enc, sharedEnvAAD(v.ScopeType, v.Key))
	if err != nil {
		return nil, err
	}
	v.Value = plain
	v.HasValue = strings.TrimSpace(plain) != ""
	return &v, nil
}

func (s *Store) GetWebhookSecret(ctx context.Context, appID uuid.UUID) (string, error) {
	var enc string
	err := s.Pool.QueryRow(ctx, `SELECT COALESCE(webhook_secret_enc,'') FROM applications WHERE id=$1 AND deleted_at IS NULL`, appID).Scan(&enc)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil || enc == "" {
		return "", err
	}
	return s.decryptStringAAD(enc, webhookSecretAAD("application", appID))
}

func (s *Store) SetWebhookSecret(ctx context.Context, teamID, appID uuid.UUID, secret string) error {
	enc, err := s.encryptStringAAD(secret, webhookSecretAAD("application", appID))
	if err != nil {
		return err
	}
	tag, err := s.Pool.Exec(ctx, `UPDATE applications SET webhook_secret_enc=$3, updated_at=NOW() WHERE id=$1 AND team_id=$2 AND deleted_at IS NULL`, appID, teamID, enc)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) CancelDeployment(ctx context.Context, teamID, id uuid.UUID) error {
	tag, err := s.Pool.Exec(ctx, `
		UPDATE deployments SET status='cancelled', finished_at=NOW(), updated_at=NOW(), error_message='cancelled by user'
		WHERE id=$1 AND team_id=$2 AND status IN ('queued','in_progress')
	`, id, teamID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) GetEnvironment(ctx context.Context, teamID, id uuid.UUID) (*Environment, error) {
	row := s.Pool.QueryRow(ctx, `
		SELECT `+environmentSelect+` FROM environments WHERE id=$1 AND team_id=$2
	`, id, teamID)
	e, err := scanEnvironment(row.Scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	empty, err := s.EnvironmentIsEmpty(ctx, teamID, id)
	if err != nil {
		return nil, err
	}
	e.IsEmpty = empty
	return e, nil
}
