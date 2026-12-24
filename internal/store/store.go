package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/crypto"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("not found")
var ErrConflict = errors.New("conflict")
var ErrUnauthorized = errors.New("unauthorized")
var ErrNotEmpty = errors.New("not empty")

type Store struct {
	Pool *pgxpool.Pool
	Box  *crypto.Box
	// ResolveRemoteSecrets fetches {{vault.KEY}} values at deploy time.
	// Secret values are not persisted. Nil means references cannot be resolved.
	ResolveRemoteSecrets func(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID) (map[string]string, error)
}

func New(pool *pgxpool.Pool, box *crypto.Box) *Store {
	return &Store{Pool: pool, Box: box}
}

// encryptString encrypts with the instance box. A nil box is a configuration
// error: never fall back to storing a secret in plaintext.
func (s *Store) encryptString(plain string) (string, error) {
	if s.Box == nil {
		return "", errors.New("store: encryption box not configured")
	}
	return s.Box.EncryptString(plain)
}

func (s *Store) decryptString(enc string) (string, error) {
	if s.Box == nil {
		return "", errors.New("store: encryption box not configured")
	}
	return s.Box.DecryptString(enc)
}

// encryptStringAAD seals plain bound to aad (e.g. "envvar:...") so a
// database writer cannot swap ciphertexts between fields/resources.
// Same nil-box fail-closed rule as encryptString.
func (s *Store) encryptStringAAD(plain, aad string) (string, error) {
	if s.Box == nil {
		return "", errors.New("store: encryption box not configured")
	}
	return s.Box.EncryptStringAAD(plain, aad)
}

// decryptStringAAD opens a ciphertext sealed with aad. Legacy
// (pre-v2) ciphertexts carry no AAD and decrypt via the crypto layer;
// v2 ciphertexts written before AAD wiring (empty AAD) are accepted as
// a transitional fallback so existing rows keep reading until their
// next write re-seals them bound. An AAD-bound ciphertext swapped into
// another field fails both attempts.
func (s *Store) decryptStringAAD(enc, aad string) (string, error) {
	if s.Box == nil {
		return "", errors.New("store: encryption box not configured")
	}
	plain, err := s.Box.DecryptStringAAD(enc, aad)
	if err != nil && aad != "" {
		if plain2, err2 := s.Box.DecryptStringAAD(enc, ""); err2 == nil {
			return plain2, nil
		}
	}
	return plain, err
}

// EncryptStringAAD / DecryptStringAAD expose the AAD helpers to
// httpapi/scheduler call sites that own one side of a field.
func (s *Store) EncryptStringAAD(plain, aad string) (string, error) {
	return s.encryptStringAAD(plain, aad)
}

func (s *Store) DecryptStringAAD(enc, aad string) (string, error) {
	return s.decryptStringAAD(enc, aad)
}

// S3StorageAccessKeyAAD is the AAD context for an S3 storage access key.
// Encrypt (httpapi create) and decrypt (scheduler S3 replica) must agree.
func S3StorageAccessKeyAAD(id uuid.UUID) string {
	return "s3-storage:" + id.String() + ":access-key"
}

// S3StorageSecretKeyAAD is the AAD context for an S3 storage secret key.
func S3StorageSecretKeyAAD(id uuid.UUID) string {
	return "s3-storage:" + id.String() + ":secret-key"
}

