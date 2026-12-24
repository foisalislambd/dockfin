# Deploy a Compose stack (web + API + database)

Use a Compose application when one repo ships several containers, or create
separate resources (frontend app, backend app, database) in one environment.
Both work. Compose keeps everything in one file; separate resources are easier
to redeploy and back up one at a time.

**New resource → Application → Compose.** Point at a Git repo with a
`docker-compose.yml`, or paste the YAML directly. Keep **Adapt for Dockfin**
on (recommended): Dockfin adds proxy labels and networks, strips host ports,
and fills in magic `SERVICE_*` variables. See
[Environment variables](environment-variables.md#magic-variables-services).

```yaml
services:
  web:
    build: ./frontend
    environment:
      - NEXT_PUBLIC_API_URL=https://api.example.com
    depends_on:
      - api
  api:
    build: ./backend
    environment:
      - DATABASE_URL=postgres://app:${DB_PASSWORD}@db:5432/app
      - CORS_ORIGINS=https://app.example.com
    volumes:
      - uploads:/app/uploads
  db:
    image: postgres:16-alpine
    environment:
      - POSTGRES_USER=app
      - POSTGRES_PASSWORD=${DB_PASSWORD}
      - POSTGRES_DB=app
    volumes:
      - db-data:/var/lib/postgresql/data
volumes:
  uploads:
  db-data:
```

Rules that matter:

- **No host ports.** Do not publish `ports: "3000:3000"`; the proxy routes by
  domain to the container port. Dockfin strips host ports when adapting.
- **Domains per service.** In **Domains**, give each web-facing service its
  own domain and internal port (`web` → `app.example.com:3000`,
  `api` → `api.example.com:8080`). The database gets no domain.
- **Secrets in env vars, not YAML.** Reference `${DB_PASSWORD}` and set the
  value in **Environment Variables**.
- **Named volumes for data.** Anything not on a volume is lost on redeploy.
  See [Volumes and uploads](volumes-and-uploads.md).

## Frontend and API on separate domains

A common shape: `app.example.com` (frontend) + `api.example.com` (backend),
with or without a database. Three things must line up:

1. **Build-time frontend vars.** `NEXT_PUBLIC_API_URL=https://api.example.com`
   must be set as a **Buildtime** variable on the frontend (or as a build
   `args:` value in Compose). Changing it needs a rebuild/redeploy, not a
   restart. The same applies to `VITE_*` and other frameworks' public vars.
2. **CORS on the API.** The browser calls the API from the frontend origin, so
   the API must allow it. Keep the allowed origin in an env var:

   ```text
   CORS_ORIGINS=https://app.example.com
   ```

   Allow the exact frontend origin (scheme + host). Avoid `*` when the API
   uses cookies or Authorization headers.
3. **Cookies across subdomains.** If the API sets login cookies for the
   frontend, set the cookie domain to `.example.com` and `SameSite=Lax`
   (or `None; Secure` for truly cross-site). Prefer same-site subdomains.

Server-side calls (SSR, backend-to-backend) should use the internal service
name (`http://api:8080`), not the public domain — faster and no CORS.

## Reference shapes

Four layouts that cover most real projects. Names are examples; structure is
the point.

### OCR / document processing: backend + worker + PostgreSQL, 2 domains

```text
app.example.com  -> web or API container (upload + results)
api.example.com  -> backend API
worker           -> OCR/heavy jobs, no domain
db               -> PostgreSQL, no domain
uploads volume   -> shared by api and worker
```

Heavy services (OCR, image/PDF processing, ML inference) need two extra steps:

- **Resource limits.** Set memory/CPU limits so one job cannot starve the
  server: application **Resource Limits** (e.g. memory `2g`, CPUs `2`), or in
  Compose:

  ```yaml
  deploy:
    resources:
      limits:
        memory: 2G
        cpus: "2.0"
  ```

  Give the worker more than the API; keep the database's memory for itself.
  If a container is OOM-killed (exit code 137 in logs), raise the limit or
  process smaller batches — do not remove the limit entirely on a shared box.
- **Healthcheck.** Long jobs must not look dead. For an application, use the
  **Healthcheck** form with a generous start period and timeout. For a
  Compose service, declare it in YAML:

  ```yaml
  healthcheck:
    test: ["CMD", "curl", "-f", "http://localhost:8080/health"]
    interval: 30s
    timeout: 10s
    retries: 3
    start_period: 60s
  ```

  The health endpoint should answer from the web process, not wait on the
  OCR queue. Dockfin shows healthy/unhealthy per container.

Uploaded files and OCR output go on a shared **uploads volume** mounted by
both API and worker. See [Volumes and uploads](volumes-and-uploads.md).
Import an existing database with a dump: [Database import and restore](database-import-restore.md).

### Shop: frontend + backend + PostgreSQL

```text
shop.example.com      -> frontend (NEXT_PUBLIC_API_URL=https://api.shop.example.com)
api.shop.example.com  -> backend (CORS_ORIGINS=https://shop.example.com)
db                    -> PostgreSQL, no domain
uploads volume        -> product images, mounted on the backend
```

Product images must live on the uploads volume (or S3), never in the
container. Back up the database and the uploads volume together:
[Backups](backups.md).

### Generator/tool site: frontend + backend, 2 domains, no database

```text
tool.example.com      -> frontend
api.tool.example.com  -> backend (stateless)
```

No database and no volume if the backend is stateless. Still set build-time
public vars on the frontend and CORS on the backend, as above. Add resource
limits if generation is CPU-heavy.

### Portfolio: web + API + PostgreSQL

```text
example.com      -> web frontend
api.example.com  -> API (content, contact form, uploads)
db               -> PostgreSQL, no domain
uploads volume   -> media files on the API
```

Same wiring as the shop shape, smaller limits. The API domain also serves
uploaded media, so its uploads volume is part of every backup.

## One-click services vs your own Compose

Templates (WordPress, Grafana, …) are Compose stacks with the domains and
magic variables pre-wired: [WordPress / templates](deploy-wordpress.md).
Your own Compose file gets the same treatment with **Adapt for Dockfin** on.
