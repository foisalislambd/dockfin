-- +goose Up
-- Real instance-admin flag (replaces the oldest-team-owner heuristic in the
-- HTTP layer). Backfill: the owner of the oldest team is the operator who
-- installed Dockfin; that is exactly who the heuristic picked.
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS is_instance_admin BOOLEAN NOT NULL DEFAULT FALSE;

UPDATE users SET is_instance_admin = TRUE
WHERE id = (
    SELECT tm.user_id
    FROM team_members tm
    JOIN teams t ON t.id = tm.team_id
    WHERE tm.role = 'owner'
    ORDER BY t.created_at ASC, tm.created_at ASC
    LIMIT 1
)
AND NOT EXISTS (SELECT 1 FROM users WHERE is_instance_admin);

-- Race-proof global domain uniqueness. One row per claimed host
-- (normalized lowercase, no scheme/port; wildcards stored as '*.example.com').
-- The handler-side claim check stays as the friendly-error path; this table
-- is the atomic backstop: two concurrent claims of the same host cannot both
-- insert. Rows are maintained by store.ClaimDomains / ReleaseDomainClaims
-- and backfilled from existing FQDNs below.
CREATE TABLE IF NOT EXISTS domain_claims (
    host          TEXT PRIMARY KEY,
    resource_type TEXT NOT NULL,
    resource_id   UUID NOT NULL,
    team_id       UUID NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS domain_claims_resource_idx
    ON domain_claims (resource_type, resource_id);
CREATE INDEX IF NOT EXISTS domain_claims_team_id_idx
    ON domain_claims (team_id);

-- Backfill claims from existing FQDNs so pre-upgrade domains are protected
-- immediately, not only after their next write. Additive only: no resource
-- row is changed and no domain is taken away. fqdn columns hold
-- comma-separated free-form entries (scheme/port/path allowed), so entries
-- are split and normalized in SQL approximating store.NormalizeDomainHost
-- (lowercase, strip scheme/port/path/trailing dot, label validation);
-- entries that do not normalize to a plausible host are skipped and remain
-- covered by the handler-side check. On duplicate hosts the first claim
-- wins (applications, then services, service_domains, previews; oldest
-- first within each) and later duplicates are skipped via ON CONFLICT DO
-- NOTHING -- a migration cannot log them, so operators with pre-existing
-- duplicate FQDNs should check for resources whose host has no claim row
-- (or a claim owned by another resource) and resolve them; the handler
-- check already rejects new writes of a duplicated host. A wildcard claim
-- and a concrete host under it can both be backfilled; the next claim
-- write through ClaimDomains resolves that conflict.
WITH entries AS (
    SELECT 'application' AS resource_type, a.id AS resource_id, a.team_id,
           a.created_at, e AS entry
    FROM applications a, regexp_split_to_table(COALESCE(a.fqdn, ''), ',') AS e
    WHERE a.deleted_at IS NULL
    UNION ALL
    SELECT 'service', s.id, s.team_id, s.created_at, e
    FROM services s, regexp_split_to_table(COALESCE(s.fqdn, ''), ',') AS e
    WHERE s.deleted_at IS NULL
    UNION ALL
    SELECT 'service_domain', d.id, d.team_id, d.created_at, d.host
    FROM service_domains d
    UNION ALL
    SELECT 'preview', p.id, p.team_id, p.created_at, e
    FROM application_previews p, regexp_split_to_table(COALESCE(p.fqdn, ''), ',') AS e
    WHERE p.deleted_at IS NULL
), normalized AS (
    SELECT resource_type, resource_id, team_id, created_at,
           rtrim(
             regexp_replace(
               regexp_replace(
                 regexp_replace(lower(btrim(entry)), '^https?://', ''),
                 '[/?#].*$', ''),
               ':[^:]*$', ''),
             '.') AS host,
           CASE resource_type
             WHEN 'application' THEN 0
             WHEN 'service' THEN 1
             WHEN 'service_domain' THEN 2
             ELSE 3
           END AS prio
    FROM entries
)
INSERT INTO domain_claims (host, resource_type, resource_id, team_id)
SELECT host, resource_type, resource_id, team_id
FROM normalized
WHERE host ~ '^(\*\.)?[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$'
ORDER BY prio, created_at, resource_id, host
ON CONFLICT (host) DO NOTHING;

-- +goose Down
DROP TABLE IF EXISTS domain_claims;
ALTER TABLE users DROP COLUMN IF EXISTS is_instance_admin;
