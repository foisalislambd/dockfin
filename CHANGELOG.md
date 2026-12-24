# Changelog

All notable changes to Dockfin will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

Versioning: `X.Y.Z` in [VERSION.md](VERSION.md).
A push to `main` creates a GitHub Release and Docker tags only when that version is higher than the latest `vX.Y.Z` tag.
The same version, or a lower one, does not create a release. Git tag, GitHub Release, and Docker image tags share that `X.Y.Z`.

## [2.7.6] - 2026-12-24

### Added

- **Release assets:** every GitHub Release now carries the pinned
  `dockfin-<version>-install.sh`, the production
  `dockfin-<version>-docker-compose.yml`, and `checksums.txt`
  (SHA-256) so installs can be fetched and verified from the
  release page. A backfill workflow attaches the same assets to
  older releases.

### Changed

- Base Alpine image digest refreshed and the release-publishing
  action updated (Dependabot).

## [2.7.5] - 2026-12-24

### Changed

- **Dashboard header trimmed and responsive:** removed the health-summary
  line under the "Welcome" greeting; the greeting and quick actions now
  stack cleanly on small screens (actions in a two-column grid) and sit
  side by side on larger screens.

## [2.7.4] - 2026-12-24

### Changed

- **Dashboard redesigned** with a new structure: greeting with a
  one-line health summary and quick actions, one unified stats strip,
  a deploy-activity bar, projects and favorites as clean list rows,
  and a right rail with needs-attention, server usage (CPU/RAM/disk)
  and recent deployments. Light/dark and mobile layouts included.

## [2.7.2] - 2026-12-24

### Fixed

- **Installer upgrade died with `COMPOSE_FILE: unbound variable`**
  (regression in 2.7.1): the host-override unset removed a variable
  `seed_bootstrap_key` still uses under `set -u`, so an upgrade pulled
  the new image but never restarted the panel. The variable is now
  re-set unexported after the unset, and install-check guards it.

## [2.7.1] - 2026-12-24

### Security

- **Deep audit round 3 (auth/authz/MCP/dashboard, deploy/SSH/compose/
  routing/installer, store/crypto/backup/templates/scheduler).** Fixed
  env write responses echoing stored plaintext and unaudited bulk
  reveal, notification config arbitrary-key echo and secret wipe on
  partial update, managed-network join and compose isolation escapes,
  Caddy multi-host basic-auth bypass, service-domain claim adoption,
  public fork previews inheriting production secrets, secrets baked
  into images, installer upgrade path, cross-tenant volume access via
  explicit compose volume names, the APISIX template default admin
  key, database/S3 secrets in process argv, S3 endpoint re-validation,
  unconfined archive helpers, unconfirmed DB dump import, alert
  duplicate-fire across replicas, and delete/transfer orphans.

### Fixed

- **Per-unit service domains 404'd in Traefik** when two domains on
  the same unit (one without a port, one with the inferred port)
  created two Traefik services with no router-to-service link. Routes
  now merge and every router carries an explicit service label.
- **Instance backup could not be configured on a fresh install**:
  detection used `docker inspect`, but the panel container has no
  docker socket. Instance dump/restore now run `pg_dump`/`psql` over
  TCP from the panel (postgresql-client in the image), falling back
  to docker exec on host/dev installs.
- Saved notification webhook URL now shows a "Saved — leave blank to
  keep" state instead of looking unsaved; empty-compose and
  shared-variables deep links work; proxy/sentinel logs strip ANSI
  escapes and show a friendly empty state when not installed; servers
  page folds the secret-bundle import below the list and hides
  "Start proxy" while running; metrics, rollback, mobile tables,
  mobile settings pills, database connection info, and audit-log
  summaries are clearer; `GET /api/v1/projects` returns `[]` when
  empty; manual backup of a volume-less application is rejected up
  front instead of recording a failed execution.

## [2.7.0] - 2026-12-24

### Added

- **Coolify parity round.** Real per-unit compose routing (each unit its own
  domain/port/router for applications and services), .env bulk import/export,
  favorites, CPU/memory/container alert rules with delivery history, Gotify
  and ntfy notification channels, named-volume backup coverage,
  restore-from-S3, volume archive import, larger multipart database dump
  import, and English guides (getting started, deploy types, compose,
  domains/SSL, env/magic vars, database/volume import, backups, git
  auto-deploy, troubleshooting, migration from Coolify/nginx/manual VPS,
  AI agents with MCP) plus `docs/COOLIFY-PARITY.md`. Canvas is
  intentionally excluded.
- **UI/UX:** 1px borders, minimal shadows, domain generate appends,
  volume-remove confirmation, OS theme on first visit, mobile tables hide
  columns instead of sideways scroll.

## [2.6.1] - 2026-12-24

### Security

