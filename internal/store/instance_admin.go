package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// IsInstanceAdmin reports whether the user is an operator of this Dockfin
// instance (migration 00047). This is the authoritative check; the HTTP
// layer's oldest-team-owner heuristic should be replaced with it.
func (s *Store) IsInstanceAdmin(ctx context.Context, userID uuid.UUID) (bool, error) {
	if userID == uuid.Nil {
		return false, nil
	}
	var ok bool
	err := s.Pool.QueryRow(ctx,
		`SELECT is_instance_admin FROM users WHERE id=$1`, userID).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return ok, err
}

// SetInstanceAdmin grants or revokes instance-admin. Revoking the last
// instance admin is refused so an instance cannot lock itself out of
// operator settings. The advisory lock serializes concurrent revokes.
func (s *Store) SetInstanceAdmin(ctx context.Context, userID uuid.UUID, admin bool) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(727002)`); err != nil {
		return err
	}
	if !admin {
		var admins int
		if err := tx.QueryRow(ctx,
			`SELECT count(*) FROM users WHERE is_instance_admin`).Scan(&admins); err != nil {
			return err
		}
		var isAdmin bool
		err := tx.QueryRow(ctx,
			`SELECT is_instance_admin FROM users WHERE id=$1`, userID).Scan(&isAdmin)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if isAdmin && admins <= 1 {
			return fmt.Errorf("%w: cannot revoke the last instance admin", ErrConflict)
		}
	}
	tag, err := tx.Exec(ctx,
		`UPDATE users SET is_instance_admin=$2, updated_at=NOW() WHERE id=$1`, userID, admin)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

// NormalizeDomainHost canonicalizes a claimed host: lowercase, no scheme,
// port, path, or trailing dot. Wildcards keep their "*." prefix. It returns
// "" for anything that is not a plausible host, so callers can reject it.
func NormalizeDomainHost(raw string) string {
	h := strings.ToLower(strings.TrimSpace(raw))
	h = strings.TrimPrefix(h, "https://")
	h = strings.TrimPrefix(h, "http://")
	if i := strings.IndexAny(h, "/?#"); i >= 0 {
		h = h[:i]
	}
	if i := strings.LastIndex(h, ":"); i >= 0 && !strings.Contains(h[i:], "]") {
		h = h[:i]
	}
	h = strings.TrimSuffix(h, ".")
	if h == "" || strings.ContainsAny(h, " \t\r\n_") || strings.HasPrefix(h, ".") || strings.Contains(h, "..") {
		return ""
	}
	if len(strings.TrimPrefix(h, "*.")) > 253 {
		return ""
	}
	labels := strings.Split(strings.TrimPrefix(h, "*."), ".")
	if len(labels) < 2 {
		return ""
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
			return ""
		}
		for _, r := range l {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return ""
			}
		}
	}
	return h
}

// ClaimDomains atomically claims hosts for a resource, replacing any claims
// the same resource already held. A host (or a wildcard covering it, or a
// concrete host under a claimed wildcard) held by a different resource
// yields ErrConflict and nothing is written. This is the race-proof
// backstop behind the handler-side domain check: the domain_claims primary
// key makes two concurrent claims of the same host mutually exclusive, and
// the advisory lock serializes wildcard-vs-concrete checks.
func (s *Store) ClaimDomains(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID, hosts []string) error {
	normalized := make([]string, 0, len(hosts))
	seen := map[string]bool{}
	for _, h := range hosts {
		n := NormalizeDomainHost(h)
		if n == "" {
			return fmt.Errorf("%w: invalid domain %q", ErrConflict, h)
		}
		if !seen[n] {
			seen[n] = true
			normalized = append(normalized, n)
		}
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(727003)`); err != nil {
		return err
	}
	// The claiming resource must exist, belong to teamID, and not be a
	// delete tombstone. Without this a buggy/future caller could delete
	// another team's claims (the DELETE below is keyed only by resource)
	// or resurrect claims for a deleted resource.
	if err := verifyClaimResource(ctx, tx, teamID, resourceType, resourceID); err != nil {
		return err
	}
	for _, h := range normalized {
		// Conflict if another resource holds this host, a wildcard covering
		// it at any depth (*.example.com covers a.b.example.com), or --
		// when claiming a wildcard -- any concrete or wildcard host under
		// it. Normalized hosts contain no LIKE wildcards (% or _).
		var holder string
		err := tx.QueryRow(ctx, `
			SELECT host FROM domain_claims
			WHERE NOT (resource_type=$2 AND resource_id=$3)
			  AND (host=$1
			       OR (host LIKE '*.%' AND $1 LIKE '%.' || substr(host, 3)
			           AND $1 <> substr(host, 3))
			       OR ($1 LIKE '*.%' AND host LIKE '%.' || substr($1, 3)
			           AND host <> substr($1, 3)))
			LIMIT 1
		`, h, resourceType, resourceID).Scan(&holder)
		if err == nil {
			return fmt.Errorf("%w: domain %s already claimed (%s)", ErrConflict, h, holder)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM domain_claims WHERE resource_type=$1 AND resource_id=$2`,
		resourceType, resourceID); err != nil {
		return err
	}
	for _, h := range normalized {
		if _, err := tx.Exec(ctx, `
			INSERT INTO domain_claims (host, resource_type, resource_id, team_id)
			VALUES ($1,$2,$3,$4)
		`, h, resourceType, resourceID, teamID); err != nil {
			return fmt.Errorf("%w: domain %s already claimed", ErrConflict, h)
		}
	}
	return tx.Commit(ctx)
}

// ReleaseDomainClaims drops every claim held by a resource (delete path).
func (s *Store) ReleaseDomainClaims(ctx context.Context, resourceType string, resourceID uuid.UUID) error {
	_, err := s.Pool.Exec(ctx,
		`DELETE FROM domain_claims WHERE resource_type=$1 AND resource_id=$2`,
		resourceType, resourceID)
	return err
}

// ClaimFQDN claims every host in a comma-separated FQDN field for a
// resource. Entries NormalizeDomainHost rejects are skipped (they remain
// covered by the handler-side check). Used by bundle import, which writes
// FQDNs without going through the HTTP domain-claim check.
func (s *Store) ClaimFQDN(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID, fqdn string) error {
	var hosts []string
	for _, entry := range strings.Split(fqdn, ",") {
		if h := NormalizeDomainHost(entry); h != "" {
			hosts = append(hosts, h)
		}
	}
	return s.ClaimDomains(ctx, teamID, resourceType, resourceID, hosts)
}

// verifyClaimResource checks the domain-claim owner row exists for teamID
// and is not tombstoned. service_domain rows have no deleted_at; their
// parent service must also be live.
func verifyClaimResource(ctx context.Context, tx pgx.Tx, teamID uuid.UUID, resourceType string, resourceID uuid.UUID) error {
	var q string
	switch resourceType {
	case "application":
		q = `SELECT 1 FROM applications WHERE id=$1 AND team_id=$2 AND deleted_at IS NULL`
	case "service":
		q = `SELECT 1 FROM services WHERE id=$1 AND team_id=$2 AND deleted_at IS NULL`
	case "preview":
		q = `SELECT 1 FROM application_previews WHERE id=$1 AND team_id=$2 AND deleted_at IS NULL`
	case "service_domain":
		q = `SELECT 1 FROM service_domains sd JOIN services sv ON sv.id = sd.service_id
		     WHERE sd.id=$1 AND sd.team_id=$2 AND sv.team_id=$2 AND sv.deleted_at IS NULL`
	default:
		return ErrNotFound
	}
	var one int
	err := tx.QueryRow(ctx, q, resourceID, teamID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
