-- +goose Up
-- Indexes for foreign keys and hot lookups that previously forced sequential
-- scans (notably on ON DELETE CASCADE from teams/users/servers, and on
-- expiry/reclaim sweeps). All IF NOT EXISTS so re-running is harmless.
-- Plain CREATE INDEX (not CONCURRENTLY): goose runs each migration in a
-- transaction; these tables are small on a self-hosted control plane.

-- auth / identity
CREATE INDEX IF NOT EXISTS api_tokens_user_id_idx ON api_tokens (user_id);
CREATE INDEX IF NOT EXISTS sessions_expires_at_idx ON sessions (expires_at);
CREATE INDEX IF NOT EXISTS sessions_current_team_id_idx ON sessions (current_team_id);
CREATE INDEX IF NOT EXISTS team_invitations_team_id_idx ON team_invitations (team_id);
CREATE INDEX IF NOT EXISTS team_invitations_expires_at_idx ON team_invitations (expires_at);
CREATE INDEX IF NOT EXISTS auth_challenges_user_id_idx ON auth_challenges (user_id);
CREATE INDEX IF NOT EXISTS auth_challenges_expires_at_idx ON auth_challenges (expires_at);
CREATE INDEX IF NOT EXISTS password_reset_tokens_expires_at_idx ON password_reset_tokens (expires_at);
CREATE INDEX IF NOT EXISTS webauthn_sessions_user_id_idx ON webauthn_sessions (user_id);
CREATE INDEX IF NOT EXISTS webauthn_sessions_expires_at_idx ON webauthn_sessions (expires_at);
CREATE INDEX IF NOT EXISTS project_acl_user_project_idx ON project_acl (user_id, project_id);
CREATE INDEX IF NOT EXISTS project_acl_project_id_idx ON project_acl (project_id);
CREATE INDEX IF NOT EXISTS audit_logs_user_id_idx ON audit_logs (user_id);

-- servers / resources
CREATE INDEX IF NOT EXISTS servers_private_key_id_idx ON servers (private_key_id);
CREATE INDEX IF NOT EXISTS applications_destination_id_idx ON applications (destination_id);
CREATE INDEX IF NOT EXISTS applications_docker_registry_id_idx ON applications (docker_registry_id);
CREATE INDEX IF NOT EXISTS databases_destination_id_idx ON databases (destination_id);
CREATE INDEX IF NOT EXISTS services_server_id_idx ON services (server_id);
CREATE INDEX IF NOT EXISTS services_destination_id_idx ON services (destination_id);
CREATE INDEX IF NOT EXISTS service_components_team_id_idx ON service_components (team_id);
CREATE INDEX IF NOT EXISTS volumes_team_id_idx ON volumes (team_id);
CREATE INDEX IF NOT EXISTS additional_destinations_destination_id_idx ON additional_destinations (destination_id);
CREATE INDEX IF NOT EXISTS application_previews_team_id_idx ON application_previews (team_id);
CREATE INDEX IF NOT EXISTS environments_deploy_frozen_by_idx ON environments (deploy_frozen_by);

-- deployments queue / history
CREATE INDEX IF NOT EXISTS deployments_server_id_idx ON deployments (server_id);
CREATE INDEX IF NOT EXISTS deployments_destination_id_idx ON deployments (destination_id);
CREATE INDEX IF NOT EXISTS deployments_build_server_id_idx ON deployments (build_server_id);
CREATE INDEX IF NOT EXISTS deployments_queued_idx ON deployments (created_at) WHERE status = 'queued';