- **Deep audit round (MCP, auth, deploy, store, services, dashboard,
  installer).** Fixed member-to-destructive MCP privilege escalation and
  demoted-admin token scopes, MCP activity audit leak, password reset not
  revoking MCP tokens, CSRF origin checks, step-up for secret export/reveal,
  custom docker-option and destination-network escapes, compose host-file
  reads (`env_file`/`label_file`/config/secret `file:`), secrets in process
  argv, GitHub installation-token host leak, prepared compose secrets in
  list/get responses, known default credentials in templates, instance
  backup/restore wrong-container and tar symlink escapes, scheduler/job
  double-run races, dashboard cross-identity cache leak, and installer
  self-update permissions. See SECURITY_AUDIT.md.

## [2.6.0] - 2026-12-24

### Added

- **Full MCP server.** `POST /mcp` accepts dedicated scoped MCP tokens
  (`dfmcp_…`, read/write/deploy/destructive/admin scopes, expiry and
  revocation, shown once) alongside the existing session/API-token
  `POST /api/v1/mcp`. Tools now cover servers, projects, applications,
  databases, services, backups, deployments, scheduled tasks,
  notifications, teams, audit and system; destructive tools require
  `confirm=true`, calls are rate-limited per token and audited under the
  `mcp` category. `dockfin mcp` bridges stdio-only MCP clients to the
  HTTP endpoint. Sidebar **MCP** page manages tokens, shows copyable Claude Code/Cursor config, the tool catalog and recent agent activity. See `docs/MCP.md`.

## [2.5.2] - 2026-12-19

### Fixed

- **HTTPS login session cookies get the `Secure` flag behind Traefik
  panel HTTPS.** Traefik-terminated panel HTTPS now marks
  `dockfin_session` Secure (https `DOCKFIN_PUBLIC_URL` / production
  panel HTTPS, Host without `:8000`). `X-Forwarded-Proto` is honored
  only when `DOCKFIN_TRUST_PROXY=1`. Plain HTTP `:8000` and local dev
  stay without Secure. Production `install.sh` writes
  `DOCKFIN_PUBLIC_URL=https://<ip>` when panel HTTPS is enabled.
- **Application start/restart migrates pre-isolation containers onto
  their environment network (`dockfin-env-<uuid>`).** Pre-isolation
  apps are attached to the environment network (and detached from the
  shared ingress network when not proxy-exposed). Custom networks and
  host-mode containers are left alone.
- **Delete cleanup adds `--all` to Compose project `docker volume
  prune`** so named volumes are removed when the compose file is gone
  (project label filter keeps other stacks untouched).
- **OAuth first-account registration locks registration**
  (`SetRegistrationEnabled(false)`), matching password first-register.
- **Legacy in-panel auto-update enforces `updater.ValidateImage`
  allowlist.**

## [2.5.1] - 2026-12-17

### Fixed

- **Panel HTTPS is live from the install moment, before first
  register.** Previously the Traefik proxy only started when the first
  user registered (first-server bootstrap), so `https://<server-ip>/`
  was dead until then and the setup link was plain HTTP. The panel now
  bootstraps the proxy on boot over its existing SSH-to-host path
  (installer-seeded bootstrap key; still no docker.sock in the panel),
  the certificate sync retries every 30s until active, and the
  installer waits for the certificate and prints the warning-free
  `https://<ip>/register?setup=…` link (plain HTTP fallback with a
  clear note if issuance is pending, e.g. port 80 blocked). Existing
  installs: proxy already running is left untouched; first-register
  bootstrap finds it already up. Caddy-proxy installs still need
  Traefik for panel HTTPS (status shows the error).

## [2.5.0] - 2026-12-17

### Added

- **Panel HTTPS with a Let's Encrypt IP certificate.** The panel is now
  reachable at `https://<server-ip>/` with a publicly trusted
  certificate — no domain and no browser warning. Let's Encrypt issues
  IP-address certificates only under its shortlived profile (~160h), so
  Traefik gets a dedicated `letsencrypt-ip` resolver (profile
  `shortlived`, separate `acme-ip.json` storage, SAN-only CSR) and
  renews automatically; Dockfin keeps the route and Traefik's default
  certificate synced (browsers send no SNI for IP literals) and shows
  status, issuer, and expiry in Settings → Panel HTTPS with an
  enable/disable toggle and a renew/re-sync button. A configured panel
  domain keeps using the classic resolver. Plain HTTP on :8000 stays
  available as a fallback, so a certificate problem can never lock you
  out. Enabled by default in production (`DOCKFIN_HTTPS_ENABLED=0` to
  opt out; `DOCKFIN_PUBLIC_IP` overrides IP detection — NAT setups need
  ports 80/443 reachable at that IP). Existing installs: the proxy
  restarts once on first sync to gain the new resolver. Verified on a
  real VPS against Let's Encrypt staging and production, including an
  app deploy through the same proxy.

