-- +goose Up
-- Per-user starred resources (favorites). Team-scoped so switching teams
-- shows that team's stars; the resource itself is validated on write and
-- filtered on read (deleted/foreign resources simply stop appearing).
CREATE TABLE IF NOT EXISTS user_favorites (
    user_id       UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    team_id       UUID NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    resource_type TEXT NOT NULL CHECK (resource_type IN ('project','environment','application','database','service','server')),
    resource_id   UUID NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, team_id, resource_type, resource_id)
);
CREATE INDEX IF NOT EXISTS user_favorites_user_team_idx
    ON user_favorites (user_id, team_id, created_at DESC);

-- Alert rules: CPU/memory thresholds over sentinel server_metrics and
-- container down/unhealthy over resource status. channels is the per-team
-- routing list (empty = every enabled channel). firing/last_fired_at drive
-- transition + cooldown de-duplication in the scheduler.
CREATE TABLE IF NOT EXISTS alert_rules (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    team_id          UUID NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    name             TEXT NOT NULL,
    kind             TEXT NOT NULL CHECK (kind IN ('cpu','memory','container_down','container_unhealthy')),
    threshold_percent DOUBLE PRECISION,
    server_id        UUID REFERENCES servers(id) ON DELETE CASCADE,
    resource_type    TEXT CHECK (resource_type IS NULL OR resource_type IN ('application','database','service')),
    resource_id      UUID,
    channels         TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    enabled          BOOLEAN NOT NULL DEFAULT TRUE,
    cooldown_minutes INT NOT NULL DEFAULT 60 CHECK (cooldown_minutes BETWEEN 1 AND 10080),
    firing           BOOLEAN NOT NULL DEFAULT FALSE,
    last_fired_at    TIMESTAMPTZ,
    last_evaluated_at TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS alert_rules_team_idx ON alert_rules (team_id, created_at);
CREATE INDEX IF NOT EXISTS alert_rules_enabled_idx ON alert_rules (enabled) WHERE enabled;

-- Delivery history for every notification attempt (alerts and regular
-- events). Title only — never the message body or channel config, which
-- can carry secrets.
CREATE TABLE IF NOT EXISTS notification_deliveries (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    team_id       UUID NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    channel       TEXT NOT NULL,
    event_type    TEXT NOT NULL,
    title         TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL CHECK (status IN ('sent','failed')),
    error         TEXT NOT NULL DEFAULT '',
    alert_rule_id UUID REFERENCES alert_rules(id) ON DELETE SET NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS notification_deliveries_team_idx
    ON notification_deliveries (team_id, created_at DESC);

-- Gotify + ntfy notification channels.
ALTER TABLE notification_settings DROP CONSTRAINT IF EXISTS notification_settings_channel_check;
ALTER TABLE notification_settings
    ADD CONSTRAINT notification_settings_channel_check
    CHECK (channel IN ('email','discord','telegram','slack','pushover','webhook','gotify','ntfy'));

-- +goose Down
ALTER TABLE notification_settings DROP CONSTRAINT IF EXISTS notification_settings_channel_check;
ALTER TABLE notification_settings
    ADD CONSTRAINT notification_settings_channel_check
    CHECK (channel IN ('email','discord','telegram','slack','pushover','webhook'));
DROP TABLE IF EXISTS notification_deliveries;
DROP TABLE IF EXISTS alert_rules;
DROP TABLE IF EXISTS user_favorites;
