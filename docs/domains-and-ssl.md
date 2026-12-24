# Domains and SSL

Every web-facing resource can have domains. The proxy (Traefik or Caddy)
routes by hostname to the container port and gets Let's Encrypt certificates
automatically for custom domains.

## Add a domain to an application

Application → **Domains**: type the domain, click **Add** (or press Enter),
then **Save** and redeploy. Add as many as you need — each one is a separate
chip; removing a chip removes only that domain.

**Generate free domain** appends a temporary `*.sslip.io` URL. It never
replaces domains you already added. Magic domains stay on HTTP (no
certificate — shared magic DNS would hit Let's Encrypt rate limits), so use
them for testing, then switch to a real domain.

## Point DNS at the server

Create an `A` record for the domain pointing at the server's public IP
(`AAAA` for IPv6). The Domains section shows the exact records and checks
whether they resolve to this server. A wildcard record (`*`) covers future
subdomains, including preview deployments.

If the domain is on Cloudflare, Dockfin can create the A record for you when
a Cloudflare token is connected (**Security → Cloud tokens**). Keep the record
**DNS only** (grey cloud) while the certificate is issued.

## HTTPS

- Custom domains get HTTPS automatically once DNS points at the server.
- **Force HTTPS redirects** (application settings) sends HTTP to HTTPS.
  Redeploy to apply.
- **WWW redirect** can keep both `www` and the bare domain, or redirect one
  to the other, optionally as a permanent 301.
- Certificate issuance needs ports 80/443 reachable from the internet and
  correct DNS. If it fails, see [Troubleshooting](troubleshooting.md#ssl-certificate-fails).

## Domains per service (Compose stacks and templates)

Services and Compose applications expose domains **per container**: service →
**Domains** lists each unit with its own domain, internal port, force-HTTPS,
www redirect, permanent redirect, and search-index blocking (noindex). A
typical stack:

```text
web  -> app.example.com   (internal port 3000)
api  -> api.example.com   (internal port 8080)
db   -> (no domain)
```

Only give domains to containers that serve HTTP. Databases stay private on
the Docker network.

## Panel domain

The Dockfin panel itself can get a domain and HTTPS under
**Settings → Domain**. Until then it is reachable on the server IP
(HTTPS with an IP certificate, or `http://SERVER_IP:8000`).
