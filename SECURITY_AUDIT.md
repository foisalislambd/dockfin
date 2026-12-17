# Security audit — 2.1.0

Review of the control plane, dashboard, `dfin`, deploy path, and GitHub Actions as of this release. Findings below are fixed in this version unless the row says otherwise.

## 2026-12-15 production audit (2.3.0)

Line-by-line review of the whole tree (API, store, deploy, dashboard,
installer, CI, template catalog) before production use with real user
data. The findings below are fixed in 2.3.0; the residual risks after them
are not, and are ranked so an operator can judge what they are accepting.
This section does not claim the product is "secure" — it records what was
found, what changed, and what is still owed.

### Fixed criticals, by area

- **Cross-tenant / IDOR.** Cross-team planting through env vars, shared
  vars, bundle imports, and foreign S3/DNS/git references; unscoped auth
  audit rows visible to other teams; a deployment lookup error failing
  another tenant's deployment; scheduled tasks exec-ing into another
  tenant's container by name; storage mounts reaching `/data/dockfin`
  (`.env`, other tenants), system trees, and `docker.sock`; server
  transfer copying foreign rows including private SSH keys; API tokens
  surviving team removal; terminal attach scoped to the team instead of
  the session owner.
- **Instance admin.** There was no instance-admin concept: any team
  owner/admin could reach instance settings (registration, OAuth, API
  allowed IPs, instance restore). `users.is_instance_admin` now exists
  (first user, backfilled oldest team owner, last admin irrevocable),
  enforced server-side and mirrored in the dashboard.
- **Domain claims.** Hostname uniqueness was a read-then-write check, so
  two tenants could claim one host and Traefik routing was
  nondeterministic. Claims are now a table with transactional
  claim/release and wildcard conflict checks.
- **Secrets at rest.** Sentinel, Cloudflare tunnel, and log-drain secrets
  and invitation tokens were plaintext in Postgres; recovery codes were
  spendable twice concurrently; backup dumps were world-readable; the
  session token was returned in JSON; empty API-token abilities silently
  became `*`; log redaction leaked DSNs and token shapes. All fixed;
  production boot refuses weak/placeholder master keys, a missing
  database URL, and a public database without TLS.
