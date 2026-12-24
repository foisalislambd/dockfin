# Coolify parity matrix

How Dockfin compares to Coolify, area by area. Status meanings:
**Have** = comparable or better, **Partial** = exists with gaps noted,
**Missing** = not built yet, **Excluded** = intentionally not part of Dockfin.
The detailed checklist is [FEATURES.md](FEATURES.md).

| Area | Status | Notes |
|---|---|---|
| Install / self-host | Have | One-command install, pinned image, panel HTTPS on IP or domain |
| Servers over SSH | Have | Keys, validation, destinations, jump hosts, cloud provisioning (Hetzner/DO/Vultr) |
| Proxy | Have | Traefik or Caddy, per-server; dynamic configs, catch-all, maintenance page |
| Projects / environments | Have | Clone, move, freeze deploys, shared variables per scope |
| Applications | Have | Dockerfile, Compose, image, Railpack, static; rollback, queue, SSE logs |
| Git sources | Have | GitHub App, deploy keys, public repos; GitLab/Gitea/Bitbucket webhooks |
| Auto-deploy on push | Have | Webhook + HMAC, `[skip ci]`, GitHub App events |
| Preview deployments | Have | PR previews, URL template, preview env vars, close cleanup |
| Domains + SSL (apps) | Have | Multiple domains, generate free domain (appends), DNS check, www/301, force HTTPS |
| Domains per service container | Have | Per-unit domain, port, force HTTPS, www, noindex, DNS check |
| Env vars | Partial | Runtime/buildtime/build-secret/literal/multiline/lock, preview scope, required-value blocking. No bulk paste/.env import form yet — CLI import is documented |
| Magic variables | Have | `SERVICE_URL/FQDN/USER/PASSWORD_*` filled at deploy |
| Shared variables | Have | Team/project/environment/server scopes, `{{scope.KEY}}` references |
| Secret managers | Have | Doppler, Infisical, Vault references resolved at deploy |
| Databases | Have | PostgreSQL, MySQL, MariaDB, MongoDB, Redis, KeyDB, Dragonfly, ClickHouse, SQLite |
| Database backups | Have | Scheduled, S3 (multiple destinations), restore, import |
| Database import | Partial | Multipart upload up to 2 GiB with format validation; restore-from-S3 supported |
| One-click services | Have | Hundreds of Compose templates with magic variables |
| Persistent volumes | Have | Editable file/dir/bind mounts for apps and DBs; Compose volumes listed read-only (edit YAML) |
| Healthchecks | Partial | Full form for applications; services use Compose `healthcheck:` YAML, databases use the engine image healthcheck — status shown, no form yet |
| Scheduled tasks | Have | Cron commands in containers, run now, history |
| Notifications | Have | Email, Discord, Telegram, Slack, Pushover, webhook; per-event matrix, test send |
| Backups (volumes/services) | Have | Run/schedule/restore, S3 copies |
| Instance backup | Have | Export/restore of the control plane |
| Teams / roles / invitations | Have | Team switcher, project ACLs, audit log |
| Auth | Have | 2FA (TOTP), passkeys, OAuth providers, API tokens with abilities |
| Terminal / files | Have | Browser terminal per resource/server, container file browser |
| Metrics | Partial | Live CPU/memory/disk, fleet view, traffic analytics; history is short-lived, no long-range charts yet |
| Search | Partial | Cmd/Ctrl-K global search across resources; no actions/recents/favorites yet |
| Tags | Have | Attach per resource, tag browser, search |
| API / CLI | Have | REST + OpenAPI, `dfin` CLI |
| MCP for AI agents | Have | Scoped tokens, 75 tools, destructive confirmation, audit — beyond Coolify |
| Image vulnerability scans | Have | Syft/Grype after deploy and on demand, instance policy |
| GitHub Actions runners | Have | Self-hosted runners per server with isolation |
| Canvas (visual board) | Excluded | Intentionally not part of Dockfin |
| Hosted subscription / billing | Excluded | Dockfin is self-hosted only; no hosted plan to mirror |
| i18n / translations | Missing | Panel and docs are English-only. Coolify is also effectively English-only, so this is parity-neutral today; neither has a translation system to match |

## Known gaps worth knowing

- Bulk env editing (paste a whole `.env` in the panel) is the biggest
  daily-use gap; use the [CLI import](environment-variables.md#import-a-env-file).
- Database import through the panel is small-file only; large dumps restore
  over SSH ([guide](database-import-restore.md)).
- Service/database healthchecks have no form yet (YAML / built-in instead).
- Metrics history is not persisted long-term.

Found a parity gap not listed here? Open an issue with the Coolify feature
name and how you use it.
