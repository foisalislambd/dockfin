package store

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// MCPTokenPrefix marks a dedicated MCP bearer token. REST API tokens use
// dfin_ and session tokens are bare; the prefix lets the /mcp endpoint
// reject the wrong credential type without a database lookup.
const MCPTokenPrefix = "dfmcp_"

// MCPScopes is the closed set of scopes an MCP token may carry.
var MCPScopes = []string{"read", "write", "deploy", "admin", "destructive"}

// MCPToken is a stored MCP credential. TokenHash is never serialised: the
// plaintext is returned exactly once, by the create handler.
type MCPToken struct {
	ID         uuid.UUID  `json:"id"`
	TeamID     uuid.UUID  `json:"team_id"`
	UserID     uuid.UUID  `json:"user_id"`
	Name       string     `json:"name"`
	TokenHash  string     `json:"-"`
	Scopes     []string   `json:"scopes"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// NormalizeMCPScopes validates/dedupes scopes against MCPScopes, preserving
// canonical order. Empty input is an error: a token with no scopes is a
// footgun, not a safe default the caller asked for.
func NormalizeMCPScopes(scopes []string) ([]string, error) {
	if len(scopes) == 0 {
		return nil, errors.New("scopes required")
	}
	if len(scopes) > len(MCPScopes) {
		return nil, errors.New("too many scopes")
	}
	seen := map[string]bool{}
	for _, s := range scopes {
		s = strings.ToLower(strings.TrimSpace(s))
		ok := false
		for _, known := range MCPScopes {
			if s == known {
				ok = true
				break
			}
		}
		if !ok {
			return nil, fmt.Errorf("unknown scope %q", s)
		}
		seen[s] = true
	}
	out := make([]string, 0, len(seen))
	for _, known := range MCPScopes {
		if seen[known] {
			out = append(out, known)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("scopes required")
	}
	return out, nil
}

// NewMCPTokenPlaintext mints a dfmcp_ token from 32 random bytes
// (base64url, no padding). Only HashToken(plaintext) is ever stored.
func NewMCPTokenPlaintext() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return MCPTokenPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// ValidMCPTokenFormat reports whether plain has the exact shape this
// package mints, so malformed bearers are rejected before any DB work.
func ValidMCPTokenFormat(plain string) bool {
	if !strings.HasPrefix(plain, MCPTokenPrefix) {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(plain, MCPTokenPrefix))
	return err == nil && len(raw) == 32
}

const mcpTokenColumns = `id, team_id, user_id, name, token_hash, scopes, expires_at, last_used_at, revoked_at, created_at`

func scanMCPToken(row pgx.Row) (*MCPToken, error) {
	var t MCPToken
	err := row.Scan(&t.ID, &t.TeamID, &t.UserID, &t.Name, &t.TokenHash, &t.Scopes,
		&t.ExpiresAt, &t.LastUsedAt, &t.RevokedAt, &t.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if t.Scopes == nil {
		t.Scopes = []string{}
	}
	return &t, nil
}

// CreateMCPToken stores a new token for a team member. Scope authorisation
// (who may grant write/deploy/admin/destructive) is the caller's job; this
// layer only validates shape and team membership.
func (s *Store) CreateMCPToken(ctx context.Context, teamID, userID uuid.UUID, name, plain string, scopes []string, expiresAt *time.Time) (*MCPToken, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("name required")
	}
	if len(name) > 120 {
		return nil, errors.New("name too long")
	}
	if !ValidMCPTokenFormat(plain) {
		return nil, errors.New("invalid token format")
	}
	normalized, err := NormalizeMCPScopes(scopes)
	if err != nil {
		return nil, err
	}
	if _, err := s.UserRoleOnTeam(ctx, userID, teamID); err != nil {
		return nil, err
	}
	// Bound credential sprawl / DB spam from a session that passes
	// step-up: at most 100 live tokens per user+team.
	var live int
	if err := s.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM mcp_tokens
		WHERE team_id=$1 AND user_id=$2 AND revoked_at IS NULL
		  AND (expires_at IS NULL OR expires_at > NOW())`, teamID, userID).Scan(&live); err != nil {
		return nil, err
	}
	if live >= 100 {
		return nil, errors.New("too many active MCP tokens (max 100); revoke one first")
	}
	return scanMCPToken(s.Pool.QueryRow(ctx, `
		INSERT INTO mcp_tokens (team_id, user_id, name, token_hash, scopes, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6)
		RETURNING `+mcpTokenColumns,
		teamID, userID, name, HashToken(plain), normalized, expiresAt))
}

