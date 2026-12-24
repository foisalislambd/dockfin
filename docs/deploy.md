# Deploy guides

Every application lives in a project environment: **New resource → Application**.
Pick a source (public repo, private repo via GitHub App or deploy key, Docker
image, or a plain Dockerfile), then a build pack.

Two settings decide most failed first deploys:

1. **Port** — the port your app listens on *inside the container*. Dockfin
   detects it from a Dockerfile `EXPOSE` line; otherwise it defaults to 80 and
   warns you. A wrong port means the domain loads nothing.
2. **Environment variables** — set them before the first deploy if the app
   needs them to start. See [Environment variables](environment-variables.md).

## Static site

Build pack: **Static**. Set the install command, build command, and publish
directory if Dockfin does not guess them:

```text
Install command:  npm ci
Build command:    npm run build
Publish directory: dist
```

Enable **SPA** mode for single-page apps so unknown paths serve `index.html`.
Port stays 80.

## Next.js

Build pack: **Railpack** (auto-detect) or **Dockerfile**. Port: **3000**.

```dockerfile
FROM node:22-alpine
WORKDIR /app
COPY package*.json ./
RUN npm ci
COPY . .
RUN npm run build
EXPOSE 3000
CMD ["npm", "start"]
```

`NEXT_PUBLIC_*` variables are baked in at **build time**. In
**Environment Variables**, mark each `NEXT_PUBLIC_*` variable as
**Buildtime** (and Runtime if the server also reads it), then redeploy after
changing one — a restart is not enough. Never put a secret in a
`NEXT_PUBLIC_*` variable; it ships to the browser.

If the frontend calls a separate API domain, set for example
`NEXT_PUBLIC_API_URL=https://api.example.com` (buildtime) and allow the
frontend origin in the API's CORS settings. See
[Compose: web + API + database](deploy-compose.md#frontend-and-api-on-separate-domains).

## Node API (Express / Fastify / Nest)

Build pack: **Railpack** or **Dockerfile**. Port: whatever the app listens on,
commonly **3000** or **8080**. Make the app read `PORT` if you can:

```js
const port = process.env.PORT || 3000
app.listen(port, '0.0.0.0')
```

Bind to `0.0.0.0`, not `127.0.0.1` — the proxy reaches the container over the
Docker network.

## Go

Build pack: **Dockerfile**. Port: your listen port, commonly **8080**.

```dockerfile
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -o /app ./...

FROM alpine:3.21
COPY --from=build /app /app
EXPOSE 8080
CMD ["/app"]
```

## Python (Django / FastAPI / Flask)

Build pack: **Railpack** or **Dockerfile**. Port: **8000** is typical.

```dockerfile
FROM python:3.13-slim
WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY . .
EXPOSE 8000
CMD ["gunicorn", "app:app", "--bind", "0.0.0.0:8000"]
```

For Django, run migrations as a pre-deploy command or in the start command,
and serve uploaded files from a [persistent volume](volumes-and-uploads.md),
not the container filesystem.

## Docker image

Build pack: **Docker Image**. Enter the image name and tag, and set the port
the image listens on — Dockfin cannot detect it from the registry, so the
default-80 warning applies until you set it.

## Healthcheck

Applications have a healthcheck form (**Healthcheck** section): HTTP path or
command, expected status, interval, retries. Enable it with a cheap endpoint
such as `/health` so a broken deploy is caught instead of replacing a working
one. Services and databases report Docker's own health status; see
[Troubleshooting](troubleshooting.md#healthcheck).

## After deploying

- **Domains** — add a custom domain for HTTPS. [Domains and SSL](domains-and-ssl.md)
- **Auto-deploy** — deploy on every git push. [Git auto-deploy](git-auto-deploy.md)
- **Logs / Terminal / Metrics** — in the application sidebar.
- **Rollback** — previous deployments can be redeployed from the deployments list.