-- backups / scheduled work
CREATE INDEX IF NOT EXISTS s3_storages_team_id_idx ON s3_storages (team_id);
CREATE INDEX IF NOT EXISTS scheduled_backups_team_id_idx ON scheduled_backups (team_id);
CREATE INDEX IF NOT EXISTS scheduled_backups_resource_idx ON scheduled_backups (resource_type, resource_id);
CREATE INDEX IF NOT EXISTS scheduled_backups_s3_storage_id_idx ON scheduled_backups (s3_storage_id);
CREATE INDEX IF NOT EXISTS scheduled_backups_volume_id_idx ON scheduled_backups (volume_id);
CREATE INDEX IF NOT EXISTS backup_executions_scheduled_backup_id_idx ON backup_executions (scheduled_backup_id);
CREATE INDEX IF NOT EXISTS backup_executions_resource_idx ON backup_executions (resource_type, resource_id);
CREATE INDEX IF NOT EXISTS scheduled_tasks_team_id_idx ON scheduled_tasks (team_id);
CREATE INDEX IF NOT EXISTS scheduled_tasks_resource_idx ON scheduled_tasks (resource_type, resource_id);
CREATE INDEX IF NOT EXISTS scheduled_task_executions_task_idx ON scheduled_task_executions (scheduled_task_id, started_at DESC);
CREATE INDEX IF NOT EXISTS scheduled_task_executions_team_id_idx ON scheduled_task_executions (team_id);
CREATE INDEX IF NOT EXISTS scheduled_backup_s3_storages_storage_idx ON scheduled_backup_s3_storages (s3_storage_id);
CREATE INDEX IF NOT EXISTS backup_s3_replicas_s3_storage_id_idx ON backup_s3_replicas (s3_storage_id);

-- git / integrations
CREATE INDEX IF NOT EXISTS git_sources_team_id_idx ON git_sources (team_id);
CREATE INDEX IF NOT EXISTS git_sources_app_installation_idx ON git_sources (app_id, installation_id);
CREATE INDEX IF NOT EXISTS git_source_setup_states_expires_at_idx ON git_source_setup_states (expires_at);
CREATE INDEX IF NOT EXISTS git_source_setup_states_source_id_idx ON git_source_setup_states (source_id);
CREATE INDEX IF NOT EXISTS gitlab_system_hooks_team_id_idx ON gitlab_system_hooks (team_id);
CREATE INDEX IF NOT EXISTS github_runner_configs_team_id_idx ON github_runner_configs (team_id);
CREATE INDEX IF NOT EXISTS github_runner_executions_team_id_idx ON github_runner_executions (team_id);
CREATE INDEX IF NOT EXISTS github_runner_executions_config_id_idx ON github_runner_executions (config_id);

-- misc lookups / cascades
CREATE INDEX IF NOT EXISTS server_metrics_team_id_idx ON server_metrics (team_id);
CREATE INDEX IF NOT EXISTS taggables_resource_idx ON taggables (resource_type, resource_id);
CREATE INDEX IF NOT EXISTS secret_audit_logs_team_created_idx ON secret_audit_logs (team_id, created_at DESC);
CREATE INDEX IF NOT EXISTS docker_cleanup_executions_team_id_idx ON docker_cleanup_executions (team_id);
CREATE INDEX IF NOT EXISTS server_proxy_configurations_team_id_idx ON server_proxy_configurations (team_id);
CREATE INDEX IF NOT EXISTS service_domains_team_id_idx ON service_domains (team_id);
CREATE INDEX IF NOT EXISTS service_domains_host_idx ON service_domains (host);
CREATE INDEX IF NOT EXISTS dns_zones_cloud_token_id_idx ON dns_zones (cloud_token_id);
CREATE INDEX IF NOT EXISTS managed_dns_records_cloud_token_id_idx ON managed_dns_records (cloud_token_id);
CREATE INDEX IF NOT EXISTS managed_dns_records_team_id_idx ON managed_dns_records (team_id);
CREATE INDEX IF NOT EXISTS ssl_certificates_server_id_idx ON ssl_certificates (server_id);
CREATE INDEX IF NOT EXISTS image_scans_deployment_id_idx ON image_scans (deployment_id);
CREATE INDEX IF NOT EXISTS image_scans_server_id_idx ON image_scans (server_id);
CREATE INDEX IF NOT EXISTS background_jobs_team_created_idx ON background_jobs (team_id, created_at DESC);
CREATE INDEX IF NOT EXISTS background_jobs_locked_until_idx ON background_jobs (locked_until) WHERE status = 'running';