## [2.4.2] - 2026-12-17

UX fixes from the v2.4.1 real-VPS browser test, plus the installer and
catalog fixes that landed after 2.4.1 (PR #41). No new migrations.
Existing installs on the auto-update channel pick this up through the
updater helper — its first real self-update cycle.

### Fixed

- **Live app no longer reads as a stuck deploy.** The post-deploy image
  scan (Syft/Grype) ran after the container was already up but before
  the deployment was marked finished, so a running app showed
  "In Progress" + "Cancel deploy" for minutes. Advisory scans (gate
  off/warn, the default) now run as a background job and the deployment
  finishes as soon as the app is live; only the blocking gate still
  scans synchronously. While a scan runs, the overview shows the app's
  Running status with a separate "Scanning image…" note, and the
  deployment list labels the stage "Image scan".
- **Settings version digits.** "Running 2.4.2" no longer renders with
  spaced digits (`2 . 4 . 2`) from the monospace font.
- **Updater helper check/fix buttons.** Settings → Updates now shows the
  updater helper state live (Healthy / Unreachable / Not configured)
  with **Check now** and **Update now** buttons. Update now triggers an
  immediate update through the helper (instance-admin + step-up,
  single-flight). If the helper is down, the panel shows the exact
  repair command with a copy button — it cannot restart the helper
  itself, by design it has no Docker socket.
- **Mobile resource pages.** Application/service/server pages opened on
  the full settings menu with content below the fold. On small screens
  the menu is now a horizontal scrollable tab bar and content comes
  first; desktop is unchanged.

- **Delete actually removes containers from the server.** Compose-based
  applications were orphaned on delete (only the single-container name
  was removed): cleanup now runs compose down plus a project-label
  sweep, removes custom/candidate container names, the per-app BuildKit
  builder, and fan-out copies on additional destinations; services and
  previews get the same label sweep when their compose file is gone.
  A deployed resource whose server record was deleted first no longer
  silently DB-deletes — cleanup fails visibly in Pending deletions with
  Retry/Forget, and deleting a server that still has resources is
  refused until they are deleted. Delete stays on the SSH path; the
  updater helper/socket-proxy does not affect it.
- **Installer port preflight.** `scripts/install.sh` now refuses to run
  when port 8000 is held by something other than the Dockfin compose
  panel (e.g. a host dev panel backed by the dev Postgres), instead of
  failing to bind or silently coming up on the stale production
  database. It also generates `DOCKFIN_METRICS_TOKEN` on upgrade for
  older `.env` files, and no longer tells upgrading operators to
  "register NOW" when a setup token is first added to an existing
  install. Found during the v2.4.1 real-VPS upgrade test.
- **Catalog categories.** The New Resource category dropdown no longer
  shows raw comma lists (`database,observability,developer-tools`) or
  case duplicates (`Networking` vs `networking`, `RSS`); categories are
  normalized and multi-category templates match each of their
  categories. Template headers for EMQX/FreshRSS/Linkding/Miniflux
  normalized to lowercase slugs.

## [2.4.1] - 2026-12-17

Socket-proxy release: closes residual risk #1 from 2.4.0 (see
[SECURITY_AUDIT.md](SECURITY_AUDIT.md)). No new migrations.

### Security

- **Docker socket removed from the panel.** The panel container no
  longer mounts the host Docker socket (`docker.sock`) or the host
  install directory, so a panel compromise alone is no longer
  host-root-equivalent through the socket.
- **Dedicated updater helper.** Self-update moves to a new
  internal-only `dockfin-updater` service (the same image, run as
  `dockfin updater`). It alone holds the Docker socket, publishes no
  port, and is reachable only on the internal compose network. Every
  request must present the shared secret `DOCKFIN_UPDATER_TOKEN`, and
  the helper enforces a strict image allowlist: it will only
  `docker compose pull` / `up` the Dockfin image itself — no arbitrary
  images, containers, commands, or compose files. Compromise of the
  updater, or of its token, remains host-root-equivalent; the token is
  a host-root-grade secret. An account that can deploy to the host is
  still effectively host root via SSH deploys — that boundary is
  unchanged.
- **Auto-update keeps working** through the helper. If the helper is
  down or unreachable, Settings shows a visible failed update status
  instead of silently doing nothing.

### Upgrade notes

- **Re-run the installer once** from the v2.4.1 tag
  (`curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.4.1/scripts/install.sh | sudo bash`).
  It rewrites compose without the socket/install-dir mounts on the
  panel, adds the `dockfin-updater` service, and generates
  `DOCKFIN_UPDATER_TOKEN` in `/data/dockfin/.env` if missing. Until you
  re-run it, an old install keeps the legacy socket mount and the
  legacy self-update path still works — but so does the old risk.
  Auto-update on the new compose needs the helper running.
