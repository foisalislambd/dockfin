# AGENTS.md — Dockfin development guide

Practical guide for humans and AI agents working on this repo. Prefer these commands over inventing new workflows. Do not commit unless the user asks. Do not print `.env` secrets.

## Run Dockfin for development (default)

Use this on a checkout when iterating on API or UI. It is `go run` plus local Postgres/Redis. It is separate from `scripts/install-dev.sh` (full Docker control plane) and `scripts/install.sh` (production GHCR image).

Prerequisites: Go **1.26+**, Node.js **22+**, Docker. From the repo root, once:

```bash
cp .env.example .env
# DOCKFIN_MASTER_KEY must be at least 32 characters
```

Start (repo root):

```bash
docker compose -f deploy/compose/docker-compose.dev.yml up -d
# wait until: docker compose -f deploy/compose/docker-compose.dev.yml exec -T postgres pg_isready -U dockfin

set -a && source .env && set +a
go run ./cmd/dockfin migrate
go run ./cmd/dockfin serve
```

Same targets via Make: `make migrate` then `make api`. Dashboard and API: `http://127.0.0.1:8000` (`/health`, `/api/v1/version`). First visit is `/login`; create the first user at `/register`. There is no seeded admin.

UI while the API is already serving `apps/web/dist` (`DOCKFIN_WEB_DIR` in `.env`):

```bash
cd apps/web && npm install   # first time
npm run build                # then hard-refresh http://127.0.0.1:8000
```

Live UI without rebuilding the SPA (second terminal, API still on :8000):

```bash
cd apps/web && npm run dev   # http://localhost:5173
```

`DOCKFIN_CORS_ORIGINS` must include `http://localhost:5173`. API code changes need a restart of `go run`. UI-only changes with Vite do not.

Check it is up:

```bash
curl -s http://127.0.0.1:8000/health
curl -s http://127.0.0.1:8000/api/v1/version
```

Do not start a second stack on port 8000 (`install-dev.sh` / `/data/dockfin` compose and this `go run` cannot share the port).

## Where to change things

| Task | Start here |
|------|------------|
| HTTP routes | `internal/httpapi/api.go` (`chi`, `/api/v1`) |
| Auth (login, register, 2FA) | `internal/httpapi/auth.go`, UI `apps/web/src/pages/Auth.tsx` |
| Dashboard routes | `apps/web/src/App.tsx` (TanStack Router) |
| Pages | `apps/web/src/pages/*.tsx` |
| Shared inputs / panels | `apps/web/src/components/` |
| Compose prepare, magic env, Traefik labels | `internal/services/compose.go` |
| One-click service templates | `templates/compose/` (`# name:`, `# port:`, `# logo:` headers) |
| SQL schema | `migrations/` then `go run ./cmd/dockfin migrate` |
| Config / env loading | `internal/config/config.go`, `.env.example` |
| Deploy pipeline | `internal/deploy/` |
| Proxy (Traefik / Caddy) | `internal/proxy/` |
| Persistence | `internal/store/` |

Keep diffs small and match the surrounding package. Service public domains belong in project environment variables (`SERVICE_URL_*` / `SERVICE_FQDN_*`), not instance `.env`.

UI changes: open the affected screen and use it (type, submit, navigate). A screenshot of a static render is not enough. Shared state must still work on the other pages that read it.

Tests after a Go change:

```bash
go test ./internal/services/ ./internal/httpapi/ ./internal/proxy/ -count=1
```

UI typecheck: `cd apps/web && npm run build`.

## Layout (what matters day-to-day)

| Path | Role |
|------|------|
| `cmd/dockfin` | API binary (`serve`, `migrate`, `version`) |
| `internal/` | Go packages (httpapi, services, deploy, proxy, store, …) |
| `apps/web/` | React + Vite dashboard |
| `templates/compose/` | One-click service YAML catalog |
| `migrations/` | Goose SQL (run via `dockfin migrate`) |
| `deploy/docker/Dockerfile.api` | Single production image (API + baked Vite UI) |
| `deploy/compose/docker-compose.dev.yml` | Local Postgres + Redis (hot-reload mode) |
| `scripts/install.sh` | **Production** install — pulls `ghcr.io/foisalislambd/dockfin` |
| `scripts/install-dev.sh` | **Dev** install — builds `dockfin:local`, no registry pull |
| `.env` | Runtime config for hot-reload mode (copy from `.env.example`) |