// UpdateS3StorageSecrets replaces a storage's encrypted credentials.
// Used at create time to re-seal them AAD-bound once the row id exists.
func (s *Store) UpdateS3StorageSecrets(ctx context.Context, teamID, id uuid.UUID, accessKeyEnc, secretKeyEnc string) error {
	tag, err := s.Pool.Exec(ctx, `
		UPDATE s3_storages SET access_key_enc=$3, secret_key_enc=$4
		WHERE id=$1 AND team_id=$2
	`, id, teamID, accessKeyEnc, secretKeyEnc)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// rowQuerier is satisfied by *pgxpool.Pool and pgx.Tx.
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ownedTables is the fixed allowlist of team-owned tables verifyOwned may
// query. Table names never come from request input.
var ownedTables = map[string]string{
	"applications":          " AND deleted_at IS NULL",
	"databases":             " AND deleted_at IS NULL",
	"services":              " AND deleted_at IS NULL",
	"environments":          "",
	"projects":              "",
	"servers":               "",
	"destinations":          "",
	"git_sources":           "",
	"private_keys":          "",
	"docker_registries":     "",
	"s3_storages":           "",
	"cloud_provider_tokens": "",
	"integration_tokens":    "",
	"dns_zones":             "",
}

// verifyOwned returns ErrNotFound unless row id in table belongs to teamID.
// Store writes that reference a parent/resource must call this so a caller
// that forgets its own check cannot attach rows to another team's resources.
func verifyOwned(ctx context.Context, q rowQuerier, table string, teamID, id uuid.UUID) error {
	extra, ok := ownedTables[table]
	if !ok {
		return ErrNotFound
	}
	var one int
	err := q.QueryRow(ctx, `SELECT 1 FROM `+table+` WHERE id=$1 AND team_id=$2`+extra, id, teamID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

var resourceTables = map[string]string{
	"application": "applications",
	"database":    "databases",
	"service":     "services",
}

// verifyResourceOwned checks an application/database/service belongs to teamID.
func verifyResourceOwned(ctx context.Context, q rowQuerier, teamID uuid.UUID, resourceType string, resourceID uuid.UUID) error {
	table, ok := resourceTables[resourceType]
	if !ok {
		return ErrNotFound
	}
	return verifyOwned(ctx, q, table, teamID, resourceID)
}

func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

type User struct {
	ID              uuid.UUID `json:"id"`
	Email           string    `json:"email"`
	Name            string    `json:"name"`
	EmailVerified   bool      `json:"email_verified"`
	IsInstanceAdmin bool      `json:"is_instance_admin,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

type Team struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Personal    bool      `json:"personal"`
	Role        string    `json:"role,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

type Session struct {
	ID            uuid.UUID
	UserID        uuid.UUID
	CurrentTeamID *uuid.UUID
	ExpiresAt     time.Time
}

func (s *Store) CreateUserWithPersonalTeam(ctx context.Context, email, name, passwordHash string) (*User, *Team, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)

	// Serialize first-user creation so exactly one account (the operator who
	// installed Dockfin) becomes instance admin, even under concurrent
	// registration attempts.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(727001)`); err != nil {
		return nil, nil, err
	}
	var existing int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&existing); err != nil {
		return nil, nil, err
	}

	var u User
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, name, password_hash, is_instance_admin)
		VALUES ($1, $2, $3, $4)
		RETURNING id, email, name, email_verified, is_instance_admin, created_at
	`, strings.ToLower(strings.TrimSpace(email)), name, passwordHash, existing == 0).Scan(
		&u.ID, &u.Email, &u.Name, &u.EmailVerified, &u.IsInstanceAdmin, &u.CreatedAt,
	)
	if err != nil {
		if strings.Contains(err.Error(), "users_email_lower_idx") || strings.Contains(err.Error(), "duplicate") {
			return nil, nil, ErrConflict
		}
		return nil, nil, err
	}

	var t Team
	teamName := name + "'s Team"
	err = tx.QueryRow(ctx, `
		INSERT INTO teams (name, personal) VALUES ($1, TRUE)
		RETURNING id, name, description, personal, created_at
	`, teamName).Scan(&t.ID, &t.Name, &t.Description, &t.Personal, &t.CreatedAt)
	if err != nil {
		return nil, nil, err
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO team_members (team_id, user_id, role) VALUES ($1, $2, 'owner')
	`, t.ID, u.ID)
	if err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	t.Role = "owner"
	return &u, &t, nil
}

