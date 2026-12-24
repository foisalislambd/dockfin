<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="apps/web/public/brand/dockfin-logo.png">
    <img src="apps/web/public/brand/dockfin-logo-light.png" alt="Dockfin" width="220" />
  </picture>
</p>

<h1 align="center">Dockfin</h1>

<p align="center">
  <strong>Deploy apps on your own servers.</strong><br />
  A self-hosted control plane for Docker over SSH — dashboard, API, and CLI in one place.
</p>

<p align="center">
  <a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/badge/license-MIT-blue" /></a>
  <a href="VERSION.md"><img alt="Version 2.7.6" src="https://img.shields.io/badge/version-2.7.6-6E56CF" /></a>
  <img alt="Go 1.26" src="https://img.shields.io/badge/go-1.26-00ADD8?logo=go&logoColor=white" />
  <img alt="React 19" src="https://img.shields.io/badge/react-19-149ECA?logo=react&logoColor=white" />
  <img alt="PostgreSQL" src="https://img.shields.io/badge/postgres-16-336791?logo=postgresql&logoColor=white" />
  <a href="https://github.com/foisalislambd/dockfin/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/foisalislambd/dockfin/actions/workflows/ci.yml/badge.svg" /></a>
</p>

<p align="center">
  Website: <a href="https://dockfin.foisal.org">dockfin.foisal.org</a>
  ·
  Images: <code>ghcr.io/foisalislambd/dockfin</code>
  ·
  <a href="https://hub.docker.com/r/foisalislambd/dockfin">Docker Hub</a>
</p>

---

Dockfin is a central control plane. The browser talks to a Go API; the API keeps desired state in PostgreSQL and runs builds and lifecycle actions on your servers over SSH. There is no long-lived deploy agent on the target machine. One production image serves both the API and the dashboard.

<p align="center">
  <img src="docs/screenshots/demo.gif" alt="Dockfin demo: install, sign in, dashboard, deploy, domains, env import, catalog, MCP and panel HTTPS" width="960" />
</p>

<p align="center">
  <a href="docs/screenshots/demo.mp4">Watch the MP4</a> (about 90 seconds)
</p>

The clip is a real v2.7.6 panel: the one-command install with HTTPS on the server IP, sign-in, the dashboard, a project with a running application, database, and service, a live redeploy with streaming logs, domains, `.env` import, the one-click catalog, the MCP page for AI agents, and panel HTTPS with self-update in Settings.

## Features

- **Accounts and teams.** Register, session cookies, bearer tokens, TOTP two-factor authentication, passkeys, invitations, and API tokens with abilities.
- **Servers over SSH.** Hosts, Docker destinations, Traefik or Caddy as the proxy, and a browser terminal.
- **Projects and environments.** Group applications, databases, and services. Freeze an environment when deploys should wait.
- **Applications.** Build packs are Dockerfile, Compose, a registry image, Railpack, or static files. Deploys queue, stream logs over SSE, and can roll back.
- **Databases.** PostgreSQL, MySQL, MariaDB, MongoDB, Redis, KeyDB, Dragonfly, ClickHouse, and SQLite, with backups and a configuration UI.
- **One-click services.** 436 Compose templates in [`templates/compose`](templates/compose) (408 listed in the catalog; 28 carry `# ignore: true` upstream and are hidden until ready), Coolify-style metadata (`# name:`, `# port:`, `# logo:`), with magic env keys such as `SERVICE_URL_*` filled in at deploy time.
- **MCP server for AI agents.** Sidebar **MCP** page issues scoped tokens (read/write/deploy/destructive/admin); agents connect to `POST /mcp` and control the full panel — 75 tools, destructive actions need explicit confirmation, every call audited. See [`docs/MCP.md`](docs/MCP.md).
- **Git and secrets.** Webhooks (GitHub, GitLab, Gitea, Bitbucket), per-resource env vars, and optional Doppler, Infisical, or Vault references resolved only at deploy.
- **Operations.** Audit log, notifications, scheduled tasks, Prometheus metrics, OpenAPI, and the `dfin` CLI.

