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

Panel HTTPS (`https://<server-ip>/`, Let's Encrypt IP certificate) is
requested during install, before first register, and the installer
waits for issuance and prints the https setup link. If issuance is
still pending (ports 80/443 blocked, or the public IP is not globally
routable), it prints the plain HTTP :8000 link instead and HTTPS comes
up later; :8000 stays reachable as a fallback either way, so register
promptly. A panel domain (Settings → Domain) is optional.

## Trust boundary

The panel process runs as an unprivileged user (uid 10001) with all
capabilities dropped, `no-new-privileges`, and a read-only root
filesystem. The container entrypoint starts as root only to migrate
ownership of a pre-existing root-owned `/data` volume, then drops
privileges before starting the panel. The host's `/root/.ssh` is **not**
mounted: the installer (running as host root) generates the bootstrap
key, authorizes it in the host's `/root/.ssh/authorized_keys`, and seeds
the private key into the panel data volume, so a panel compromise cannot
read the host's other SSH private keys.

The panel also no longer mounts the host Docker socket or the host
install directory. Self-update is delegated to a separate
`dockfin-updater` helper service (the same image, run as
`dockfin updater`) that alone holds `docker.sock`. The helper is the
trust boundary now, and it is deliberately tiny: it publishes no port,
is reachable only on the internal compose network, requires the
`DOCKFIN_UPDATER_TOKEN` shared secret on every request, and enforces a
strict image allowlist — it will only `docker compose pull` / `up` the
Dockfin image itself, never arbitrary images, containers, commands, or
compose files.

That does not make the host safe to compromise. **Access to
`docker.sock` is host-root-equivalent no matter which uid holds it** —
anyone who can talk to the socket can start a privileged container with
the host filesystem mounted. So compromise of the updater, or of
`DOCKFIN_UPDATER_TOKEN`, is host root; treat that token as a
host-root-grade secret. A panel compromise alone no longer is — but be
honest about the remaining path: by default the panel registers its own
host as a server and deploys to it over SSH as root, so **any account
allowed to deploy to that host is still effectively root on it**, for
every tenant on it. Keep the panel behind HTTPS, give deploy access
only to people you would trust with the host, keep an encrypted
off-server backup of `/data/dockfin/.env` (it holds both
`DOCKFIN_MASTER_KEY` and `DOCKFIN_UPDATER_TOKEN`), and see the
residual-risk list in [SECURITY_AUDIT.md](../SECURITY_AUDIT.md) before
hosting other people's data.

**Upgrading an existing install:** re-run the installer once from the
v2.6.1 tag
(`curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.6.1/scripts/install.sh | sudo bash`,
or `scripts/install-dev.sh` for a local build). It rewrites the compose
file without the socket and install-dir mounts on the panel, adds the
`dockfin-updater` service, generates `DOCKFIN_UPDATER_TOKEN` in `.env`
if missing, records the Docker socket group for the updater, and
pre-authorizes/seeds the bootstrap key without overwriting the key
already in your data volume. Until you re-run it, an old install keeps
the legacy socket mount and the legacy self-update path still works —
but so does the old risk: panel compromise is still host compromise on
an unmigrated install. `DOCKFIN_RUN_AS_ROOT=1` disables the privilege
drop for debugging; do not leave it set.

## Auto-update

With the migrated compose, the panel asks the `dockfin-updater` helper
(at `DOCKFIN_UPDATER_URL`, default `http://dockfin-updater:8090` on the
internal network) to pull the new Dockfin image and recreate the stack;
the panel itself never touches the socket. The helper authenticates the
panel with `DOCKFIN_UPDATER_TOKEN` and refuses anything outside its
allowlist (Dockfin image only, compose pull/up only).

If the helper is down or unreachable, auto-update cannot run and
Settings shows a visible failed update status — check
`docker compose ps` / `docker compose logs dockfin-updater` in
`/data/dockfin`. Updating by hand always works as a fallback: re-run
the installer from the newer release tag, or edit the pinned image tag
in `/data/dockfin/docker-compose.yml` and run:

```bash
cd /data/dockfin && docker compose pull && docker compose up -d
```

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

**Before an upgrade**, take an instance backup or a Postgres dump of the Dockfin database, and keep `DOCKFIN_MASTER_KEY`. Secrets and backups cannot be decrypted with a different key. Keep a copy of `.env` (or at least the master key) encrypted and off-server: losing it loses every stored secret and every encrypted backup, and there is no recovery.

Manual control-plane backup from an `install.sh` host (the database is not published on a host port; go through Compose):

```bash
cd /data/dockfin
sudo docker compose exec -T postgres pg_dump -U dockfin dockfin > dockfin-backup.sql
sudo cp .env dockfin-env-backup   # contains DOCKFIN_MASTER_KEY; store both off-server, encrypted
```

Restore into a fresh install (stop the panel first so nothing writes during the restore):

```bash
cd /data/dockfin
sudo docker compose stop dockfin dockfin-updater
sudo docker compose exec -T postgres psql -U dockfin -d dockfin < dockfin-backup.sql
sudo docker compose up -d
```

The restored database only decrypts with the original `DOCKFIN_MASTER_KEY` from the backed-up `.env`. Application/database data on target servers lives under `/data/dockfin/{applications,databases,services}` on those hosts and is covered by their own scheduled backups, not by this dump.

### Backup encryption and master-key rotation

Instance, database, and app/service volume backups are encrypted at rest
with a key derived from `DOCKFIN_MASTER_KEY` (AES-256-GCM, chunked
streaming format with a `DFBK` header; the key never leaves the control
plane). S3 replicas only ever receive ciphertext — upload of a plaintext
backup is refused. Backups created before encryption existed (no `DFBK`
header) still restore, but they are plaintext: re-run those backups so
fresh encrypted copies replace them, and delete plaintext copies already
in S3 or elsewhere. A backup restored with the wrong master key fails
before anything is restored; the live database is untouched.

To rotate the master key:

1. Generate a new key (48+ random characters).
2. Set `DOCKFIN_MASTER_KEY=<new>` and `DOCKFIN_MASTER_KEY_OLD=<old>`
   (comma-separate multiple old keys if rotating again) and restart.
   New secrets and backups use the new key; old ciphertexts still
   decrypt. Stored secrets re-encrypt lazily as they are read/written.
3. Take fresh instance + database backups (they will be sealed under
   the new key). Old backups remain readable only while the old key is
   configured — keep it until those backups age out of retention, or
   restore-and-re-backup anything you must keep longer.
4. Once no legacy/old-key ciphertexts remain (secrets migrated, old
   backups expired), remove `DOCKFIN_MASTER_KEY_OLD` and restart.
   Keep the old key in your off-server `.env` backup until then.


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