func (s *Store) GetUserByEmail(ctx context.Context, email string) (*User, string, error) {
	var u User
	var hash string
	err := s.Pool.QueryRow(ctx, `
		SELECT id, email, name, email_verified, is_instance_admin, created_at, password_hash
		FROM users WHERE LOWER(email) = LOWER($1)
	`, email).Scan(&u.ID, &u.Email, &u.Name, &u.EmailVerified, &u.IsInstanceAdmin, &u.CreatedAt, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	return &u, hash, nil
}

func (s *Store) GetUserByID(ctx context.Context, id uuid.UUID) (*User, error) {
	var u User
	err := s.Pool.QueryRow(ctx, `
		SELECT id, email, name, email_verified, is_instance_admin, created_at FROM users WHERE id = $1
	`, id).Scan(&u.ID, &u.Email, &u.Name, &u.EmailVerified, &u.IsInstanceAdmin, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &u, err
}

func (s *Store) GetUserPasswordHash(ctx context.Context, id uuid.UUID) (string, error) {
	var hash string
	err := s.Pool.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = $1`, id).Scan(&hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return hash, err
}

func (s *Store) CreateSession(ctx context.Context, userID, teamID uuid.UUID, token string, expiresAt time.Time) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO sessions (user_id, token_hash, current_team_id, expires_at)
		VALUES ($1, $2, $3, $4)
	`, userID, HashToken(token), teamID, expiresAt)
	return err
}

func (s *Store) GetSession(ctx context.Context, token string) (*Session, error) {
	var sess Session
	err := s.Pool.QueryRow(ctx, `
		SELECT id, user_id, current_team_id, expires_at
		FROM sessions WHERE token_hash = $1 AND expires_at > NOW()
	`, HashToken(token)).Scan(&sess.ID, &sess.UserID, &sess.CurrentTeamID, &sess.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_, _ = s.Pool.Exec(ctx, `UPDATE sessions SET last_seen_at = NOW() WHERE id = $1`, sess.ID)
	return &sess, nil
}

func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, HashToken(token))
	return err
}

func (s *Store) DeleteSessionsForUser(ctx context.Context, userID uuid.UUID) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, userID)
	return err
}

func (s *Store) SetCurrentTeam(ctx context.Context, sessionID, teamID uuid.UUID) error {
	// Membership is enforced in the UPDATE itself so a session can never be
	// pointed at a team its user does not belong to, even if a caller
	// forgets to check first.
	tag, err := s.Pool.Exec(ctx, `
		UPDATE sessions SET current_team_id = $1
		WHERE id = $2
		  AND EXISTS (SELECT 1 FROM team_members tm
		              WHERE tm.team_id = $1 AND tm.user_id = sessions.user_id)
	`, teamID, sessionID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrUnauthorized
	}
	return nil
}

func (s *Store) ListTeamsForUser(ctx context.Context, userID uuid.UUID) ([]Team, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT t.id, t.name, t.description, t.personal, t.created_at, tm.role
		FROM teams t
		JOIN team_members tm ON tm.team_id = t.id
		WHERE tm.user_id = $1
		ORDER BY t.personal DESC, t.name
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Team
	for rows.Next() {
		var t Team
		if err := rows.Scan(&t.ID, &t.Name, &t.Description, &t.Personal, &t.CreatedAt, &t.Role); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) UserRoleOnTeam(ctx context.Context, userID, teamID uuid.UUID) (string, error) {
	var role string
	err := s.Pool.QueryRow(ctx, `
		SELECT role FROM team_members WHERE user_id = $1 AND team_id = $2
	`, userID, teamID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrUnauthorized
	}
	return role, err
}

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

func (s *Store) EnsureMembership(ctx context.Context, userID, teamID uuid.UUID) error {
	_, err := s.UserRoleOnTeam(ctx, userID, teamID)
	return err
}

func MustUUID() uuid.UUID { return uuid.New() }