- **`.env` gains a secret.** `DOCKFIN_UPDATER_TOKEN` (shared by panel
  and updater) is host-root-equivalent: keep `.env` secret, and keep
  the encrypted off-server `.env` backup current.
- **Manual update fallback** (helper down, or you prefer it): re-run
  the installer from the newer release tag, or edit the pinned image
  tag in `/data/dockfin/docker-compose.yml` and run
  `cd /data/dockfin && docker compose pull && docker compose up -d`.

## [2.4.0] - 2026-12-15

Residual-risk release: closes most of the ranked residuals left open by
2.3.0 (see [SECURITY_AUDIT.md](SECURITY_AUDIT.md)). No new migrations are
required by this release itself.

### Security

- **Panel runs non-root.** The panel process drops to uid/gid 10001 with
  all capabilities dropped, `no-new-privileges`, and a read-only rootfs
  (tmpfs `/tmp`). The host's `/root/.ssh` is no longer mounted into the
  panel: the installer pre-authorizes the bootstrap key on the host and
  seeds it into the data volume. `docker.sock` is still mounted for
  self-update and remains host-root-equivalent — see residual risks.
- **Per-environment network isolation.** Every environment gets its own
  Docker network (`dockfin-env-<uuid>`); databases and non-exposed stack
  services live there only, never on the shared ingress network. Only
  proxy-exposed containers join the shared network (Traefik destinations
  can route environment-only). Same-environment app-to-database DNS by
  container name is unchanged. User compose can no longer join another
  environment's network, alias a managed network name, or use
  `network_mode: container:<victim>`.
- **Backup encryption at rest.** New database, volume, and instance
  backups are streamed through AES-256-GCM with a per-file data key
  (authenticated, truncation/tamper-evident, bounded memory); encryption
  failure deletes the plaintext and fails the backup. S3 replicas only
  ever hold ciphertext. Legacy plaintext backups still restore.
  Stored secrets move to a v2 HKDF-derived envelope on next write, and
  `DOCKFIN_MASTER_KEY_OLD` (comma-separated, decrypt-only) enables
  master-key rotation.
- **Step-up re-authentication.** Sensitive actions (passkey and API-token
  management, instance settings/OAuth/backup, TOTP setup) require a
  password or TOTP check within the last 10 minutes; the dashboard
  prompts and retries once. API tokens cannot pass step-up — use a
  browser session. OIDC account linking now requires an explicit
  `email_verified=true` claim, password reset revokes API tokens, and
  auth throttles/TOTP guards can be shared across replicas with
  `DOCKFIN_RATE_LIMIT_STORE=postgres`.
- **Build isolation.** Builds run on a per-app BuildKit builder (pinned
  by digest, dedicated build network, CPU/memory/pids limits; PR previews
  get a separate builder), so layer and cache-mount caches are no longer
  shared between tenants. Railpack is pinned (v0.46.1) and
  checksum-verified instead of installed via `curl | bash`; an unpinned
  railpack already on a host is replaced.
- **Supply chain.** GitHub Actions are pinned to commit SHAs; base and
  compose images are pinned by digest; release images are cosign-signed
  (keyless) with SBOM and provenance attestations on both registries.
  The installer installs Docker from Docker's apt repository with a
  pinned GPG fingerprint (no `get.docker.com | sh`), defaults to the
  pinned `2.4.0` image tag instead of `latest`, and verifies the image
  signature when cosign is present on the host. Dependabot proposes
  weekly bumps for Actions, Docker digests, npm, and Go modules.
- **Template image pins.** 247 floating template image references are
  pinned to version tags (digest-verified where possible); the remaining
  47 are allowlisted with reasons in
  `templates/image-pin-allowlist.txt`, and the catalog test now fails on
  any new unpinned image. The website's transitive `css-what` is updated
  past its advisories.

### Upgrade notes

- **Re-run the installer once** from the v2.4.0 tag
  (`curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.4.0/scripts/install.sh | sudo bash`).
  It rewrites compose with the hardened panel (non-root, caps, read-only),
  removes the host SSH mount, seeds/pre-authorizes the bootstrap key
  (an existing panel key is never overwritten), and pins the image tag.
  A plain `docker compose pull && up -d` on the old compose still works —
  the new image migrates `/data` ownership to uid 10001 on first start —
  but the old mounts stay until the installer is re-run, and creating a
  new self server can fail until then. `DOCKFIN_RUN_AS_ROOT=1` exists as
  a debugging escape hatch only.
- **The installer is pinned now.** `docker compose pull` only refreshes
  the pinned tag; upgrade by re-running the installer from the newer
  release tag (or with `DOCKFIN_VERSION=<newer>`). On hosts with cosign
  installed, pinning a pre-signing release fails verification unless
  `DOCKFIN_SKIP_COSIGN_VERIFY=1` is set. On non-Debian/Ubuntu hosts
  without Docker, the installer now stops with manual-install
  instructions instead of running `get.docker.com`.