Control-plane data:

| Mode | Where |
|------|-------|
| Hot reload (`go run`) | `DOCKFIN_DATA_DIR` (default `./data`) |
| Dev Docker (`install-dev.sh`) | Compose project `/data/dockfin` + volumes `dockfin-pg` / `dockfin-data` |
| Production (`install.sh`) | Same dir/volumes; image switched to GHCR |

**Important:** App/DB/service files on a *target server* are always under host path **`/data/dockfin/{applications,databases,services,proxy,backups}`** (hardcoded in Go over SSH). That is separate from the control-plane container’s `/data` volume.

---

## Install scripts (pick one)

| Script | When | Image | Dir |
|--------|------|-------|-----|
| `scripts/install.sh` | Real VPS / production | `ghcr.io/foisalislambd/dockfin:latest` (pull) | `/data/dockfin` |
| `scripts/install-dev.sh` | Agent/smoke testing full stack in Docker | `dockfin:local` (build from this repo) | `/data/dockfin` (same) |

Both scripts share `/data/dockfin` and the same Docker volumes so switching prod ↔ local keeps the DB. Do **not** run two stacks on port 8000 at once.

### Production (GHCR)

```bash
curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.5.2/scripts/install.sh | sudo bash

# Pin a version
sudo DOCKFIN_VERSION=1.0.9 bash -c 'curl -fsSL …/install.sh | bash'

# Update later
cd /data/dockfin && sudo docker compose pull && sudo docker compose up -d
```

Dashboard: `http://SERVER_IP:8000/` (ports 80/443 left free for Traefik).

### Development Docker stack (preferred for “run the whole product” on a VPS)

From the **repo root** (needs Docker + root for `/data`):

```bash
cd /root/dockfin   # or your clone path
sudo bash scripts/install-dev.sh
```

What it does:

1. `docker build -f deploy/docker/Dockerfile.api -t dockfin:local .`
2. Writes `/data/dockfin/docker-compose.yml` + `.env` (`DOCKFIN_ENV=development`)
3. `docker compose up -d --pull never --force-recreate` (Postgres + Dockfin on **:8000**)

```bash
# Health / version
curl -s http://127.0.0.1:8000/health
curl -s http://127.0.0.1:8000/api/v1/version

# Logs / restart
cd /data/dockfin && docker compose logs -f dockfin
cd /data/dockfin && docker compose restart dockfin
```

**After Go or UI code changes**, rebuild + recreate (same script is fine):

```bash
cd /root/dockfin && sudo bash scripts/install-dev.sh
```

Or manually:

```bash
cd /root/dockfin
docker build -f deploy/docker/Dockerfile.api --build-arg VERSION=dev -t dockfin:local .
cd /data/dockfin
unset DOCKFIN_DATABASE_URL DOCKFIN_MASTER_KEY DOCKFIN_HTTP_ADDR DOCKFIN_PUBLIC_URL 2>/dev/null || true
docker compose up -d --pull never --force-recreate dockfin
```

Do **not** export host `DOCKFIN_DATABASE_URL=…@127.0.0.1` when using compose — it overrides the container DB host (`postgres`). Secrets stay in `/data/dockfin/.env` only.

Optional overrides for `install-dev.sh`:

| Env | Default |
|-----|---------|
| `DOCKFIN_DIR` | `/data/dockfin` |
| `DOCKFIN_IMAGE` | `dockfin:local` |
| `DOCKFIN_VERSION` | `dev` (build-arg / version string) |
| `DOCKFIN_HOST_PORT` | `8000` |

---

## Prerequisites (hot-reload mode)

- Go **1.26+**
- Node.js **22+**
- Docker (for Postgres/Redis and deploying containers)

```bash
cp .env.example .env
# Set DOCKFIN_MASTER_KEY to ≥32 characters
```

---

## A) Everyday local development (hot reload UI)

Use this when iterating on API/UI quickly. For a full Docker control plane like production, use **`install-dev.sh`** instead.

### 1. Database

```bash
docker compose -f deploy/compose/docker-compose.dev.yml up -d
```

### 2. Migrate + API

```bash
set -a && source .env && set +a
go run ./cmd/dockfin migrate
go run ./cmd/dockfin serve
# or: make migrate && make api
```

API: `http://127.0.0.1:8000` · health: `/health` · version: `/api/v1/version`

