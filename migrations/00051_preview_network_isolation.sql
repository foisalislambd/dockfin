-- +goose Up
-- Preview deployments run on their own isolated network by default
-- (dockfin-preview-<app-uuid>-pr-<n>) and cannot reach the production
-- environment network. This opt-in lets trusted (non-public/fork)
-- previews join the production environment network as before.
ALTER TABLE application_settings
    ADD COLUMN IF NOT EXISTS preview_can_access_production_network BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE application_settings
    DROP COLUMN IF EXISTS preview_can_access_production_network;