- **Network isolation applies on redeploy.** Existing apps, databases,
  and stacks stay on the shared network until their next deploy/start;
  each redeploy moves them to their environment network with no downtime
  beyond the normal container recreate. Redeploy anything sensitive
  first.
- **Old backups stay plaintext** until re-run or deleted, and an S3
  replica step for a legacy plaintext backup now fails until that backup
  is re-run (replicas must be ciphertext). Losing `DOCKFIN_MASTER_KEY`
  now also makes encrypted backups unrecoverable — keep an encrypted
  off-server copy of `.env`.
- **Expect step-up prompts** for sensitive settings after 10 minutes;
  OAuth-only accounts without TOTP must sign in again for those actions.
- Template installs may now pull a pinned version instead of `latest`
  (in most cases the identical digest; a few are the newest stable tag).


## [2.3.0] - 2026-12-15

Production security audit release. A line-by-line review of the API, store,
deploy path, dashboard, installer, and template catalog; the fixes below
land together with migrations `00046`–`00048`. See
[SECURITY_AUDIT.md](SECURITY_AUDIT.md) for the fixed list and the residual
risks that remain.

### Security

- **Cross-tenant / IDOR.** Store writes verify team ownership of every
  referenced resource and scope (env vars, shared vars, S3/DNS/git
  references, bundle imports); audit rows are strictly team-scoped; a
  deployment lookup failure no longer fails another tenant's deployment;
  scheduled-task container names are ownership-checked before exec;
  storage mounts cannot reach `/data/dockfin`, system trees, or
  `docker.sock`; terminal sessions attach per user, not per team.
- **Instance admin.** New `users.is_instance_admin` (migration `00047`):
  the first registered user becomes instance admin, existing installs are
  backfilled from the oldest team owner, and the last admin cannot be
  revoked. Instance settings, OAuth providers, API allowed IPs,
  registration, and instance backup/restore require it server-side; the
  dashboard gates those sections on `is_instance_admin` from `/auth/me`
  instead of the current team's role (Docker registries stay team-scoped).
- **Domain claims.** Migration `00047` adds `domain_claims`; hostnames are
  claimed globally and transactionally, so two tenants cannot route the
  same host on a shared proxy.
- **First registration.** A fresh install requires the one-time setup
  token the installer generates into `/data/dockfin/.env`
  (`DOCKFIN_SETUP_TOKEN`) and prints once. Until the first user registers,
  reaching the panel is no longer enough to claim the instance.
- **Secrets at rest and in transit.** Sentinel/Cloudflare/log-drain
  secrets and invitation tokens are stored encrypted or hashed
  (migrations `00047`/`00048` keep pending invite links working); recovery
  codes are single-use under concurrency; backup dumps are `0600`;
  log redaction covers DSNs, tokens, cookies, and PEM blocks; the session
  token is no longer returned in JSON; env reveal requires manage access.
- **Compose and template hijack.** User compose can no longer keep
  `traefik.*` labels, `container_name`, external volumes/networks/secrets,
  or `include:`/`extends:` escapes; template default credentials
  (MinIO, Palworld, Dify, Mosquitto, LibreChat) are generated secrets now;
  28 `# ignore: true` templates are hidden from the catalog (408 listed,
  existing services from them keep working); every shipped template is
  validated by a catalog test.
- **SSRF.** Numeric-IP forms (`2852039166`, `0xa9fea9fe`, `127.1`, octal)
  are parsed as `inet_aton` would and blocked where they resolve to
  metadata/link-local/reserved addresses; notification webhooks ignore
  proxy environment variables so the dial policy cannot be voided;
  Hostinger's token only goes to the exact provider host.
- **Dashboard.** Monaco and fonts are served locally — the panel no longer
  loads code or fonts from a CDN. Open-redirect, unencoded-ID, stale
  cross-resource state, unmasked-secret, and fail-open confirmation bugs
  are fixed; instance restore requires typing `RESTORE`.
- **Installer and CI.** `.env` is created `0600` with no race window and
  tightened on upgrade; image/dir/port/IP inputs are validated; an
  unhealthy install exits non-zero; dev Postgres/Redis bind loopback only;
  workflows run with least-privilege tokens and release verification runs
  the integration tests against a real Postgres. Multi-arch
  (`linux/amd64`, `linux/arm64`) images are published.

### Changed (breaking)

- API tokens can no longer manage credentials (password, TOTP, passkeys,
  API tokens themselves) — those endpoints require a browser session.
- Creating an API token with empty abilities is rejected instead of
  silently granting `*`.