// ListMCPTokens returns a user's tokens on one team, newest first. Hashes
// are selected only to keep one scan path; they never serialise (json:"-").
func (s *Store) ListMCPTokens(ctx context.Context, teamID, userID uuid.UUID) ([]MCPToken, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT `+mcpTokenColumns+`
		FROM mcp_tokens
		WHERE team_id=$1 AND user_id=$2
		ORDER BY created_at DESC
		LIMIT 200
	`, teamID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPToken{}
	for rows.Next() {
		t, err := scanMCPToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// ListMCPTokensForTeam returns every token on a team (metadata only;
// hashes never serialise). Callers must verify team-admin first — this
// is the incident-response listing behind RevokeMCPTokenForTeam.
func (s *Store) ListMCPTokensForTeam(ctx context.Context, teamID uuid.UUID) ([]MCPToken, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT `+mcpTokenColumns+`
		FROM mcp_tokens
		WHERE team_id=$1
		ORDER BY created_at DESC
		LIMIT 500
	`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPToken{}
	for rows.Next() {
		t, err := scanMCPToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// RevokeMCPToken marks a token revoked (kept for audit/history). Revoking
// an already-revoked token is a no-op success; an unknown or foreign token
// is ErrNotFound so existence never leaks across users/teams.
func (s *Store) RevokeMCPToken(ctx context.Context, teamID, userID, tokenID uuid.UUID) error {
	tag, err := s.Pool.Exec(ctx, `
		UPDATE mcp_tokens SET revoked_at = COALESCE(revoked_at, NOW())
		WHERE id=$1 AND team_id=$2 AND user_id=$3
	`, tokenID, teamID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// GetMCPTokenByHash looks a token up by its SHA-256 hex. The stored hash is
// re-compared in constant time so the equality check does not depend solely
// on the database's string comparison. Expiry/revocation/membership are
// checked by the caller (it needs to distinguish them for rate limiting,
// without revealing which one failed to the client).
func (s *Store) GetMCPTokenByHash(ctx context.Context, hash string) (*MCPToken, error) {
	t, err := scanMCPToken(s.Pool.QueryRow(ctx, `
		SELECT `+mcpTokenColumns+` FROM mcp_tokens WHERE token_hash=$1
	`, hash))
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(t.TokenHash), []byte(hash)) != 1 {
		return nil, ErrNotFound
	}
	return t, nil
}

// TouchMCPTokenLastUsed records use, throttled in SQL: at most one write
// per minute per token however hot the caller is.
func (s *Store) TouchMCPTokenLastUsed(ctx context.Context, tokenID uuid.UUID) error {
	_, err := s.Pool.Exec(ctx, `
		UPDATE mcp_tokens SET last_used_at=NOW()
		WHERE id=$1 AND (last_used_at IS NULL OR last_used_at < NOW() - INTERVAL '1 minute')
	`, tokenID)
	return err
}

// RevokeMCPTokenForTeam revokes any token on the team. Callers must have
// already verified the actor is a team admin/owner; this is the incident
// response path for a leaked token whose owner is unavailable.
func (s *Store) RevokeMCPTokenForTeam(ctx context.Context, teamID, tokenID uuid.UUID) error {
	tag, err := s.Pool.Exec(ctx, `
		UPDATE mcp_tokens SET revoked_at = COALESCE(revoked_at, NOW())
		WHERE id=$1 AND team_id=$2
	`, tokenID, teamID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
