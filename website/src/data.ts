export const VERSION = "2.7.6";
export const GITHUB = "https://github.com/foisalislambd/dockfin";
export const INSTALL = `curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v${VERSION}/scripts/install.sh | sudo bash`;
export const docs = (p: string) => `${GITHUB}/blob/main/docs/${p}`;
export const features = [
  ["HTTPS on a bare IP", "No domain? Let's Encrypt IP certificate on https://your-server-ip — auto-renewed. No self-signed warning."],
  ["AI agents run the panel", "Built-in MCP server with 75 tools. Claude or Cursor deploys, checks logs and manages apps for you."],
  ["Per-service domains", "Compose web, api and worker each get their own domain and SSL. Magic SERVICE_URL vars included."],
  ["400+ one-click templates", "WordPress, n8n, Vaultwarden and hundreds more. Pick, deploy, done."],
  ["Encrypted backups", "AES-256-GCM backups to local disk or S3. Restore databases and volumes from the panel."],
  ["Panel with no docker.sock", "The panel runs non-root and socket-free. A tiny helper handles self-update only."],
  ["Preview deployments", "Every pull request gets a preview URL — isolated network, no production secrets."],
  ["Git push, auto deploy", "GitHub, GitLab, Gitea and Bitbucket webhooks. Live logs, one-click rollback."],
  ["Teams and audit log", "Owner, admin, member roles. 2FA, passkeys, step-up auth, full audit trail."],
] as const;
export const faqs = [
  ["What is Dockfin?", "A self-hosted PaaS panel. Install it on your VPS and deploy apps, databases and one-click services from a dashboard — like Coolify, Heroku or Vercel, but on your own server."],
  ["What do I need to run it?", "An Ubuntu or Debian VPS with a public IP and ports 80/443 free. One command installs Docker, Dockfin and its database."],
  ["Do I need a domain for HTTPS?", "No. Dockfin gets a real Let's Encrypt certificate for your server IP. Add a domain later and it gets its own certificate automatically."],
  ["Is it free?", "Yes. MIT-licensed and free forever. You only pay for your VPS."],
  ["How is it different from Coolify?", "Same job, different build: one Go image, panel with no docker.sock, HTTPS on a bare IP, and a built-in MCP server so AI agents can operate the panel. See the compare page."],
  ["Can an AI agent deploy for me?", "Yes. Create an MCP token in the panel, connect Claude Code or Cursor, and ask it to deploy. Scopes and confirmations keep destructive actions safe."],
  ["How do updates work?", "One click in Settings, or auto-update. A small helper container pulls the new image and recreates the panel; your apps keep running."],
  ["Where is my data?", "On your server. Secrets are encrypted in Postgres, backups are encrypted, and nothing phones home."],
] as const;
