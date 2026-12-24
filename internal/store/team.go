package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type ApiToken struct {
	ID          uuid.UUID  `json:"id"`
	UserID      uuid.UUID  `json:"user_id"`
	TeamID      uuid.UUID  `json:"team_id"`
	Name        string     `json:"name"`
	TokenPrefix string     `json:"token_prefix"`
	Abilities   []string   `json:"abilities"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	PausedAt    *time.Time `json:"paused_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

type TeamMember struct {
	UserID      uuid.UUID `json:"user_id"`
	Email       string    `json:"email"`
	Name        string    `json:"name"`
	Role        string    `json:"role"`
	AccessScope string    `json:"access_scope"`
	CreatedAt   time.Time `json:"created_at"`
}

type TeamInvitation struct {
	ID        uuid.UUID `json:"id"`
	TeamID    uuid.UUID `json:"team_id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	Token     string    `json:"token,omitempty"`
	InvitedBy uuid.UUID `json:"invited_by"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

// CreateTeam creates a new non-personal team owned by ownerUserID.
func (s *Store) CreateTeam(ctx context.Context, ownerUserID uuid.UUID, name, description string) (*Team, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("%w: name required", ErrConflict)
	}
	description = strings.TrimSpace(description)

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var t Team
	err = tx.QueryRow(ctx, `
		INSERT INTO teams (name, description, personal) VALUES ($1, $2, FALSE)
		RETURNING id, name, description, personal, created_at
	`, name, description).Scan(&t.ID, &t.Name, &t.Description, &t.Personal, &t.CreatedAt)
	if err != nil {
		return nil, err
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO team_members (team_id, user_id, role) VALUES ($1, $2, 'owner')
	`, t.ID, ownerUserID)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	t.Role = "owner"
	return &t, nil
}

func (s *Store) ListApiTokens(ctx context.Context, userID, teamID uuid.UUID) ([]ApiToken, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT id, user_id, team_id, name, token_prefix, abilities, last_used_at, expires_at, paused_at, created_at
		FROM api_tokens
		WHERE user_id=$1 AND team_id=$2
		ORDER BY created_at DESC
	`, userID, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ApiToken
	for rows.Next() {
		var t ApiToken
		if err := rows.Scan(&t.ID, &t.UserID, &t.TeamID, &t.Name, &t.TokenPrefix, &t.Abilities, &t.LastUsedAt, &t.ExpiresAt, &t.PausedAt, &t.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// normalizeAbilities validates/dedupes API token abilities against the
// allowlist enforced by httpapi. Empty means NO abilities (denied), never
// full access: a caller that forgets to pass abilities must fail safe.
func normalizeAbilities(abilities []string) ([]string, error) {
	if len(abilities) == 0 {
		return []string{}, nil
	}
	if len(abilities) > 16 {
		return nil, errors.New("too many abilities")
	}
	seen := map[string]bool{}
	out := []string{}
	for _, a := range abilities {
		a = strings.ToLower(strings.TrimSpace(a))
		switch a {
		case "read", "read:sensitive", "deploy", "write", "root":
		default:
			return nil, fmt.Errorf("unknown ability %q", a)
		}
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return []string{}, nil
	}
	return out, nil
}

func (s *Store) CreateApiToken(ctx context.Context, userID, teamID uuid.UUID, name, plainToken string, abilities []string, expiresAt *time.Time) (*ApiToken, error) {
	if name == "" {
		return nil, errors.New("name required")
	}
	// Token must be bound to a team the user actually belongs to.
	if _, err := s.UserRoleOnTeam(ctx, userID, teamID); err != nil {
		return nil, err
	}
	var err error
	abilities, err = normalizeAbilities(abilities)
	if err != nil {
		return nil, err
	}
	prefix := plainToken
	if len(prefix) > 8 {
		prefix = prefix[:8]
	}
	var t ApiToken
	err = s.Pool.QueryRow(ctx, `
		INSERT INTO api_tokens (user_id, team_id, name, token_hash, token_prefix, abilities, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		RETURNING id, user_id, team_id, name, token_prefix, abilities, last_used_at, expires_at, paused_at, created_at
	`, userID, teamID, name, HashToken(plainToken), prefix, abilities, expiresAt).Scan(
		&t.ID, &t.UserID, &t.TeamID, &t.Name, &t.TokenPrefix, &t.Abilities, &t.LastUsedAt, &t.ExpiresAt, &t.PausedAt, &t.CreatedAt,
	)
	return &t, err
}

func (s *Store) DeleteApiToken(ctx context.Context, userID, teamID, tokenID uuid.UUID) error {
	tag, err := s.Pool.Exec(ctx, `
		DELETE FROM api_tokens WHERE id=$1 AND user_id=$2 AND team_id=$3
	`, tokenID, userID, teamID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) GetApiTokenByPlain(ctx context.Context, plain string) (*ApiToken, *User, error) {
	var t ApiToken
	err := s.Pool.QueryRow(ctx, `
		SELECT id, user_id, team_id, name, token_prefix, abilities, last_used_at, expires_at, paused_at, created_at
		FROM api_tokens
		WHERE token_hash=$1 AND paused_at IS NULL AND (expires_at IS NULL OR expires_at > NOW())
		  AND EXISTS (SELECT 1 FROM team_members tm
		              WHERE tm.team_id = api_tokens.team_id AND tm.user_id = api_tokens.user_id)
	`, HashToken(plain)).Scan(
		&t.ID, &t.UserID, &t.TeamID, &t.Name, &t.TokenPrefix, &t.Abilities, &t.LastUsedAt, &t.ExpiresAt, &t.PausedAt, &t.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	_, _ = s.Pool.Exec(ctx, `UPDATE api_tokens SET last_used_at=NOW() WHERE id=$1`, t.ID)
	u, err := s.GetUserByID(ctx, t.UserID)
	if err != nil {
		return nil, nil, err
	}
	return &t, u, nil
}

func (s *Store) ListTeamMembers(ctx context.Context, teamID uuid.UUID) ([]TeamMember, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT u.id, u.email, u.name, tm.role, COALESCE(tm.access_scope,'all'), tm.created_at
		FROM team_members tm
		JOIN users u ON u.id = tm.user_id
		WHERE tm.team_id=$1
		ORDER BY tm.role, u.email
	`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TeamMember
	for rows.Next() {
		var m TeamMember
		if err := rows.Scan(&m.UserID, &m.Email, &m.Name, &m.Role, &m.AccessScope, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// UpdateTeamMemberRole changes a member's role. Demoting the last owner is refused.
func (s *Store) UpdateTeamMemberRole(ctx context.Context, teamID, userID uuid.UUID, role string) error {
	switch role {
	case "owner", "admin", "member":
	default:
		return errors.New("role must be owner, admin, or member")
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Serialize membership changes per team so two owners cannot demote
	// each other concurrently and leave the team ownerless.
	if err := lockTeamRow(ctx, tx, teamID); err != nil {
		return err
	}
	var current string
	err = tx.QueryRow(ctx, `SELECT role FROM team_members WHERE team_id=$1 AND user_id=$2 FOR UPDATE`, teamID, userID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if current == role {
		return tx.Commit(ctx)
	}
	if current == "owner" && role != "owner" {
		var owners int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM team_members WHERE team_id=$1 AND role='owner'`, teamID).Scan(&owners); err != nil {
			return err
		}
		if owners <= 1 {
			return errors.New("cannot demote the last owner")
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE team_members SET role=$3 WHERE team_id=$1 AND user_id=$2`, teamID, userID, role)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

func (s *Store) RemoveTeamMember(ctx context.Context, teamID, userID uuid.UUID) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockTeamRow(ctx, tx, teamID); err != nil {
		return err
	}
	var role string
	err = tx.QueryRow(ctx, `SELECT role FROM team_members WHERE team_id=$1 AND user_id=$2 FOR UPDATE`, teamID, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if role == "owner" {
		var owners int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM team_members WHERE team_id=$1 AND role='owner'`, teamID).Scan(&owners); err != nil {
			return err
		}
		if owners <= 1 {
			return errors.New("cannot remove the last owner")
		}
	}
	tag, err := tx.Exec(ctx, `DELETE FROM team_members WHERE team_id=$1 AND user_id=$2`, teamID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	// Bearer credentials minted for this team must die with the
	// membership: auth checks membership, so they are inert while
	// removed, but they would silently revive if the user rejoins.
	if _, err := tx.Exec(ctx, `DELETE FROM api_tokens WHERE team_id=$1 AND user_id=$2`, teamID, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM mcp_tokens WHERE team_id=$1 AND user_id=$2`, teamID, userID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// lockTeamRow takes the team row lock inside tx, serializing membership
// changes (role updates, removals, invitation accepts) for that team.
func lockTeamRow(ctx context.Context, tx pgx.Tx, teamID uuid.UUID) error {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM teams WHERE id=$1 FOR UPDATE`, teamID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func (s *Store) CreateInvitation(ctx context.Context, teamID, invitedBy uuid.UUID, email, role, token string, expiresAt time.Time) (*TeamInvitation, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return nil, errors.New("email required")
	}
	if role != "admin" && role != "member" {
		role = "member"
	}
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("token required")
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// A fresh invite supersedes any pending invite for the same email, so
	// old links stop working. Only the token hash is stored (like sessions
	// and API tokens); a database leak must not yield live invite links.
	if _, err := tx.Exec(ctx, `DELETE FROM team_invitations WHERE team_id=$1 AND LOWER(email)=$2`, teamID, email); err != nil {
		return nil, err
	}
	var inv TeamInvitation
	err = tx.QueryRow(ctx, `
		INSERT INTO team_invitations (team_id, email, role, token, invited_by, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6)
		RETURNING id, team_id, email, role, invited_by, expires_at, created_at
	`, teamID, email, role, HashToken(token), invitedBy, expiresAt).Scan(
		&inv.ID, &inv.TeamID, &inv.Email, &inv.Role, &inv.InvitedBy, &inv.ExpiresAt, &inv.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	inv.Token = token
	return &inv, nil
}

func (s *Store) ListInvitations(ctx context.Context, teamID uuid.UUID) ([]TeamInvitation, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT id, team_id, email, role, invited_by, expires_at, created_at
		FROM team_invitations
		WHERE team_id=$1 AND expires_at > NOW()
		ORDER BY created_at DESC
	`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TeamInvitation
	for rows.Next() {
		var inv TeamInvitation
		if err := rows.Scan(&inv.ID, &inv.TeamID, &inv.Email, &inv.Role, &inv.InvitedBy, &inv.ExpiresAt, &inv.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

func (s *Store) DeleteInvitation(ctx context.Context, teamID, inviteID uuid.UUID) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM team_invitations WHERE id=$1 AND team_id=$2`, inviteID, teamID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) GetInvitationByToken(ctx context.Context, token string) (*TeamInvitation, error) {
	var inv TeamInvitation
	err := s.Pool.QueryRow(ctx, `
		SELECT id, team_id, email, role, invited_by, expires_at, created_at
		FROM team_invitations
		WHERE token=$1 AND expires_at > NOW()
	`, HashToken(token)).Scan(
		&inv.ID, &inv.TeamID, &inv.Email, &inv.Role, &inv.InvitedBy, &inv.ExpiresAt, &inv.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	inv.Token = token
	return &inv, nil
}

type InvitationPreview struct {
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	TeamName  string    `json:"team_name"`
	ExpiresAt time.Time `json:"expires_at"`
}

// PreviewInvitation returns invite metadata without consuming the token.
// Safe for crawlers / link unfurls (GET must never accept).
func (s *Store) PreviewInvitation(ctx context.Context, token string) (*InvitationPreview, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, ErrNotFound
	}
	var p InvitationPreview
	err := s.Pool.QueryRow(ctx, `
		SELECT i.email, i.role, t.name, i.expires_at
		FROM team_invitations i
		JOIN teams t ON t.id = i.team_id
		WHERE i.token=$1 AND i.expires_at > NOW()
	`, HashToken(token)).Scan(&p.Email, &p.Role, &p.TeamName, &p.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &p, err
}

func (s *Store) AcceptInvitation(ctx context.Context, token string, userID uuid.UUID, userEmail string) (*Team, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// Consume the invitation atomically: exactly one concurrent accept wins,
	// and expiry is checked in the same statement. A wrong-email attempt
	// rolls back, leaving the invitation intact.
	var inv TeamInvitation
	err = tx.QueryRow(ctx, `
		DELETE FROM team_invitations
		WHERE token=$1 AND expires_at > NOW()
		RETURNING id, team_id, email, role, invited_by, expires_at, created_at
	`, HashToken(token)).Scan(
		&inv.ID, &inv.TeamID, &inv.Email, &inv.Role, &inv.InvitedBy, &inv.ExpiresAt, &inv.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(inv.Email, userEmail) {
		return nil, ErrUnauthorized
	}
	if err := lockTeamRow(ctx, tx, inv.TeamID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO team_members (team_id, user_id, role) VALUES ($1,$2,$3)
		ON CONFLICT (team_id, user_id) DO NOTHING
	`, inv.TeamID, userID, inv.Role); err != nil {
		return nil, err
	}
	var t Team
	err = tx.QueryRow(ctx, `
		SELECT t.id, t.name, t.description, t.personal, t.created_at, tm.role
		FROM teams t
		JOIN team_members tm ON tm.team_id = t.id AND tm.user_id = $2
		WHERE t.id=$1
	`, inv.TeamID, userID).Scan(&t.ID, &t.Name, &t.Description, &t.Personal, &t.CreatedAt, &t.Role)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &t, nil
}

// AddUserToOldestNonPersonalTeam adds userID as a member of the oldest shared team (OIDC auto-join).
func (s *Store) AddUserToOldestNonPersonalTeam(ctx context.Context, userID uuid.UUID) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO team_members (team_id, user_id, role)
		SELECT id, $1, 'member' FROM teams
		WHERE personal = FALSE
		ORDER BY created_at ASC
		LIMIT 1
		ON CONFLICT (team_id, user_id) DO NOTHING
	`, userID)
	return err
}