Optional for templates + static UI when not using Vite:

```bash
export DOCKFIN_TEMPLATES_DIR="$PWD/templates/compose"
export DOCKFIN_WEB_DIR="$PWD/apps/web/dist"
```

### 3. Web (Vite)

```bash
cd apps/web
npm install   # first time
npm run dev   # http://localhost:5173 — proxies/CORS via DOCKFIN_CORS_ORIGINS
```

Use this mode when iterating on UI. API changes still need restarting `go run` / the binary.

---

## B) Rebuild + restart (binary + static UI)

Use when serving the built SPA from the API (`DOCKFIN_WEB_DIR`), e.g. VPS smoke at `/opt/dockfin-smoke`.

For the **Docker dev stack**, prefer `sudo bash scripts/install-dev.sh` (section above) over this binary path.

```bash
# From repo root
go build -o /opt/dockfin-smoke/bin/dockfin ./cmd/dockfin   # or: ./bin/dockfin
cd apps/web && npm run build && cd ../..

# Stop old process
kill "$(cat /opt/dockfin-smoke/api.pid 2>/dev/null)" 2>/dev/null || \
  pkill -f './bin/dockfin serve' || true
sleep 1

# Start (adjust paths to your smoke/workdir)
cd /opt/dockfin-smoke
set -a && source /root/dockfin/.env && set +a
export DOCKFIN_TEMPLATES_DIR=/root/dockfin/templates/compose
export DOCKFIN_WEB_DIR=/root/dockfin/apps/web/dist
nohup ./bin/dockfin serve >>api.log 2>&1 &
echo $! > api.pid
curl -s http://127.0.0.1:8000/api/v1/version
```

**Go-only change (no UI):** rebuild binary + restart serve — skip `npm run build`.  
**UI-only change:** `npm run build` is enough if `DOCKFIN_WEB_DIR` points at `apps/web/dist` (restart API only if it caches aggressively; usually a hard refresh is enough).

### Quick test packages

```bash
go test ./internal/services/ ./internal/httpapi/ ./internal/proxy/ -count=1
go test ./...   # full suite (slower)
cd apps/web && npm run build   # typecheck + Vite build
```

---

## C) Clean data / reset environments

Destructive — only on local or smoke hosts.

### Reset Docker stack (dev or production)

Same directory/volumes — wipe once, then reinstall with the script you want:

```bash
cd /data/dockfin
docker compose down -v          # wipes dockfin-pg + dockfin-data

# Dev (local build):
cd /root/dockfin && sudo bash scripts/install-dev.sh

# Or production (GHCR pull):
curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.5.2/scripts/install.sh | sudo bash
```

### Reset control-plane database (hot-reload Postgres volume)

```bash
# Stop API first
pkill -f 'dockfin serve' || true

docker compose -f deploy/compose/docker-compose.dev.yml down -v
docker compose -f deploy/compose/docker-compose.dev.yml up -d
# wait until healthy
docker compose -f deploy/compose/docker-compose.dev.yml exec -T postgres pg_isready -U dockfin

set -a && source .env && set +a
go run ./cmd/dockfin migrate   # or: /opt/dockfin-smoke/bin/dockfin migrate
# then start serve again and register a fresh user
```

`down -v` deletes the `dockfin-pg-dev` volume (all projects, users, env vars, etc.).

### Wipe local API data dir

```bash
rm -rf "${DOCKFIN_DATA_DIR:-./data}"/*
# smoke example:
rm -rf /opt/dockfin-smoke/data/*
```

### Clean deployed Docker stacks on the host (smoke VPS)

Containers are named like `dockfin-svc-<id8>-…` with project `dockfin-svc-<id8>`:

```bash
# List
docker ps -a --filter name=dockfin-svc

# Tear down one service project (id prefix = first 8 of service UUID)
docker compose -p dockfin-svc-<id8> -f /data/dockfin/services/<uuid>/docker-compose.yml down -v

# Nuclear: all dockfin service containers + Traefik proxy (careful)
docker ps -aq --filter name=dockfin-svc | xargs -r docker rm -f
docker rm -f dockfin-proxy 2>/dev/null || true
# Optional: remove remote compose dirs
# rm -rf /data/dockfin/services/*
```

Shared Docker network is usually `dockfin`. Do not delete it while Traefik / stacks still need it.

### Soft “force re-prepare compose” (no full DB wipe)