The full checklist is in [docs/FEATURES.md](docs/FEATURES.md). Design notes are in [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

**Guides:** [Getting started](docs/getting-started.md) ·
[Deploy](docs/deploy.md) (static, Next.js, Node, Go, Python) ·
[Compose web + API + DB](docs/deploy-compose.md) ·
[WordPress / templates](docs/deploy-wordpress.md) ·
[Domains and SSL](docs/domains-and-ssl.md) ·
[Environment variables](docs/environment-variables.md) ·
[Database import/restore](docs/database-import-restore.md) ·
[Volumes and uploads](docs/volumes-and-uploads.md) ·
[Backups](docs/backups.md) ·
[Git auto-deploy and previews](docs/git-auto-deploy.md) ·
[Migrate from Coolify/nginx/VPS](docs/migrate-to-dockfin.md) ·
[AI agents (MCP)](docs/ai-agents-mcp.md) ·
[Troubleshooting](docs/troubleshooting.md) ·
[Coolify parity](docs/COOLIFY-PARITY.md)

## Screenshots

Sign in, then the first account’s dashboard. Registration locks after that first user until an admin turns it back on.

<p align="center">
  <img src="docs/screenshots/login.png" alt="Dockfin sign-in page" width="900" />
</p>

<p align="center">
  <img src="docs/screenshots/dashboard.png" alt="Dashboard with servers, projects, applications, databases, and services" width="900" />
</p>

Projects are the unit you deploy into. Each one starts with a production environment.

<p align="center">
  <img src="docs/screenshots/projects.png" alt="Projects list" width="900" />
</p>

A project environment lists the application, database, and service that belong to it.

<p align="center">
  <img src="docs/screenshots/environment.png" alt="Demo Shop production environment with demo-web, demo-postgres, and demo-dashy" width="900" />
</p>

Application detail covers domains, Git source, deploy, logs, terminal, and backups. This one is running.

<p align="center">
  <img src="docs/screenshots/application.png" alt="Application overview for a Dockerfile app" width="900" />
</p>

Domains get automatic HTTPS, per application and per compose service.

<p align="center">
  <img src="docs/screenshots/application-domains.png" alt="Application domains with automatic HTTPS" width="900" />
</p>

Import a whole `.env` file in one paste, with build-time marking for frontend variables.

<p align="center">
  <img src="docs/screenshots/env-import.png" alt="Import .env dialog" width="900" />
</p>

Database configuration shows the engine and image, public port, TLS, and storage. The same page has tabs for backups, logs, a terminal, files, and metrics.

<p align="center">
  <img src="docs/screenshots/database.png" alt="PostgreSQL database detail" width="900" />
</p>

Servers are SSH targets. Proxy type is Traefik, Caddy, or none.

<p align="center">
  <img src="docs/screenshots/servers.png" alt="Servers list with the local server" width="900" />
</p>

New services pick from the Compose catalog. The page reports how many templates are loaded.

<p align="center">
  <img src="docs/screenshots/service-catalog.png" alt="New service page showing the template catalog" width="900" />
</p>

A service created from a template keeps the prepared Compose units, domains, and environment variables.

<p align="center">
  <img src="docs/screenshots/service.png" alt="Dashy service overview, running with its own domain" width="900" />
</p>

The MCP page issues scoped tokens so an AI agent (Claude Code, Cursor) can control the panel — read, write, deploy, destructive, or admin, every call audited.

<p align="center">
  <img src="docs/screenshots/mcp.png" alt="MCP page with endpoint, scoped token creation, and token list" width="900" />
</p>

Instance settings live under Settings: public URL, proxy images, backups, email, OAuth, and scheduled jobs.

<p align="center">
  <img src="docs/screenshots/settings.png" alt="Instance settings, general tab" width="900" />
</p>

Settings → Updates shows the updater helper, one-click update, and panel HTTPS: a Let's Encrypt certificate for the server IP itself, auto-renewed, no domain needed.

<p align="center">
  <img src="docs/screenshots/settings-updates.png" alt="Settings updates tab with updater helper and panel HTTPS active" width="900" />
</p>

Dark mode follows your system, or toggle it in the top bar.

<p align="center">
  <img src="docs/screenshots/dashboard-dark.png" alt="Dockfin dashboard in dark mode" width="900" />
</p>

## Tech stack

| Layer | What it is |
| --- | --- |
| API | Go 1.26, [chi](https://github.com/go-chi/chi), pgx, Goose migrations |
| Data | PostgreSQL. Secrets use AES-256-GCM with `DOCKFIN_MASTER_KEY`. Passwords use argon2id. |
| Dashboard | React 19, Vite, TypeScript, TanStack Router and Query, Tailwind CSS 4 |
| Terminal | xterm.js in the browser, SSH from the API |
| Deploy | In-process queue. Workers SSH to the target and talk to Docker, Traefik, or Caddy. |
| CLI | `dfin` (`cmd/dfin`) calls the same HTTP API |
| Metrics agent | `dockfin-sentinel` (`cmd/dockfin-sentinel`) |

## Getting started

### Production server

A Ubuntu or Debian VPS with a public IP is enough. The script installs Docker if it is missing, writes `/data/dockfin`, pulls the image, and listens on port **8000** so 80 and 443 stay free for the proxy.

```bash
curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.7.6/scripts/install.sh | sudo bash
```

The installer generates a one-time **setup token**, stores it as `DOCKFIN_SETUP_TOKEN` in `/data/dockfin/.env`, and prints it once. Open the printed register link — `https://YOUR_SERVER_IP/register?setup=…` with a warning-free Let's Encrypt IP certificate, live from the install moment (plain `http://YOUR_SERVER_IP:8000/` stays as fallback) — register the first admin — the first registration is refused without it, so a scanner that reaches the panel before you cannot claim the instance. The token only gates that first registration; after it succeeds you can remove `DOCKFIN_SETUP_TOKEN` from `.env` (or rotate it — it has no effect once a user exists). Still register promptly. Panel HTTPS on the IP is on by default; a panel domain (Settings → Domain) remains optional. The install registers that VPS as a server when `DOCKFIN_BOOTSTRAP_SELF` is on (the default).

> **Trust boundary:** the panel runs as an unprivileged user (uid 10001, capabilities dropped, read-only rootfs), does not mount the host's SSH keys (the installer pre-authorizes its bootstrap key), and no longer mounts the host Docker socket or the host install directory. Self-update runs through a separate internal-only `dockfin-updater` helper (same image) that alone holds `docker.sock`, publishes no port, requires the `DOCKFIN_UPDATER_TOKEN` shared secret, and will only compose pull/up the Dockfin image itself (strict allowlist). So a panel compromise alone is no longer host-root-equivalent — but compromise of the updater or its token is, and an account that can deploy to that host still effectively has root on it via SSH deploys. Run Dockfin on a host you are willing to trust that far, keep the panel behind HTTPS, and back up `/data/dockfin/.env` (it holds `DOCKFIN_MASTER_KEY` and `DOCKFIN_UPDATER_TOKEN`; without the master key, stored secrets cannot be decrypted) somewhere encrypted and off-server. Existing installs: re-run the installer once to migrate to the socket-free compose — until then the legacy socket mount and self-update path remain. See [docs/PRODUCTION.md](docs/PRODUCTION.md).

The installer is pinned to this release (image tag `2.7.6`, not `latest`). Pin a different release:

```bash
sudo DOCKFIN_VERSION=2.7.6 \
  bash -c 'curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.7.6/scripts/install.sh | bash'
```

Update an existing install: re-run the installer from the newer release
tag (it rewrites the pinned image tag and keeps your `.env` and data).
Plain `docker compose pull` only refreshes the currently pinned tag.
If [cosign](https://docs.sigstore.dev/cosign/system_config/installation/)
is installed on the host, the installer verifies the release image
signature before starting it.

| Registry | Image |
| --- | --- |
| GitHub Container Registry (what `install.sh` pulls) | `ghcr.io/foisalislambd/dockfin:2.7.6` |
| Docker Hub | `foisalislambd/dockfin:2.7.6` |

### Local development

Prerequisites: **Go 1.26+**, **Node.js 22+**, and **Docker** (for Postgres and Redis, and for deploying containers).

```bash
git clone https://github.com/foisalislambd/dockfin.git
cd dockfin
cp .env.example .env
# Set DOCKFIN_MASTER_KEY to at least 32 characters.

docker compose -f deploy/compose/docker-compose.dev.yml up -d
docker compose -f deploy/compose/docker-compose.dev.yml exec -T postgres pg_isready -U dockfin

set -a && source .env && set +a
go run ./cmd/dockfin migrate
go run ./cmd/dockfin serve
```

The API listens on `http://127.0.0.1:8000` (`/health`, `/api/v1/version`). In another terminal:

```bash
cd apps/web
npm install
npm run dev
```

The Vite dev server is `http://localhost:5173`. `DOCKFIN_CORS_ORIGINS` must include that origin. API changes need a restart of `go run`; UI changes do not.

`make migrate` and `make api` run the same Go commands. `make web` starts Vite.

To serve the built SPA from the API instead of Vite, set `DOCKFIN_WEB_DIR` to `apps/web/dist` after `npm run build`.

### Build the dev image

`scripts/install-dev.sh` builds `dockfin:local` and starts it under `/data/dockfin` on port 8000, same layout as production, without pulling the registry image. Do not run that stack and `go run ./cmd/dockfin serve` at the same time — both want port 8000.

```bash
sudo bash scripts/install-dev.sh
```

### Build binaries

```bash
go build -o bin/dockfin ./cmd/dockfin
go build -o bin/dfin ./cmd/dfin
go build -o bin/dockfin-sentinel ./cmd/dockfin-sentinel
cd apps/web && npm run build
```

## Configuration

Copy [`.env.example`](.env.example). Do not commit `.env`. Service public domains belong on the project (`SERVICE_URL_*` / `SERVICE_FQDN_*`), not in this file.

| Variable | Purpose |
| --- | --- |
| `DOCKFIN_ENV` | `development` or `production` |
| `DOCKFIN_HTTP_ADDR` | Bind address. Default `:8000` |
| `DOCKFIN_DATABASE_URL` | Postgres DSN |
| `DOCKFIN_MASTER_KEY` | At least 32 characters. Encrypts secrets at rest. |
| `DOCKFIN_PUBLIC_URL` | Panel URL used for cookies and links |
| `DOCKFIN_PUBLIC_IP` | Optional address for magic DNS (`*.IP.sslip.io`) |
| `DOCKFIN_DATA_DIR` | Local control-plane data. Default `./data` |
| `DOCKFIN_WEB_DIR` | Built dashboard. Empty while using Vite. |
| `DOCKFIN_TEMPLATES_DIR` | Compose catalog. Default `templates/compose` |
| `DOCKFIN_CORS_ORIGINS` | Include `http://localhost:5173` for the dev UI |
| `DOCKFIN_COOKIE_SECURE` | Set `0` when the panel is plain HTTP |
| `DOCKFIN_BOOTSTRAP_SELF` | Register this machine as a server on the first signup |
| `DOCKFIN_SETUP_TOKEN` | One-time token the first registration must present. The installer generates and prints it; remove it after registering |
| `DOCKFIN_UPDATER_TOKEN` | Shared secret (≥32 chars) between panel and the internal `dockfin-updater` helper; installers generate it. Host-root-equivalent — keep secret |
| `DOCKFIN_UPDATER_URL` | Updater helper URL. Compose default `http://dockfin-updater:8090`; empty = legacy socket self-update path |
| `DOCKFIN_TRUST_PROXY` | Honor `X-Forwarded-*` only when `1` |
| `DOCKFIN_RATE_LIMIT_PER_MINUTE` | Per-IP API budget. Default 600. `0` disables it. |
| `DOCKFIN_AUTH_RATE_LIMIT_PER_15M` | Auth attempts per IP. Default 30. |
| `DOCKFIN_WEBHOOK_RATE_LIMIT_PER_MINUTE` | Webhook calls per IP. Default 120. |
| `DOCKFIN_RATE_LIMIT_STORE` | `memory` (default) or `postgres` to share a budget across replicas |
| `DOCKFIN_METRICS_TOKEN` | `GET /metrics` bearer token. Required in production (401 without it) |
| `DOCKFIN_AUDIT_RETENTION_DAYS` | Audit history to keep. Default 90. `0` keeps rows. |
| `DOCKFIN_TRAEFIK_IMAGE` | Default `traefik:v3.6` |
| `DOCKFIN_CADDY_IMAGE` | Default `lucaslorentz/caddy-docker-proxy:2.9-alpine` |

On a target server, application, database, service, proxy, and backup files are under `/data/dockfin/`. That path is separate from the control plane’s data directory.

## CLI

`dfin` talks to a running API. `DOCKFIN_URL` defaults to `http://localhost:8000`. `DOCKFIN_TOKEN` is a bearer token. `DOCKFIN_TEAM` sends `X-Team-ID`.

```bash
dfin health
dfin --json projects list
dfin apps create --environment <env-uuid> --name web --git https://github.com/org/repo
dfin env set --resource-type application --resource-id <app-uuid> --key PORT --value 8080
dfin deploy <application-uuid>
dfin logs <deployment-uuid> --follow
```

Commands exit 0 on HTTP 2xx/3xx and 1 otherwise. `dfin help` prints the rest, including freeze, maintenance, server health, and fleet commands.

HTTP surface worth knowing:

| URL | What |
| --- | --- |
| `/health` | Liveness and the running version |
| `/api/v1/version` | Name, version, license |
| `/openapi.json` | OpenAPI 3.1 generated from the live router |
| `/api/docs` | HTML index of the same routes |
| `/metrics` | Prometheus text. Labels use the route pattern, not raw URLs. |

## Project structure

| Path | Role |
| --- | --- |
| `cmd/dockfin` | API binary: `serve`, `migrate`, `version` |
| `cmd/dfin` | CLI |
| `cmd/dockfin-sentinel` | Host metrics agent |
| `internal/httpapi` | Chi routes under `/api/v1` |
| `internal/services` | Compose prepare, templates, deploy helpers |
| `internal/deploy` | Deploy pipeline |
| `internal/proxy` | Traefik and Caddy |
| `internal/store` | Postgres access |
| `migrations` | Goose SQL, embedded in the binary |
| `apps/web` | React dashboard |
| `website` | Marketing site (Astro) |
| `templates/compose` | One-click service YAML |
| `deploy/docker/Dockerfile.api` | Production image (API + built UI) |
| `deploy/compose/docker-compose.dev.yml` | Local Postgres and Redis |
| `scripts/install.sh` | Production install from GHCR |
| `scripts/install-dev.sh` | Dev install from a local image |

## Scripts

| Command | What it does |
| --- | --- |
| `make migrate` | `go run ./cmd/dockfin migrate` |
| `make api` | `go run ./cmd/dockfin serve` |
| `make web` | Vite dev server |
| `make test` | `go test ./...` |
| `make build` | API, CLI, and sentinel binaries |
| `scripts/install.sh` | Production install |
| `scripts/install-dev.sh` | Build `dockfin:local` and start it |
| `scripts/e2e-smoke.sh` | Boots dev Postgres + API and smoke-checks health, CSP, metrics auth, registration |
| `cd apps/web && npm run build` | Typecheck and production bundle |
| `cd apps/web && npm run lint` | oxlint |

Focused Go tests used while changing the API:

```bash
go test ./internal/services/ ./internal/httpapi/ ./internal/proxy/ -count=1
```

## Releases

The version string is in [VERSION.md](VERSION.md). A push to `main` publishes a GitHub Release and Docker images only when that `X.Y.Z` is higher than the latest `vX.Y.Z` tag. Bump `VERSION.md` in the commit that should be released.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) and the [Code of Conduct](CODE_OF_CONDUCT.md). Security reports go through [SECURITY.md](SECURITY.md), not the public issue tracker. [CHANGELOG.md](CHANGELOG.md) tracks releases.

## License

[MIT](LICENSE) © 2026 Dockfin Contributors
