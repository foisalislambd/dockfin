-- +goose Up
-- Dedicated MCP bearer tokens (dfmcp_...), separate from REST API tokens so an
-- MCP credential can be scoped (read/write/deploy/admin/destructive),
-- expired and revoked without touching API access. Only the SHA-256 hex of
-- the plaintext is stored; the plaintext is returned once at creation.
CREATE TABLE IF NOT EXISTS mcp_tokens (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    team_id      UUID NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    user_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    scopes       TEXT[] NOT NULL DEFAULT ARRAY['read'],
    expires_at   TIMESTAMPTZ,
    last_used_at TIMESTAMPTZ,
    revoked_at   TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS mcp_tokens_team_user_idx
    ON mcp_tokens (team_id, user_id, created_at DESC);

-- MCP is token-gated (dfmcp_ bearer + scopes); default it on for NEW
-- instance_settings rows so the sidebar MCP page works out of the box.
-- Deliberately no UPDATE of existing rows: an admin who explicitly
-- disabled MCP must not have that security setting silently re-enabled
-- by an upgrade.
ALTER TABLE instance_settings ALTER COLUMN is_mcp_server_enabled SET DEFAULT TRUE;

-- +goose Down
DROP TABLE IF EXISTS mcp_tokens;
ALTER TABLE instance_settings ALTER COLUMN is_mcp_server_enabled SET DEFAULT FALSE;
