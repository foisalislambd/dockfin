# Troubleshooting

## Deploy fails

Open the deployment log first — the failing step is named there.

- **Build error** — reproduce locally with the same Dockerfile/commands.
  Check the base directory (monorepos) and that lockfiles are committed.
- **Out of memory / exit code 137** — the build or app was OOM-killed. Raise
  the memory limit, build on a bigger server, or reduce build parallelism.
  Heavy workers (OCR, media) need explicit limits: see the
  [Compose guide](deploy-compose.md#ocr--document-processing-backend--worker--postgresql-2-domains).
- **Env var missing** — a required variable with an empty value blocks the
  deploy. Fill it in **Environment Variables**.
- **Git clone fails** — check the repo URL/branch and that the deploy key or
  GitHub App still has access.

## Domain loads nothing / 502 / 503

- **Wrong port** — the most common cause. The port in Dockfin must match the
  port the app listens on *inside the container* (Next.js 3000, Go 8080,
  Python 8000). Dockfin warns at creation when the default 80 was not
  detected; fix it in the application settings and redeploy.
- **App binds to 127.0.0.1** — bind to `0.0.0.0` instead; the proxy connects
  over the Docker network.
- **Container not running** — check runtime logs; the app may crash on start
  (missing env var, database unreachable).
- **DNS not pointing here** — the Domains section checks resolution. Fix the
  A record and wait for propagation.

## SSL certificate fails

- DNS must resolve to this server before issuance; Cloudflare records should
  be **DNS only** (grey cloud) during issuance.
- Ports 80 and 443 must be reachable from the internet (firewall/security group).
- Magic `*.sslip.io` domains never get certificates — they stay HTTP by design.
- Let's Encrypt rate limits: repeated failed attempts for the same hostname
  can lock issuance for a while. Fix DNS first, then retry.

## Frontend cannot reach the API (CORS / mixed content)

- `NEXT_PUBLIC_API_URL` (or `VITE_*`) must be a **Buildtime** variable with
  the public API URL; changing it needs a rebuild.
- The API must allow the frontend origin in CORS (`CORS_ORIGINS=https://app.example.com`).
- An HTTPS frontend cannot call an HTTP API. Give the API its own domain so
  it gets HTTPS too. See
  [separate domains](deploy-compose.md#frontend-and-api-on-separate-domains).

## Uploads disappear after redeploy

They were written to the container filesystem. Add a persistent volume and
point the app at it: [Volumes and uploads](volumes-and-uploads.md).

## Database connection refused from the app

- Use the internal hostname from the database details, not `localhost` and
  not a public domain.
- App and database must be on the same server/destination network.
- Check the database is running and the password env var matches.

## Healthcheck

- **Applications** have a healthcheck form (HTTP path or command, expected
  status, interval, retries, start period). A failing healthcheck fails the
  deploy instead of replacing a working container. Use a cheap `/health`
  endpoint and a start period long enough for slow boots.
- **Services** (Compose/templates) have no healthcheck form yet: declare a
  `healthcheck:` block in the Compose YAML (General → edit → redeploy).
  Dockfin shows Docker's healthy/unhealthy result per container.
- **Databases** use the engine image's built-in healthcheck; the status
  badge shows the result. Custom settings are not available yet.

## Panel unreachable

```bash
ssh root@SERVER_IP
cd /data/dockfin && docker compose ps
docker compose logs -f dockfin
curl -s http://127.0.0.1:8000/health
```

Update by re-running the installer from the newer release tag; it keeps your
`.env` and data. See [PRODUCTION.md](PRODUCTION.md).

## Still stuck

Collect: the deployment log, runtime logs, the resource's port/domain
settings, and `docker ps` output from the server. That is what a maintainer
will ask for.