- **Compose / template hijack.** User compose kept `traefik.*` labels
  (claim another tenant's hostname), `container_name`, external
  volumes/networks/secrets, and `include:` escapes; database image and
  mount fields allowed flag injection and host mounts; ClickHouse's
  password was never applied and empty-password Redis was
  unauthenticated; shipped templates carried known default credentials.
  Template catalog is now validated by test, and `# ignore: true`
  templates are hidden from the catalog.
- **SSRF, including numeric IPs.** `inet_aton` forms (`2852039166`,
  `0xa9fea9fe`, `127.1`, octal) bypassed `net.ParseIP` checks in git,
  notify, scan, and secret-manager paths; allowlists overrode metadata
  blocking; `ProxyFromEnvironment` voided the dial policy; a Hostinger
  allowlist prefix check would have sent the bearer token to
  `developers.hostinger.com.evil.example`; fork-preview provenance
  failed open. All fixed; metadata is always blocked and notify ignores
  proxy environment variables.
- **First-register setup token.** The installer published the panel on
  plain HTTP and the first account to register owned the instance —
  anyone scanning the IP first claimed host root. Fresh installs now
  require the one-time `DOCKFIN_SETUP_TOKEN` the installer prints.
- **CDN / fonts removal.** The dashboard executed Monaco from a jsDelivr
  CDN in the admin origin and loaded Google Fonts on every page. Both are
  local now; the panel works offline and phones nowhere.
- **Install hardening.** `.env` creation race (world-readable master key
  window), unvalidated installer inputs (compose YAML injection),
  unhealthy installs exiting 0, dev Postgres/Redis published on the LAN
  with known passwords, STARTTLS silently downgrading to plaintext,
  MCP notifications executing deploy/stop, and permissive CI tokens are
  fixed. Release verification runs integration tests against Postgres.

### Residual risks (ranked, still open)

1. **Trust boundary: root + `docker.sock` + host SSH.** The panel
   container runs as root, mounts the Docker socket and host SSH keys,
   and bootstraps itself as a server. Any panel RCE, or any account that
   can deploy to that host, is effectively host root for every tenant on
   it. A privileged-helper split is the real fix; until then, treat
   panel compromise as host compromise.
2. **Plain HTTP until a domain/HTTPS is set.** Credentials and the
   session cookie cross the network in cleartext between install and
   HTTPS setup. The setup token stops instance claiming, not sniffing.
   Set the panel domain before inviting users.
3. **Shared Docker network per destination.** Containers on one
   destination can reach each other by IP; there is no per-tenant
   network isolation. A compromised app can probe neighbours' databases
   and services (auth still applies, but the network path exists).
4. **Privileged shared BuildKit + unpinned Railpack install.** Builds
   for all tenants share one privileged BuildKit daemon (cache poisoning
   and build-secret exposure across tenants), and the Railpack CLI is
   installed via unpinned `curl | bash` on production hosts.
5. **Supply chain.** GitHub Actions are pinned by major tag, not commit
   SHA; base images are floating tags, not digests; images are not
   cosign-signed and `install.sh` does not verify a digest; the install
   script is fetched from `main` and runs `curl https://get.docker.com |
   sh`. A compromise of any of those reaches every self-hoster.
6. **Secrets in host `ps` / `docker inspect`.** Database passwords and
   backup credentials still appear in process arguments and container
   env on target hosts, visible to anyone with host or Docker access.
   Moving them to stdin/env-files is designed but not done. File mounts
   are `chmod 644` on the host, so mounted config/secrets are
   world-readable to other host users (tightening may break non-root
   containers; owner decision pending).
7. **No backup encryption, key rotation, or ciphertext AAD.** Instance
   and app backups rely on storage access control, not encryption. The
   master key cannot be rotated without re-encrypting by hand, and
   ciphertexts are not bound to their field (a database writer could swap
   encrypted values between fields).
8. **Single-replica assumptions.** Rate limits and throttles are
   in-process unless the Postgres rate store is configured; the
   scheduler can double-run across replicas and deployment/job reclaim
   has no lease owner, so a second replica can steal live work. Run one
   replica until leases land.
9. **Unpinned and privileged templates.** 256 of 912 template service
   images use `:latest` or no tag, and some catalog templates
   legitimately request `privileged`, host networking, `cap_add`, or
   docker.sock mounts. Installing one is trusting that image with the
   host; the catalog does not warn per template yet.
10. **No step-up re-authentication.** Sensitive actions (instance
    restore, secret reveal, credential changes) rely on the session plus
    typed confirmations, not a fresh password/TOTP check.
11. **OIDC `email_verified` missing is treated as verified.** Providers
    that omit the claim can link an unverified email identity; only use
    providers that assert it, or disable OIDC registration.



## 2026-12-15 residual round (2.4.0)

Follow-up round against the ranked residuals above. Closed or narrowed:
panel non-root (uid 10001, capless, read-only rootfs, no host
`/root/.ssh` mount; installer seeds and pre-authorizes the bootstrap
key), per-environment network isolation (databases and internal stack
services off the shared network; only exposed containers on ingress),
per-app pinned BuildKit builders on a dedicated build network with
checksum-pinned Railpack, supply-chain pinning (Actions by SHA, base and
compose images by digest, cosign-signed release images with SBOM and
provenance, apt-repo Docker install with pinned GPG fingerprint,
installer pinned to the release tag with optional cosign verification,
weekly Dependabot bumps), backup encryption at rest with master-key
rotation support, step-up re-authentication for sensitive actions,
strict OIDC `email_verified` linking, API-token revocation on password
reset, optional Postgres-shared auth throttles, and 247 template images
pinned to version tags with the remainder allowlisted and test-enforced.

### Residual risks after 2.4.0 (ranked, still open)

1. **`docker.sock` is still host-root-equivalent.** Non-root, capless,
   and read-only shrink a panel RCE, but socket access alone can start a
   privileged container mounting the host, and the panel can rewrite its
   own compose/`.env` in the install-dir mount. The privileged-helper /
   socket-proxy split (allowlisted compose pull/up, inspect/exec) is
   still owed. Treat panel compromise as host compromise.
   *(Closed in 2.4.1 for migrated installs — see the 2.4.1 section
   below.)*
2. **Per-app builder is still privileged.** BuildKit-in-Docker requires
   it; per-app isolation bounds cache and network, not privilege, so a
   build escape is host-level. Rootless BuildKit is owed. Compose builds
   still use the daemon's shared builder cache, and per-app builders /
   cache volumes are not garbage-collected on app delete yet.
3. **Exposed containers still share the ingress network** with each
   other and the panel alias (Caddy destinations in particular), and the
   proxy joins environment networks that contain exposed containers.
   Databases and internal services are no longer reachable cross-tenant,
   but a compromised exposed app can still probe other exposed apps.
   PR preview deployments share the production environment network and
   can reach its database.
4. **Old plaintext backups remain plaintext** until re-run or deleted
   (they still restore; their S3 replica step fails until re-run).
   Dormant stored secrets keep needing the old master key until
   rewritten, and per-field ciphertext AAD binding for stored secrets is
   designed but not yet switched on (backup streams are AAD-bound).
5. **47 template image references still float** (37 unique refs,
   allowlisted with reasons in `templates/image-pin-allowlist.txt`;
   several are broken or private upstream and likely uninstallable).
   Privileged / host-network / docker.sock templates remain
   host-trusting by design, without a per-template warning yet.
6. **Step-up state is in-process.** A restart or replica switch means
   one extra prompt (fail-safe, never a bypass); OAuth-only accounts
   without TOTP must sign in again for sensitive actions. Scheduler
   leases and job reclaim are still single-replica assumptions, and
   auth throttles are only shared when
   `DOCKFIN_RATE_LIMIT_STORE=postgres` is set.
7. **Unchanged from 2.3.0:** plain HTTP until a domain/HTTPS is set;
   secrets visible in host `ps` / `docker inspect` on target hosts;
   file mounts `chmod 644` on the host.
8. **Pins need their bump process.** Digest/SHA pins freeze security
   updates if Dependabot PRs are ignored. Cosign verification in the
   installer only runs when cosign is already installed on the host, and
   the install command is still `curl | bash` — now from a release tag
   rather than `main`, but a tag is not immutable.

Verification owed on a real Docker host before trusting this round in
production: fresh install + register + bootstrap-self, self-update,
instance backup/restore, two-environment network isolation, railpack
and Dockerfile builds on the per-app builder, and the new CI image-smoke
job's first run.

## 2026-12-17 socket-proxy round (2.4.1)

Closes residual #1 from the 2.4.0 list above. The panel container no
longer mounts the host Docker socket or the host install directory.
Self-update moves to a new internal-only `dockfin-updater` helper
service (same image, `dockfin updater`) that alone holds `docker.sock`:
no published port, internal compose network only, every request
authenticated with the `DOCKFIN_UPDATER_TOKEN` shared secret
(installer-generated, ≥32 chars), and a strict image allowlist — the
helper will only `docker compose pull` / `up` the Dockfin image
itself, never arbitrary images, containers, commands, or compose
files. Auto-update keeps working through the helper; if the helper is
down, Settings shows a visible failed update status, and the manual
fallback (re-run the installer, or edit the pinned tag and
`cd /data/dockfin && docker compose pull && docker compose up -d`) is
documented in [docs/PRODUCTION.md](docs/PRODUCTION.md).

### Residual risks after 2.4.1 (ranked, still open)

1. **Unmigrated installs keep the old boundary.** The socket leaves
   the panel only when the installer is re-run from the v2.4.1 tag and
   rewrites compose. Until then the legacy socket mount and legacy
   self-update path remain, and panel compromise is still host
   compromise on that install.
2. **The updater and its token are host-root-equivalent.** The helper
   holds `docker.sock`; its surface is tiny (internal network, no
   published port, token auth, Dockfin-image-only allowlist), but a
   compromise of the helper process or disclosure of
   `DOCKFIN_UPDATER_TOKEN` from `.env` is host root. `.env` is now a
   host-root-grade secret as well as the master-key holder. Likewise
   unchanged: an account that can deploy to the host is effectively
   host root via SSH deploys, even though panel compromise alone no
   longer is.
3. **Per-app builder is still privileged.** As after 2.4.0: per-app
   isolation bounds cache and network, not privilege; rootless
   BuildKit is owed, compose builds share the daemon builder cache,
   and per-app builders/cache volumes are not garbage-collected on
   app delete yet.
4. **Exposed containers still share the ingress network**, and PR
   preview deployments still share the production environment network
   and can reach its database. Databases and internal services remain
   unreachable cross-tenant.
5. **Old plaintext backups remain plaintext** until re-run or deleted;
   dormant stored secrets keep needing the old master key until
   rewritten; per-field ciphertext AAD for stored secrets is still
   designed, not switched on.
6. **47 template image references still float** (allowlisted);
   privileged / host-network / docker.sock templates remain
   host-trusting by design, without a per-template warning yet.
7. **Step-up state is in-process** and scheduler leases / job reclaim
   are still single-replica assumptions; auth throttles are shared
   only with `DOCKFIN_RATE_LIMIT_STORE=postgres`.
8. **Unchanged from earlier rounds:** plain HTTP until a domain/HTTPS
   is set; secrets visible in host `ps` / `docker inspect` on target
   hosts; file mounts `chmod 644` on the host; digest/SHA pins freeze
   updates if Dependabot PRs are ignored; installer cosign
   verification only when cosign is already installed; install is
   still `curl | bash` from a release tag, and a tag is not immutable.

Verification owed on a real Docker host before trusting this round in
production: fresh install (panel has no socket/install-dir mount,
updater internal-only), auto-update end-to-end through the helper,
helper-down failed status in Settings, upgrade of a 2.4.0 install by
re-running the installer (token generated, legacy mounts gone), and
the manual update fallback.

## Fixed

| Area | What was wrong | Fix |
| --- | --- | --- |
| Project ACL | `enforceProjectACL` only matched `/api/v1/{projects,applications,services,databases,environments,deployments}/{uuid}`. A member limited to specific projects could still reveal environment variables, create resources, run scheduled tasks (including commands on the server), cancel deployments, move a resource, deploy by id while signed in, and use the MCP tools. | `requireResourceAccess` / `allowResource` check the resource’s project. Create, move, scheduled tasks, env vars, deployment cancel, session deploy-by-id, and MCP reads and deploys use it. A denial is the same 404 as a missing resource. Webhook secrets and API tokens stay team-scoped; the extra check runs for a session cookie. |
| SSRF | Git smart-scan and registry tag lookup used a plain HTTP client, so the control plane could be pointed at link-local or metadata addresses. | Both use `notify.Client` with the same policy as notification webhooks: private, loopback, link-local, and metadata addresses are refused unless allowlisted. Docker pull on the target server is unchanged. A private Git host scanned from the panel needs an allowlist entry. |
| Metrics | An empty `DOCKFIN_METRICS_TOKEN` left `/metrics` public, including in production. | Production refuses `/metrics` until the token is set. Development and tests with no config still serve it. Startup logs a warning when production has no token. |
| Deploy claim | Two workers could both observe a queued deployment and start it. | `ClaimDeployment` updates only a row that is still `queued`. |
| Server transfer | After a move, `scheduled_backups.s3_storage_id` was cleared but the replica rows in `scheduled_backup_s3_storages` could still point at the old team’s storage. Health and metrics team updates ignored errors. | Replica rows for those backups are deleted. The team updates return their errors. |
| Scheduler cancel | `Stop` cancelled the loop, but backup, task, and cleanup work used `context.Background()`. | Those goroutines use the loop context. |
| Job work on the request | On-demand image scans, Docker cleanup, and instance backup ran inside the HTTP handler (SSH and dumps on the request context). | They enqueue a Postgres job and return `202`. See below. |

## Background jobs

Deploys already have a durable `deployments` row, an in-memory dispatcher, and crash reclaim. Replacing that queue was not useful. Transfers are one database transaction and stay synchronous. Audit retention and sentinel sampling stay on the scheduler.

On-demand scans, Docker cleanup, and instance backup are the long SSH or dump calls that blocked a request. They now go through `background_jobs` (migration `00044`):

- Claim with `FOR UPDATE SKIP LOCKED` and a 12 minute lease (longer than the 10 minute run timeout, so a slow job is not started twice)
- Two workers, one second poll
- Three attempts, backoff `attempts² × 10s`
- Per-run timeout of 10 minutes
- Cancel only while the job is still `queued`
- Status at `GET /api/v1/jobs` and `dfin jobs`

Scheduled backups and cleanups still run from the scheduler and keep their own execution tables.

## Reviewed and left as they are

- SQL for the transfer uses a fixed list of table names, not request input.
- Scheduled task commands are shell-quoted. Server exec is limited to owners and admins.
- Container file paths go through `CleanPath`.
- Session cookies are `HttpOnly` and `SameSite=Lax`. CORS does not combine `*` with credentials. The dashboard sends a Content-Security-Policy. OAuth uses PKCE. WebAuthn’s relying party comes from `DOCKFIN_PUBLIC_URL`, which must now be absolute.
- Login is rate limited. Webhook HMAC is required unless `DOCKFIN_ALLOW_UNSIGNED_WEBHOOKS=1` (default off). The master key must be at least 32 characters, and the example key is refused outside development.
- Query-string webhook secrets (`?secret=`) stay accepted so existing hooks keep working. GitLab system hooks now accept only the `X-Gitlab-Token` header; a `?token=` query value is ignored so it cannot land in access logs. Request logs record `URL.Path`, not the raw query.
- OpenAPI `info.version` stays `dev`. The product version is `VERSION.md`. A test asserts the spec version.

## 2026-11-25 — tests that found defects

| Area | What was wrong | Fix |
| --- | --- | --- |
| Crashed job | `RequeueExpiredJobs` marked a last-attempt job failed and stopped. A deletion kept an empty `delete_error`, so the dashboard showed it as still deleting and hid Retry. A start/stop/restart stayed on `stopping`, `starting`, or `restarting`. | The same update writes `delete_error` on the tombstone, or sets the resource status to `error` for a power job. |
| Domain field | `NormalizeDomains` turned `javascript:alert(1)`, `not a host`, and `0/..` into values that could be stored and emitted into proxy config or links. `isValidHostnameList` accepted the host label `javascript` because the port was discarded before the check. | Normalization rebuilds `scheme://host[:port][/path]` and drops whitespace, quotes, non-numeric ports, and `..` segments. The API rejects an entry the normalizer drops. Fuzz seed `0/..` is kept under `internal/proxy/testdata`. |

Reviewed in the new matrix and left as they are: unauthenticated API calls return 401, a member limited to one project gets 404 for another project’s application and env vars, a second registration is refused, the session cookie is `HttpOnly` and `SameSite=Lax` without `Secure` on plain HTTP, CORS does not echo an unknown origin, and a project name containing SQL text is stored as data.

## Dependency scan

`govulncheck ./...` with Go 1.26.12 reports no vulnerabilities in code this module calls. One advisory remains in a required module that this code does not call.

Updated:

- `golang.org/x/crypto` v0.58.0, `golang.org/x/text` v0.43.0, `github.com/go-chi/chi/v5` v5.3.0, `github.com/jackc/pgx/v5` v5.9.2
- `go.mod` toolchain `go1.26.12`. The API image builds `FROM golang:1.26.12-alpine`. GitHub Actions already uses `go-version: 1.26.x`, which tracks the current 1.26 patch.
- Dashboard: Vite 8.3.6, Monaco 0.57.0, and a `dompurify` override at 3.4.17. `npm audit` in `apps/web` and `website` reports 0 vulnerabilities.

The standard library findings (`net/http`, `crypto/tls`, `crypto/x509`, `mime/multipart`, and others) are fixed by Go 1.26.12, including `GO-2026-6859` (HTTP/1 `MaxBytesReader` header race, CVE-2026-97054) and the 1.26.12 set `GO-2026-7037`, `GO-2026-7039`, `GO-2026-7049`, `GO-2026-7051`, `GO-2026-7052` (net/http and mime/multipart CPU/memory issues reachable from the API server). Dockfin reads JSON bodies through `MaxBytesReader`. A binary built with 1.26.11 or older is still exposed; release builds must use 1.26.12 or newer.

`GO-2026-5932` is still recorded against `golang.org/x/crypto`. The fix is only in a commit after v0.58.0, and this code does not call the affected symbol. Dockfin stays on the latest release, v0.58.0.

## 2026-11-25 — second pass

| Area | What was wrong | Fix |
| --- | --- | --- |
| Overview | A member limited to one project still received every project, deployment, and the hidden application id from `GET /overview`. | `redactOverview` filters those lists and resource counts. Deploy-window and queue totals are zeroed for a restricted member. |
| Deploy freeze | Unfreeze sent an untyped actor, and Postgres rejected `deploy_frozen_by` (`42804`, uuid versus text). The handler returned 500. | The SQL casts `$6::uuid` and the store always passes a `uuid.UUID` (`uuid.Nil` when unfreezing). |
| Server import | An incomplete bundle reached `ImportServer`, which returned a plain error and became a 500. | The handler returns 400 `server bundle is incomplete` before the store call. |
| S3 and Hostinger | A storage endpoint or a custom Hostinger base URL was requested as given, including metadata addresses. | `netsafe.ValidateHTTPURL` blocks metadata, link-local, and (unless private is allowed) loopback and RFC1918. Hostinger additionally allows only `developers.hostinger.com`, `127.0.0.1`, and `localhost`. |
| Runner docker args | `StartArgs` appended an unvalidated image, so `--privileged` became a docker flag. A hook path could contain `..`, a colon, or a NUL and be spliced into `-v`. | Image, CPU, memory, and absolute paths are validated. `:` and NUL are rejected so they cannot add another mount. |
| Env files | `FormatEnvFile` wrote a raw key, so a newline in the key injected another assignment. A quoted value with a backslash was unescaped in the wrong order, turning `\\n` into a newline. | Invalid keys are skipped. Quoted values escape `\` before `"`. Parsing walks escapes left to right. |
| Database and backup paths | An id or filename containing `..` or a separator could leave `/data/dockfin`. | `HostDataDir`, `DumpPath`, and backup retention globs fall back to `invalid` and reject `..`. |
| Git remotes | An scp-style remote could contain `;` or `&`. `ValidateRemote` also treated a trimmed shorthand as safe while the raw string still had leading space; that was a test bug. IPv4-mapped metadata addresses were not classified as link-local. Shorthand `file:/0` and `169.254.169.254/0` were accepted, and `http://0169.254.169.254` was accepted because `net.ParseIP` rejects a leading zero. | Shell metacharacters are rejected. Shorthand must be a single `owner/name` with a letter in each part, no colon, and no metadata address. `ParseIPLoose` reads dotted IPv4 with leading zeros so `0169.254.169.254` is the link-local metadata address. |
| GitLab system hook | A body of `null` unmarshals to a nil map and panicked in `NormalizeGitLabSystemHook`. | A nil object is an invalid hook. |
| GitHub webhook | Signature comparison is HMAC-SHA256. A 90 second fuzz run found no accepted bad signature. GitLab application hooks compare `X-Gitlab-Token` in constant time; they are not HMAC. | No code change. |
| Application clone | `copyResourceExtras` dropped `IsPreview`, so a preview application cloned as a normal one. | The copy sets `IsPreview`. |
| `dfin apps create --build-pack` | The flag was converted to `build_pack` and then deleted from the JSON body, so the server never received the pack. | The delete was removed. |
| Project dialog | Description used the default required input, so Create did nothing when the description was empty. | Description is optional. |
| Repository parser | `ParseRepo` replaced the first colon, so `https://github.com/acme/web` was parsed as host `https`. `git@` URLs only worked by accident. | `git@host:path` is rewritten to an ssh URL. HTTPS URLs are parsed as written. Metadata hosts and `..` path segments are rejected. |
| Environment keys | `POST /env-vars` stored a key containing a newline, which can become a second assignment when the file is rendered. | Keys must match `ValidEnvKey` (`[A-Za-z_][A-Za-z0-9_.]*`). |
| Application domain | `isValidHostnameList` accepted `http://169.254.169.254/latest`, and the API stored it and returned it as a link. | The host is rejected when `BlockedFetchHost` matches. |
| Traefik host rule | A domain with a space still produced a Host rule for `not a host`. | Rules skip hosts that are not a hostname. A leading `*.` wildcard is allowed. |
| Volume dump path | `dumpContainerDirCmd` accepted an output path containing `..`. | The command builder returns an error for `..` in the path or container name. |
| App backup filename | `DefaultAppBackupFilename` sliced the first 8 characters of a short id and panicked. | Shorter ids are used whole. |

### Scanner exclusions

CI runs `staticcheck` (SA* and the checks not listed below), `gosec` with `.gosec.json`, `govulncheck`, and `npm audit --audit-level=high`.

staticcheck ignores, each one existing style or unfinished call sites rather than a defect in a called path:

- `U1000` unused funcs kept for deploy and DNS parity: `pruneAppImages`, `waitStartPeriod`, `swarmStackOverrides`, `zoneFromHost`, `removeResourceScopedNetwork`, `scanOnServer`, `dialServerForTeam`, `openAPIRoute`
- `ST1000`, `ST1005` comment style
- `ST1003` initialisms. Exported names use `Api` (`ApiToken`) to match `api_tokens`. Renaming them to `API` would be a Go-only break
- `S1009`, `S1011`, `S1021` nil-len and declaration style
- `SA1019` `chimw.RealIP` is only installed when `DOCKFIN_TRUST_PROXY` is set, so a client cannot supply the forwarded address

gosec rules excluded, with the reason:

| Rule | Why it stays |
| --- | --- |
| G101 | Field names and the default runner image, not embedded secrets |
| G104 | `Response.Body.Close` errors after the body is already consumed |
| G115 | Integer conversions on counters and file sizes that are range-checked by the caller |
| G118 | Goroutines that intentionally outlive the request (scheduler, runner provision) |
| G124 | OAuth cookies are `SameSite=Lax`. `Secure` follows the panel URL; tests and plain HTTP installs do not set it |
| G204 | `pg_dump`, `pg_restore`, and `docker` use argument vectors, not a shell string |
| G304 / G703 | Template and compose paths are under the configured template directory or the service data dir |
| G306 | The bootstrap public key is `0644`. The private key is `0600` |
| G702 | `git clone` builds an argument vector. gosec flags the `...` expansion |
| G704 | Outbound URLs go through `netsafe.ValidateHTTPURL` or the Hostinger host allowlist |
| G710 | Request bodies are already limited by `maxJSONBody` |
