# Migrate to Dockfin

From Coolify, from nginx + manual Docker, or from a plain VPS. The recipe is
the same: recreate the resources, move env vars, import the database, copy
uploads, then switch DNS last.

## 1. Prepare

1. [Install Dockfin](getting-started.md) on the target server and register.
2. Create a project + environment per site/app.
3. Lower DNS TTLs (e.g. to 300s) a day before the switch, if you can.

## 2. Recreate the app

- **From Coolify:** create the same resource type (application with the same
  build pack, database with the same engine, or the same one-click template).
  Coolify Compose files usually deploy as-is with **Adapt for Dockfin** on;
  `SERVICE_*` magic variables work the same way.
- **From nginx/manual Docker:** if you have a Dockerfile or Compose file,
  deploy that. If the app ran directly on the host (systemd, pm2), write a
  small Dockerfile first — see the per-stack examples in
  [Deploy guides](deploy.md). Your nginx config is replaced by Dockfin's
  proxy: domains, HTTPS, and redirects are set in the panel, not in nginx.
- Set the container **port** correctly and add domains, but do not switch
  DNS yet. Test on the generated `*.sslip.io` domain.

## 3. Move environment variables

Export the old `.env` (Coolify: resource → Environment Variables; manual:
your `.env` file), then bulk-import it from the Environment Variables tab (see
[Environment variables](environment-variables.md#import-a-env-file).
Mark `NEXT_PUBLIC_*` / `VITE_*` as **Buildtime**. Update values that change
with the move: public URLs, API URLs, CORS origins, database host/password.

## 4. Move the database

Dump on the old server, import on the new one:

```bash
# old server
pg_dump -Fc -U <user> -d <database> > dump.dump
mysqldump -u <user> -p <database> > dump.sql
mongodump --archive > dump.archive
```

Dumps upload in the panel (up to 2 GiB): database → **Backups →
Import backup**. Larger dumps go over SSH straight into the container —
exact commands in [Database import and restore](database-import-restore.md).

## 5. Move uploads / files

```bash
# old server: archive the uploads directory
tar czf uploads.tgz -C /path/to/app uploads
scp uploads.tgz root@NEW_SERVER_IP:/tmp/
```

On the new server, extract into the resource's volume:
[Volumes and uploads](volumes-and-uploads.md#moving-existing-uploads-in).
WordPress: move `wp-content/uploads` (and themes/plugins if custom) the same
way, plus the database dump.

## 6. Test, then switch DNS

1. Test everything on the temporary domain: pages, login, uploads, API
   calls, background jobs.
2. Add the real domains in Dockfin (they will not resolve here yet — that is
   fine).
3. Freeze writes on the old site if data matters (maintenance mode), take a
   final database dump + uploads copy, import them.
4. Point DNS A records at the new server. Certificates issue automatically
   once DNS resolves here. Keep Cloudflare records DNS-only during issuance.
5. Watch logs on both servers until traffic has moved, then decommission the
   old setup.

## Checklist

- [ ] App deploys and runs on the temporary domain
- [ ] Env vars imported; build-time vars marked and rebuilt
- [ ] Database imported; row counts spot-checked
- [ ] Uploads copied and visible in the app
- [ ] Domains added; DNS switched; HTTPS issued
- [ ] Auto-deploy webhook / GitHub App connected
- [ ] Scheduled backups on (database + uploads, off-server S3)