- A hostname can be claimed by only one resource instance-wide; saving a
  duplicate domain now conflicts (see upgrade notes).
- Custom Traefik labels and raw Docker options in user compose are
  restricted; host-shell features (pre/post-deploy commands without a
  container, custom build/start commands, privileged/host-volume compose)
  require team owner/admin instead of member.
- Fresh installs need the setup token for the first registration (above).
- Login/register responses no longer contain the session token; clients
  must use the cookie.
- Production boot fails on a weak/placeholder master key, a missing
  `DOCKFIN_DATABASE_URL`, or a public database host without TLS.
- Notification webhooks ignore `HTTP(S)_PROXY` (the SSRF dial policy was
  meaningless through a proxy); fork preview deploys fail closed when the
  fork provenance is unknown; scheduled backups run at most hourly.
- Database start refuses empty passwords and reserved env that disables
  auth (for example `POSTGRES_HOST_AUTH_METHOD=trust`).

### Upgrade notes

- Back up the control-plane database and `/data/dockfin/.env` first.
  Migrations `00046` (indexes), `00047` (instance admin + domain claims),
  and `00048` (hash pending invitation tokens) apply on `serve`.
- **Instance admin** is backfilled as the oldest team owner. If that is
  not who should run the instance, promote the right user and demote the
  other after upgrading; team owner/admin alone no longer edits instance
  settings.
- **Duplicate domains** claimed by two resources must be deduplicated:
  the second save of a duplicated hostname will conflict until one side
  is renamed.
- **Existing ClickHouse databases stay passwordless.** The password was
  never applied before this release, and ClickHouse only reads
  `CLICKHOUSE_PASSWORD` when initializing an empty data directory, so
  upgrading alone does not set it. Fix each existing ClickHouse database:
  read its password from the database page in Dockfin, then either set it
  in place — `docker exec -it <container> clickhouse-client --query
  "ALTER USER default IDENTIFIED BY '<password>'"` — or, if the default
  user is config-defined and read-only, dump the data, delete the
  database's data directory, restart it (the password is applied on
  init), and restore the dump. Until then, do not publish its port.
  New ClickHouse databases get the password from the start. Empty-password
  Redis/KeyDB/Dragonfly are likewise refused at start now.
- **Setup token:** only fresh installs get one; the installer prints it
  and the first registration must present it. After registering, remove
  `DOCKFIN_SETUP_TOKEN` from `.env` if you like — it gates nothing once a
  user exists.
- **Template images are still largely unpinned:** 256 of 912 service
  images use `:latest` or no tag. Pinning them needs upstream version
  choices and is tracked as residual risk, not done in this release.

## [2.2.0] - 2026-11-26

### Fixed

- A background job whose worker died on the last attempt now marks the resource failed. Deletions get `delete_error` so the dashboard can offer Retry, and start/stop/restart leave `error` instead of staying on `stopping`, `starting`, or `restarting`
- Domain normalization drops hosts with spaces, newlines, `..` path segments, or a non-numeric port such as `javascript:alert(1)`, and the API rejects those values
- Project-limited members no longer see other projects, deployments, or resource counts on the overview
- Freezing or unfreezing an environment no longer fails with a uuid/text SQL error
- An incomplete server bundle returns 400 instead of 500
- S3 endpoints, Hostinger bases, and git remotes reject metadata hosts, link-local addresses, and shell metacharacters
- GitHub runner docker arguments reject flag-like images and paths that contain `..`, a colon, or a NUL
- Env files skip illegal keys and round-trip quoted backslashes
- A GitLab system hook body of `null` is rejected instead of panicking
- Git remotes reject shorthand that is a path, an IP, or a metadata address written with a leading zero (`0169.254.169.254`)
- `dfin apps create --build-pack` sends the build pack
- Cloning an application keeps its preview flag
- The new-project description is optional, so Create submits when only the name is filled
- Register, reset, and two-factor fields are labelled for assistive tech. List and settings pages announce load failures. Fleet and audit tables can be focused when they scroll
- `ParseRepo` no longer rewrites `https://` URLs when it converts `git@host:path`
- Environment variable names with spaces, newlines, or a leading digit are rejected
- An application domain that is a metadata address is rejected
- Traefik labels skip a domain that is not a hostname
- A container backup path containing `..` is rejected
- A short application id no longer panics the backup filename

### Added

- Every API route is classified in `internal/httpapi/testdata/authz_routes.txt`. A new route fails CI until that file is updated
- Fuzz targets for env files, runner docker args, webhook signatures and payloads, HTTP URL checks, and git remotes
- Vitest and React Testing Library for forms, API errors, and deletion retry/forget. Playwright with axe covers the signed-in pages
- CI runs staticcheck, gosec, govulncheck, and `npm audit`

### Changed

