# Dockfin docs

## Install (production)

Pulls the pinned **`ghcr.io/foisalislambd/dockfin:2.6.1`** image from GitHub Packages (not `latest`), then starts the stack:

```bash
curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.6.1/scripts/install.sh | sudo bash
```

The installer prints a one-time setup link (`https://YOUR_SERVER_IP/register?setup=…`, Let's Encrypt IP certificate; plain `http://YOUR_SERVER_IP:8000/` is the fallback while issuance is pending). The first registration must present that setup token, so a scanner that reaches the panel first cannot claim the instance. Register promptly anyway; a panel domain (Settings → Domain) is optional.

Pin a different version by running that release's installer (image tag and installer must match): `curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/vX.Y.Z/scripts/install.sh | sudo bash`

Full user guide: [README](../README.md)

## Guides

| Doc | Description |
|-----|-------------|
| [PRODUCTION.md](PRODUCTION.md) | Trust boundary, HTTPS, backups, upgrade |
| [MCP.md](MCP.md) | MCP server, scoped tokens, stdio bridge |
| [ARCHITECTURE.md](ARCHITECTURE.md) | Control plane design |
| [FEATURES.md](FEATURES.md) | Feature parity checklist |
| [VPS-SMOKE-TEST.md](VPS-SMOKE-TEST.md) | One-click VPS smoke test |

## First steps after install

1. Open the UI → **Register** admin  
2. Create a **Project**  
3. Deploy an app or a one-click service  

(First register usually auto-adds this VPS as a server.)

## Development

Docker from this repo (no GHCR pull):

```bash
sudo bash scripts/install-dev.sh
```

Or hot-reload:

```bash
cp .env.example .env
docker compose -f deploy/compose/docker-compose.dev.yml up -d postgres
go run ./cmd/dockfin migrate
go run ./cmd/dockfin serve
cd apps/web && npm ci && npm run dev
```

| Script | Environment |
|--------|-------------|
| `scripts/install.sh` | Production (GHCR → `/data/dockfin`) |
| `scripts/install-dev.sh` | Local build (`dockfin:local` → same `/data/dockfin`) |

## Webhooks

```
POST /api/v1/webhooks/git/{application_uuid}?provider=github
```

Set a webhook secret via `POST /api/v1/applications/{id}/webhook-secret`.

## Shared environment variables

- `{{team.KEY}}` · `{{project.KEY}}` · `{{environment.KEY}}` · `{{server.KEY}}`

## CLI

```bash
export DOCKFIN_URL=http://YOUR_SERVER_IP:8000
export DOCKFIN_TOKEN=<token-from-login>
dfin apps
dfin deploy <app-uuid>
```
