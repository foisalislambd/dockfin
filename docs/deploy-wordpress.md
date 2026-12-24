# WordPress and one-click templates

**New resource → Service**, then search the catalog. Dockfin ships hundreds of
Compose templates (WordPress, Ghost, Nextcloud, Grafana, n8n, …) with domains
and generated passwords wired up through magic variables.

## WordPress

1. Pick **WordPress with MariaDB** (or MySQL). The stack is created in the
   current environment and deployed.
2. Open the service. In **Domains**, the `wordpress` unit gets a generated
   `*.sslip.io` URL — replace or add your real domain, e.g.
   `blog.example.com`, and point DNS at the server for automatic HTTPS.
   See [Domains and SSL](domains-and-ssl.md).
3. Visit the domain and finish the WordPress installer.
4. Database passwords are generated and stored as `SERVICE_PASSWORD_*`
   environment variables. You do not need to copy them anywhere.

Uploads and the database live on named volumes, so redeploys keep your
content. Back the service up from its **Backups** section — see
[Backups](backups.md). Migrating an existing WordPress site: export the
database dump and `wp-content/uploads`, then follow
[Migration](migrate-to-dockfin.md).

## Any template

- **Environment Variables** shows the generated `SERVICE_*` values (managed)
  plus anything you add. Change a value and redeploy to apply it.
- **Domains** is per container: a stack with a web UI and an API can expose
  both, each with its own domain, port, force-HTTPS, and www redirect.
- **Persistent Storage** lists the volumes from the Compose file. To change
  mounts, edit the Compose file in **General** and redeploy.
- **Scheduled Tasks** runs cron commands inside a container (for example
  `wp cron event run --due-now`).

If a template is not in the catalog, deploy its upstream `docker-compose.yml`
as a [Compose application](deploy-compose.md) instead.