- The dashboard follows ZenPanel's admin tokens: 2px borders in gray-200 (`#e4e7ec`, dark gray-800 `#1d2939`), brand `#465fff`, Outfit, 18px navigation icons at stroke 2.5, and the same card, button, and field sizes. Error and success text keep the darker shades ZenPanel uses for contrast
- Dialogs trap keyboard focus, restore it on close, and name the close button. Forgetting a failed cleanup uses the in-app confirm dialog
- Deleting an application, service, database, or preview hides it immediately and returns `202`. A background job removes containers, files, and networks, then deletes the row. A failed cleanup stays on the dashboard with Retry and Forget anyway. Start, stop, and restart return as soon as the action is queued and the status shows stopping, starting, or restarting until the job finishes
- Deploy, start, stop, and restart are refused while one of those actions is still in progress

## [2.1.0] - 2026-11-07

### Added

- Durable background jobs for on-demand image scans, Docker cleanup, and instance backups. `GET /api/v1/jobs`, `GET /api/v1/jobs/{id}`, and `POST /api/v1/jobs/{id}/cancel`. The worker claims with `FOR UPDATE SKIP LOCKED`, retries with backoff, and drops a job after three attempts. `dfin jobs` shows the same queue
- `GET /ready` for process readiness (database ping)
- Project grants now cover environment variables (including reveal), resource create, scheduled tasks, deployment cancel, resource moves, deploy-by-id for a signed-in member, and the MCP tools

### Changed

- On-demand scans, Docker cleanup, and “Run backup now” return `202` and finish in the job worker. The dashboard waits for the job and shows the error
- Production (`DOCKFIN_ENV` other than development) refuses `GET /metrics` unless `DOCKFIN_METRICS_TOKEN` is set. Development still serves metrics without a token
- `DOCKFIN_PUBLIC_URL` must be an absolute `http` or `https` URL or the process refuses to start
- A deployment is claimed only while it is still `queued`, so two workers cannot both start it
- Git tree scans and registry tag lookups from the control plane use the same private-network block as notification webhooks
- The website workflow uses one Pages concurrency group so two pushes to `main` cannot sit on the same GitHub Pages deployment slot
- Dashboard actions that previously swallowed failures (server validate, proxy start, API token pause/roll/revoke, GitLab hook delete, vulnerability dismiss, certificate regenerate, server export, proxy config delete) now show the error

### Security

- See [SECURITY_AUDIT.md](SECURITY_AUDIT.md) for the 2.1.0 review: project-scope bypasses, control-plane SSRF, metrics exposure, and the checks that were already sound

### Included from main after v2.0.0

These shipped on `main` after the v2.0.0 tag and are part of 2.1.0.