Clears stored prepared YAML so the next deploy re-runs `PrepareCompose` (networks, magic env, Traefik labels):

```bash
docker exec compose-postgres-1 psql -U dockfin -d dockfin \
  -c "UPDATE services SET docker_compose='' WHERE id='<service-uuid>';"
# then POST /api/v1/services/<id>/deploy
```

(Container name may be `compose-postgres-1` or similar from `docker-compose.dev.yml`.)

---

## D) Env vars agents should know

| Variable | Purpose |
|----------|---------|
| `DOCKFIN_HTTP_ADDR` | Bind address (default `:8000`) |
| `DOCKFIN_DATABASE_URL` | Postgres DSN |
| `DOCKFIN_MASTER_KEY` | ≥32 chars; encrypts secrets |
| `DOCKFIN_PUBLIC_URL` | Panel public URL (cookies / links) |
| `DOCKFIN_PUBLIC_IP` | Magic domain base (`*.IP.sslip.io`) |
| `DOCKFIN_WEB_DIR` | Static SPA directory |
| `DOCKFIN_TEMPLATES_DIR` | One-click templates root |
| `DOCKFIN_DATA_DIR` | Control-plane local data |
| `DOCKFIN_CORS_ORIGINS` | Include Vite origin in dual-process mode |
| `DOCKFIN_COOKIE_SECURE` | `0` for plain HTTP IPs |
| `DOCKFIN_BOOTSTRAP_SELF` | Auto-register this host as a server |
| `DOCKFIN_HTTPS_ENABLED` | Panel HTTPS `https://<public-ip>/` (LE IP cert via Traefik `letsencrypt-ip` resolver; default on in production) |
| `DOCKFIN_ACME_DIRECTORY` | ACME directory override for both Traefik resolvers (staging/testing) |
| `DOCKFIN_IMAGE` | Override image for install scripts |
| `DOCKFIN_VERSION` | Tag / build-arg for install scripts |
| `DOCKFIN_DIR` | Install directory override |
| `DOCKFIN_UPDATER_TOKEN` | Panel↔`dockfin-updater` shared secret (≥32 chars, installer-generated; host-root-equivalent, keep secret) |
| `DOCKFIN_UPDATER_URL` | Updater helper URL (compose default `http://dockfin-updater:8090`; empty = legacy socket self-update) |
| `DOCKFIN_DOCKER_GID` | Docker socket group id for the updater container only (panel mounts no socket) |

Magic domains (`sslip.io` / `nip.io`) stay **HTTP** by default (no Let's Encrypt) — rate limits on shared magic DNS.

---

## E) Conventions (keep diffs small)

- Do **not** commit unless the user asks.
- Do **not** put service public domains in instance `.env`; they belong in **project Environment Variables** (`SERVICE_URL_*` / `SERVICE_FQDN_*`).
- Prefer matching existing patterns in `internal/services/compose.go` and `internal/httpapi/` over new abstractions.
- One-click templates: Coolify-style metadata (`# name:`, `# port:`, `# logo:`) + magic env keys.
- After Go or UI fixes on the **Docker dev** host: `sudo bash scripts/install-dev.sh`, then hard-refresh the browser.
- After Go or UI fixes on the **binary smoke** host: rebuild + restart (section B), then hard-refresh.
- Prefer `install-dev.sh` over inventing ad-hoc `docker compose` files for the control plane.
- Production image source of truth: **GHCR** `ghcr.io/foisalislambd/dockfin` (also mirrored to Docker Hub).

---

## F) Useful one-liners

```bash
# Is API up?
curl -s http://127.0.0.1:8000/api/v1/version

# Docker control-plane stack
cd /data/dockfin && docker compose ps
cd /data/dockfin && docker compose logs -f dockfin

# Rebuild + redeploy local image
cd /root/dockfin && sudo bash scripts/install-dev.sh

# Find host binary serve PID
ps -eo pid,cmd | grep '[d]ockfin serve'

# Tail binary smoke logs
tail -f /opt/dockfin-smoke/api.log

# Full VPS smoke bootstrap (destructive / heavy)
sudo bash scripts/vps-oneclick-test.sh
```

More detail: [README.md](README.md), [docs/VPS-SMOKE-TEST.md](docs/VPS-SMOKE-TEST.md), [CONTRIBUTING.md](CONTRIBUTING.md).
