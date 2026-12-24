# Getting started

Dockfin deploys your apps on your own server. You need a Ubuntu or Debian VPS
with a public IP and root SSH access. Ports 80 and 443 must be free (the proxy
uses them); the panel itself listens on 8000.

## 1. Install

```bash
curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.7.5/scripts/install.sh | sudo bash
```

The installer installs Docker if needed, starts Dockfin under `/data/dockfin`,
and prints a one-time setup link. Open it and register the first admin account
promptly — the setup token in the link is what stops a stranger who finds the
panel first from claiming it.

The install registers this VPS as a server automatically. To deploy to other
servers, add them under **Servers** with an SSH key.

## 2. Create a project

**Projects → New project.** A project starts with a `production` environment.
Applications, databases, and services live inside an environment.

## 3. Deploy something

Inside the environment, choose **New resource**:

- **Application** — from a Git repo, a Dockerfile, a Compose file, a Docker
  image, Railpack (auto-detect), or static files. See [Deploy guides](deploy.md).
- **Database** — PostgreSQL, MySQL, MariaDB, MongoDB, Redis, and more.
- **Service** — one-click Compose templates (WordPress, Grafana, n8n, …).
  See [WordPress / templates](deploy-wordpress.md).

Set the **port** your app listens on inside its container (Next.js/Node 3000,
Go 8080, Python 8000, nginx 80). Dockfin warns when the default 80 was not
detected from your app.

## 4. Add a domain

In the resource's **Domains** section, add your domain or click
**Generate free domain** for a temporary `*.sslip.io` URL. Point DNS at the
server and Dockfin gets a Let's Encrypt certificate automatically.
See [Domains and SSL](domains-and-ssl.md).

## 5. Environment variables

Add variables in **Environment Variables**. They apply on the next deploy.
See [Environment variables](environment-variables.md).

## Next steps

- [Deploy guides](deploy.md) — static, Next.js, Node, Go, Python
- [Compose: web + API + database](deploy-compose.md)
- [Git push auto-deploy and previews](git-auto-deploy.md)
- [Backups](backups.md)
- [AI agents (MCP)](ai-agents-mcp.md) — let Claude/Cursor operate the panel
- [Troubleshooting](troubleshooting.md)