- Newer image tags for a scanned image: patch and line candidates, registry digests when the registry returns them, and a confirmed UPGRADE or REBUILD that deploys the application
- Same-instance server transfer moves applications, services, and databases with the server. A shared project is split. Type MOVE to confirm
- Image vulnerability scans with Syft and Grype on the server that holds the image, stored findings, an on-demand scan, and a deploy gate (off, warn, or block)
- Passphrase-encrypted server bundles that move the private key, environment variables, shared variables, and database credentials to another Dockfin
- Swarm stacks for Caddy and Traefik, with the maintenance page running as a Swarm service
- Project access for members: every project, or view / deploy / manage on chosen projects. Owners and admins are not scoped. Hidden projects return 404
- Passkeys (WebAuthn) for registration and sign-in. Two-factor authentication still runs when it is enabled. The relying party is `DOCKFIN_PUBLIC_URL`
- Hostinger: validate a token, list KVM plans and virtual machines, link an existing VPS, or purchase one after typing `PURCHASE`. Purchase charges the Hostinger account
- GitLab system hooks for push and merge request events, matched to applications by `path_with_namespace`
- Repository smart scan that suggests dockerfile, railpack, static, or compose from the git tree
- CloudWatch log drains through the existing Vector container
- Docker attach on the terminal (`docker logs` then `docker attach`, detach with Ctrl-p Ctrl-q)
- Fleet page with the latest CPU, memory, and disk sample per server
- Metadata export and import that does not include the private key
- Caddy maintenance page and unknown-host catch-all, using the same nginx page as Traefik
- `dfin fleet`, `dfin scan`, and `dfin transfer`
- Traefik maintenance page for applications and services. Containers keep running. Caddy serves the same page from its Caddyfile
- Permanent (301) www redirects for applications and service domains. Temporary (302) stays the default
- Container file browser for applications, services, and databases: list, read, write, mkdir, and delete text files up to 512 KiB
- Redis, KeyDB, and Dragonfly `FLUSHALL`, confirmed in the API
- API token pause, resume, and roll. A paused token cannot authenticate
- Server health checks for reachability (alert after two failures, and again when it recovers), disk use, an outdated Traefik image, and pending OS patches. The same events were already selectable in Notifications
- Optional commit SHA and message on deployment emails
- Traefik catch-all for unknown hosts (503, or a redirect). Existing servers stay off so an upgrade does not change the edge
- Detect the instance public IPv4/IPv6 from Settings
- `dfin` commands: `tokens`, `maintenance`, `files`, `flush-cache`, and `server-health`
- Queryable audit log for owners and admins: auth, deploys, rollbacks, freezes, settings, member and role changes, and resource create/delete. Filter and paginate `GET /api/v1/audit-logs`. Retention is `DOCKFIN_AUDIT_RETENTION_DAYS` (default 90, `0` keeps rows). Unknown sign-in attempts are stored without a team and shown to every owner and admin
- `PATCH /api/v1/team/members/{userID}` changes a member role. The last owner cannot be demoted
- Optional `DOCKFIN_METRICS_TOKEN`. When set, `GET /metrics` requires `Authorization: Bearer`. Unset keeps the endpoint public
- `DOCKFIN_RATE_LIMIT_STORE=postgres` shares the rate-limit budget across API replicas. The default remains the in-process window, which is also the fallback if Postgres cannot answer
- `dfin` resource commands for servers, projects, environments, applications, services, databases, env vars, and service domains, plus `--json` and `logs --follow`
- Live deploy progress on the deployment page (replayed log history, stage chips, failure text, one-click rollback) and a Content-Security-Policy that still allows the dashboard, Google fonts, and the web terminal
- `scripts/e2e-smoke.sh` boots Postgres, migrates, and exercises health, CSP, metrics auth, register, and the audit log
- Team pulse at `GET /api/v1/overview`: fleet counts, the last 7 days of deploys, queue depth, recent deployments, frozen environments, and attention items (failed deploys, unhealthy resources, failed backups)
- Environment deploy freeze. New application, service, preview, webhook, MCP, and rollback deploys are refused until an owner or admin unfreezes the environment. Owners and admins can override one manual deploy. Webhooks are skipped instead of retried. Restarts, stops, and scheduled commands keep running
- Dashboard, environment, application, and service screens for the pulse and the freeze
- OpenAPI 3.1 generated from the live router, served at `/openapi.json` and `/api/v1/openapi.json`, with an HTML index at `/api/docs`. `packages/openapi/openapi.yaml` is checked in and a test fails when it drifts
- Global per-IP rate limit plus tighter auth, webhook, and sentinel buckets. `429` responses include `Retry-After`
- Prometheus metrics at `GET /metrics` (`dockfin_http_requests_total`, duration sum, in-flight) and structured request logs
- `dfin` commands for freeze, unfreeze, overview, rollback, and service deploy. Commands exit non-zero on HTTP errors
- Home checklist when the team has no projects yet
- Notification event `deploy_freeze` when an environment is paused

### Changed

- New notification channels include `deploy_freeze` in their default event list. Existing channels keep their saved selection until you opt in
- Deployment list endpoints no longer return log payloads. Open a deployment to read its logs
- Project and environment lists compute emptiness in a single query
- `/health` includes the running version
- `dfin` exits 1 when the API returns an HTTP error

### Security

- API responses send `X-Content-Type-Options: nosniff`, `Referrer-Policy`, `X-Frame-Options: SAMEORIGIN`, and a Content-Security-Policy
- Panics return the same JSON error shape as other API failures
- Per-IP rate limits on the whole API, with tighter windows for auth and webhooks. The existing failed-login throttle still applies

## [1.0.0] - 2026-07-31

### Added

- Go control plane (`dockfin serve` / `migrate`) with Chi HTTP API
- React + Vite dashboard (auth, servers, projects, apps, databases, services)
- PostgreSQL schema via Goose migrations (embedded)
- SSH pool with host-key TOFU / fingerprint persistence
- Deploy pipeline: dockerfile, dockercompose, dockerimage, railpack, static
- Deployment queue with cancel, concurrency limits, SSE logs, rollback
- Env vars + shared env resolution at deploy time
- Git webhooks with HMAC verification and PR preview hooks
- Managed database start/stop over SSH; S3 / scheduled backup APIs
- One-click service catalog loader (Coolify-compatible compose templates)
- Notifications (Discord / Slack / webhook) on deploy finish/fail
- `dfin` CLI (`health`, `apps`, `servers`, `deploy`, `logs`)
- `scripts/install.sh` and `scripts/vps-oneclick-test.sh`
- Release pipeline: tagged `vX.Y.Z` → GHCR images + GitHub Release (same version)
- Open-source project docs (CONTRIBUTING, SECURITY, CODE_OF_CONDUCT, SUPPORT)

### Security

- Argon2id password hashing; AES-256-GCM secret box for keys and env values
- Session cookies + bearer tokens; webhook signature verification when configured