-- +goose Down
DROP INDEX IF EXISTS background_jobs_locked_until_idx;
DROP INDEX IF EXISTS background_jobs_team_created_idx;
DROP INDEX IF EXISTS image_scans_server_id_idx;
DROP INDEX IF EXISTS image_scans_deployment_id_idx;
DROP INDEX IF EXISTS ssl_certificates_server_id_idx;
DROP INDEX IF EXISTS managed_dns_records_team_id_idx;
DROP INDEX IF EXISTS managed_dns_records_cloud_token_id_idx;
DROP INDEX IF EXISTS dns_zones_cloud_token_id_idx;
DROP INDEX IF EXISTS service_domains_host_idx;
DROP INDEX IF EXISTS service_domains_team_id_idx;
DROP INDEX IF EXISTS server_proxy_configurations_team_id_idx;
DROP INDEX IF EXISTS docker_cleanup_executions_team_id_idx;
DROP INDEX IF EXISTS secret_audit_logs_team_created_idx;
DROP INDEX IF EXISTS taggables_resource_idx;
DROP INDEX IF EXISTS server_metrics_team_id_idx;
DROP INDEX IF EXISTS github_runner_executions_config_id_idx;
DROP INDEX IF EXISTS github_runner_executions_team_id_idx;
DROP INDEX IF EXISTS github_runner_configs_team_id_idx;
DROP INDEX IF EXISTS gitlab_system_hooks_team_id_idx;
DROP INDEX IF EXISTS git_source_setup_states_source_id_idx;
DROP INDEX IF EXISTS git_source_setup_states_expires_at_idx;
DROP INDEX IF EXISTS git_sources_app_installation_idx;
DROP INDEX IF EXISTS git_sources_team_id_idx;
DROP INDEX IF EXISTS backup_s3_replicas_s3_storage_id_idx;
DROP INDEX IF EXISTS scheduled_backup_s3_storages_storage_idx;
DROP INDEX IF EXISTS scheduled_task_executions_team_id_idx;
DROP INDEX IF EXISTS scheduled_task_executions_task_idx;
DROP INDEX IF EXISTS scheduled_tasks_resource_idx;
DROP INDEX IF EXISTS scheduled_tasks_team_id_idx;
DROP INDEX IF EXISTS backup_executions_resource_idx;
DROP INDEX IF EXISTS backup_executions_scheduled_backup_id_idx;
DROP INDEX IF EXISTS scheduled_backups_volume_id_idx;
DROP INDEX IF EXISTS scheduled_backups_s3_storage_id_idx;
DROP INDEX IF EXISTS scheduled_backups_resource_idx;
DROP INDEX IF EXISTS scheduled_backups_team_id_idx;
DROP INDEX IF EXISTS s3_storages_team_id_idx;
DROP INDEX IF EXISTS deployments_queued_idx;
DROP INDEX IF EXISTS deployments_build_server_id_idx;
DROP INDEX IF EXISTS deployments_destination_id_idx;
DROP INDEX IF EXISTS deployments_server_id_idx;
DROP INDEX IF EXISTS environments_deploy_frozen_by_idx;
DROP INDEX IF EXISTS application_previews_team_id_idx;
DROP INDEX IF EXISTS additional_destinations_destination_id_idx;
DROP INDEX IF EXISTS volumes_team_id_idx;
DROP INDEX IF EXISTS service_components_team_id_idx;
DROP INDEX IF EXISTS services_destination_id_idx;
DROP INDEX IF EXISTS services_server_id_idx;
DROP INDEX IF EXISTS databases_destination_id_idx;
DROP INDEX IF EXISTS applications_docker_registry_id_idx;
DROP INDEX IF EXISTS applications_destination_id_idx;
DROP INDEX IF EXISTS servers_private_key_id_idx;
DROP INDEX IF EXISTS audit_logs_user_id_idx;
DROP INDEX IF EXISTS project_acl_project_id_idx;
DROP INDEX IF EXISTS project_acl_user_project_idx;
DROP INDEX IF EXISTS webauthn_sessions_expires_at_idx;
DROP INDEX IF EXISTS webauthn_sessions_user_id_idx;
DROP INDEX IF EXISTS password_reset_tokens_expires_at_idx;
DROP INDEX IF EXISTS auth_challenges_expires_at_idx;
DROP INDEX IF EXISTS auth_challenges_user_id_idx;
DROP INDEX IF EXISTS team_invitations_expires_at_idx;
DROP INDEX IF EXISTS team_invitations_team_id_idx;
DROP INDEX IF EXISTS sessions_current_team_id_idx;
DROP INDEX IF EXISTS sessions_expires_at_idx;
DROP INDEX IF EXISTS api_tokens_user_id_idx;
