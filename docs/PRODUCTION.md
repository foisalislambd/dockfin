# Production

## Startup

`dockfin serve` refuses to start when:

- `DOCKFIN_DATABASE_URL` is missing
- `DOCKFIN_MASTER_KEY` is shorter than 32 characters, or it is the example key while `DOCKFIN_ENV` is not `development`
- `DOCKFIN_PUBLIC_URL` is not an absolute `http` or `https` URL (passkeys and cookies use it)

`serve` runs Goose `Up` before it listens. Down migrations are not applied. They drop data and are not part of an upgrade.

In production, set `DOCKFIN_METRICS_TOKEN`. Without it, `GET /metrics` returns 401 and the log says so. Development serves metrics without a token.

## First install

`scripts/install.sh` generates a one-time setup token, writes it to
`/data/dockfin/.env` as `DOCKFIN_SETUP_TOKEN`, and prints it once. The
first registration must present that token; without it the panel refuses
to create the first (instance-admin) account, so a scanner that reaches
`http://YOUR_SERVER_IP:8000/` before you cannot claim the instance. The
token gates only that first registration — once a user exists it has no
effect, and you can remove it from `.env` or rotate it freely. Existing
installs upgrading in place do not need one.

Register promptly anyway, then set a panel domain with HTTPS
(Settings → Domain) **before inviting real users**: until HTTPS is on,
credentials and the session cookie travel in plain HTTP.

## Trust boundary

The panel container runs as root and mounts the host Docker socket and
SSH keys, and by default registers its own host as a server. Treat panel
compromise — or any account allowed to deploy to that host — as root on
that host, for every tenant on it. There is no per-tenant Docker network
isolation on a destination either: containers can reach each other by
IP. Keep the panel behind HTTPS, give deploy access only to people you
would trust with the host, and see the residual-risk list in
[SECURITY_AUDIT.md](../SECURITY_AUDIT.md) before hosting other people's
data.

## Health

| Path | Meaning |
| --- | --- |
| `GET /health` | Process is up and Postgres answers. `503` when the database ping fails. Includes the running version. |
| `GET /ready` | Same database ping, for a load balancer readiness check. |
| `GET /metrics` | Prometheus. Production requires `Authorization: Bearer <DOCKFIN_METRICS_TOKEN>`. |

Shutdown on `SIGINT` or `SIGTERM` stops the HTTP server (15 seconds), the deploy workers, the scheduler, and the job workers. An SSH session that ignores cancel can still be in flight when the process exits.

## Upgrade

1. Back up the control-plane database (below) and keep the previous image tag.
2. Deploy the new image or binary. `serve` applies every new file in `migrations/` in order.
3. Index builds in those files take a lock. Run the upgrade when deploys can wait.
   For 2.3.0 specifically, read the breaking changes and upgrade notes in [CHANGELOG.md](../CHANGELOG.md) first: instance admin is backfilled from the oldest team owner, duplicate hostnames must be deduplicated, and existing ClickHouse databases stay passwordless until you set the password manually.
4. Confirm `GET /health` and `GET /ready`.

`VERSION.md` is the product version. A push to `main` with a higher `X.Y.Z` than the latest `vX.Y.Z` tag is what creates the GitHub Release and the image tags. Do not tag by hand unless that workflow is disabled.

The dashboard package version matches `VERSION.md`. OpenAPI `info.version` stays `dev` on purpose.

## Backups

**Control plane.** `POST /api/v1/settings/backup/run` queues an instance backup and returns `202` with a job. `dfin jobs <id>` or the Settings page follows it. Restore still asks for `RESTORE`.

**Application and database backups** stay on the scheduler. They are not the instance backup.

**Before an upgrade**, take an instance backup or a Postgres dump of the Dockfin database, and keep `DOCKFIN_MASTER_KEY`. Secrets cannot be decrypted with a different key. Keep a copy of `.env` (or at least the master key) encrypted and off-server: losing it loses every stored secret, and there is no key rotation or recovery. Backups themselves are not encrypted by Dockfin — encrypt them before they leave the host.

Manual control-plane backup from an `install.sh` host (the database is not published on a host port; go through Compose):

```bash
cd /data/dockfin
sudo docker compose exec -T postgres pg_dump -U dockfin dockfin > dockfin-backup.sql
sudo cp .env dockfin-env-backup   # contains DOCKFIN_MASTER_KEY; store both off-server, encrypted
```

Restore into a fresh install (stop the panel first so nothing writes during the restore):

```bash
cd /data/dockfin
sudo docker compose stop dockfin
sudo docker compose exec -T postgres psql -U dockfin -d dockfin < dockfin-backup.sql
sudo docker compose up -d
```

The restored database only decrypts with the original `DOCKFIN_MASTER_KEY` from the backed-up `.env`. Application/database data on target servers lives under `/data/dockfin/{applications,databases,services}` on those hosts and is covered by their own scheduled backups, not by this dump.

## Deleting a resource

Delete confirms the name (and password, unless two-step confirmation is off), marks the application, service, database, or preview as deleting, and returns `202` with a job. The record leaves project lists immediately. The job removes containers and files, then deletes the row. Start, stop, restart, and deploy are refused while that status is `deleting`, `stopping`, `starting`, or `restarting`.

If cleanup fails, the resource stays hidden and appears on the dashboard with the error. Retry queues the same options again. Forget anyway deletes the Dockfin row and leaves whatever is still on the server. An environment that still has a hidden cleanup row is not empty, so it cannot be deleted until the cleanup finishes or you forget the resource.

## Jobs

On-demand image scans, Docker cleanup, and instance backups are rows in `background_jobs`. Deployments keep the deployment queue. Cancel a job only while it is `queued`:

```bash
dfin jobs
dfin jobs <job-uuid>
dfin jobs cancel <job-uuid>
```
