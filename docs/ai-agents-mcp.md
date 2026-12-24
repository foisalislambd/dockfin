# AI agents: operate Dockfin with MCP

Dockfin has a built-in MCP (Model Context Protocol) server. An AI agent —
Claude, Cursor, or any MCP client — can list your resources, deploy apps,
read logs, manage env vars and domains, and run backups, within the scopes
you grant its token. Every call is written to the audit log.

Protocol and token details: [MCP.md](MCP.md). This guide is the practical setup.

## 1. Create a token

Sidebar **MCP** → create a token. Pick the smallest scopes that do the job:

| Scope | Grants | Use it for |
|---|---|---|
| `read` | List/get/logs | "Why is my app down?" investigations |
| `write` | Create/update, env vars, domains | Setting up new resources |
| `deploy` | Deploy/start/stop/restart | Shipping and restarting |
| `destructive` | Delete/restore (needs `confirm=true` per call) | Cleanup, restores |
| `admin` | Instance settings, panel update | Instance admins only |

Set an expiry (max 365 days). The token (`dfmcp_…`) is shown once — copy it
into your client's config, never into a repo or chat.

Safe defaults:

- One token per agent/client, so you can revoke one without breaking others.
- Start with `read` + `deploy`. Add `write`/`destructive` only when needed.
- Destructive tools also require `"confirm": true` in the call, so the agent
  must state intent explicitly.
- Revoke tokens you no longer use (MCP page → Revoke). Revocation is instant.
- Tokens are bound to one user + team and stop working if that user leaves
  the team or loses the role the scope needs.

## 2. Connect your client

Endpoint: `https://panel.example.com/mcp` with header
`Authorization: Bearer dfmcp_...`.

Claude Code:

```bash
claude mcp add --transport http dockfin https://panel.example.com/mcp \
  --header "Authorization: Bearer dfmcp_..."
```

Cursor / generic MCP client config (`.cursor/mcp.json` or equivalent):

```json
{
  "mcpServers": {
    "dockfin": {
      "url": "https://panel.example.com/mcp",
      "headers": {
        "Authorization": "Bearer dfmcp_..."
      }
    }
  }
}
```

Stdio-only clients: the Dockfin binary bridges stdio to the HTTP endpoint.

```json
{
  "mcpServers": {
    "dockfin": {
      "command": "dockfin",
      "args": ["mcp"],
      "env": {
        "DOCKFIN_MCP_URL": "https://panel.example.com/mcp",
        "DOCKFIN_MCP_TOKEN": "dfmcp_..."
      }
    }
  }
}
```

Keep the token in the client's own config/env, out of version control. If a
config file must be shared, reference an environment variable instead of
pasting the token.

## 3. Example prompts

Read-only (works with a `read` token):

```text
List my Dockfin projects and tell me which applications are not running.
Check the last deployment of the "web" app — did it fail, and why?
Show the last 100 log lines of the api service and summarize any errors.
Which backups ran this week, and did any fail?
```

Deploy (needs `deploy`):

```text
Deploy the "web" application and watch the deployment until it finishes.
Restart the api service, then confirm it reports running.
```

Set up (needs `write`, plus `deploy` to ship):

```text
Create a project "shop" with a PostgreSQL database and a Next.js app from
github.com/me/shop on port 3000. Set NEXT_PUBLIC_API_URL as a build-time
variable, add the domain shop.example.com, then deploy.
Deploy the WordPress template into the "blog" project and give me its URL.
Set CORS_ORIGINS=https://shop.example.com on the api app and redeploy it.
```

Careful operations (needs `destructive`; the agent must confirm):

```text
Restore yesterday's backup into the staging database. Show me which backup
you picked before you run it.
Delete the old "test" application and its containers.
```

Good agent hygiene: ask the agent to state what it will change before
write/destructive calls, and review the **Audit** page (category `mcp`)
afterwards — it records tool, scopes, outcome, and target, never secret values.

## 4. Limits

- 120 tool calls/minute per token; results are capped and secrets redacted.
- Env var values, passwords, and keys are write-only through MCP — an agent
  can set them but never read them back.
- Instance admins can disable the MCP server in **Settings → MCP server**.

## Tool catalog

`tools/list` only returns tools your token's scopes allow. Full catalog:

**applications**

| Tool | Scope | What it does |
|---|---|---|
| `add_domain` | write | Add a domain to an application (validated and claimed instance-wide). |
| `application_logs` | read | Tail an application's container logs (max 500 lines, secrets redacted). |
| `create_application` | write | Create an application. build_pack: dockerfile (git_repository or inline dockerfile), dockercompose (git_repository or docker_compose_raw), dockerimage (docker_registry_image_name), static, railpack. Destination via destination_id or server_id. Env var values are write-only. |
| `delete_application` | destructive | Delete an application and clean up its containers (queued). Options default to true. |
| `delete_env_var` | destructive | Delete an application environment variable by var_id, or by application id + key (manage grant required). Requires confirm=true. |
| `list_domains` | read | List domains assigned to an application. |
| `list_env_vars` | read | List an application's environment variables with masked values. |
| `redeploy_application` | deploy | Redeploy an application, optionally forcing a rebuild. |
| `remove_domain` | destructive | Remove a domain from an application. Requires confirm=true. |
| `restart_application` | deploy | Restart an application's containers (queued). |
| `set_env_var` | write | Create or update an application environment variable (manage grant required). The value is never echoed. |
| `start_application` | deploy | Start an application's containers (queued). |
| `update_application` | write | Update safe application fields only (name, description, git repo/branch, build pack, base/compose/dockerfile locations, ports, registry image, `preview_can_access_production_network`). Previews are network-isolated from production by default; enabling that field requires team admin/owner and never applies to public (fork) previews. Host-impacting fields, domains and destination changes are not available here. |

**audit**

| Tool | Scope | What it does |
|---|---|---|
| `list_audit_logs` | read | List this team's audit logs (team admin/owner only, like the API; capped). |

**backups**

| Tool | Scope | What it does |
|---|---|---|
| `create_backup` | write | Run a manual backup now for a database, service or application (manage grant required). |
| `delete_backup` | destructive | Delete a backup execution record and its remote file (S3 copies are kept). Requires confirm=true. |
| `list_backup_destinations` | read | List S3 backup destinations. Access/secret keys are never returned. |
| `list_backup_schedules` | read | List scheduled backup configurations visible to the caller. |
| `list_backups` | read | List backup executions, optionally for one resource (resource_type + resource_id). |
| `restore_backup` | destructive | Restore a finished backup over the live resource (manage grant required). Requires confirm=true. |

**core**

| Tool | Scope | What it does |
|---|---|---|
| `deploy_application` | deploy | Queue a deployment for an application. |
| `deploy_service` | deploy | Queue a deployment for a compose service. |
| `get_application` | read | Get a single application by UUID. |
| `list_applications` | read | List applications in the current team. |
| `list_databases` | read | List databases in the current team, optionally filtered by environment. |
| `list_projects` | read | List projects in the current team. |
| `list_servers` | read | List servers registered in the current team. |
| `list_services` | read | List one-click / compose services in the current team. |
| `stop_application` | deploy | Stop a running application. |

**databases**

| Tool | Scope | What it does |
|---|---|---|
| `create_database` | write | Create a database (postgresql, mysql, mariadb, mongodb, redis, keydb, dragonfly, clickhouse, sqlite). A password is generated if omitted and is never returned; call start_database to deploy it. |
| `database_logs` | read | Recent container logs for a database (capped, secrets redacted). |
| `delete_database` | destructive | Delete a database and (by default) its data. Requires confirm=true. |
| `get_database` | read | Get one database with connection host/port/user/database; the password is masked/absent. |
| `restart_database` | deploy | Restart a database by recreating its container (data volume is kept). |
| `start_database` | deploy | Start (deploy/recreate) a database container. |
| `stop_database` | deploy | Stop a database container (data is kept). |

**deployments**

| Tool | Scope | What it does |
|---|---|---|
| `cancel_deployment` | deploy | Cancel a queued or in-progress deployment. |
| `get_deployment` | read | Get one deployment with its recent logs (capped, secrets redacted). |
| `list_deployments` | read | List deployments, optionally filtered by application_id, service_id and/or status. |

**notifications**

| Tool | Scope | What it does |
|---|---|---|
| `list_notifications` | read | List notification channels (team admin/owner only, like the API); destinations and secrets are masked. |
| `test_notification` | write | Send a test message on an enabled notification channel (team admin/owner only). |

**projects**

| Tool | Scope | What it does |
|---|---|---|
| `create_environment` | write | Create an environment in a project. |
| `create_project` | write | Create a project (unrestricted members only, like the HTTP API). A default environment is created with it. |
| `delete_environment` | destructive | Delete an empty environment from a project. |
| `delete_project` | destructive | Delete an empty project. Refused while environments still contain resources. |
| `get_project` | read | Get a project with its environments. |
| `list_environments` | read | List environments in a project. |
| `update_project` | write | Rename a project or change its description. |

**scheduled tasks**

| Tool | Scope | What it does |
|---|---|---|
| `create_scheduled_task` | write | Create a cron task running a command in a resource's container (manage grant required). |
| `delete_scheduled_task` | destructive | Delete a scheduled task (manage grant required). Requires confirm=true. |
| `list_scheduled_tasks` | read | List scheduled (cron) tasks, optionally for one resource. |
| `run_scheduled_task_now` | deploy | Run a scheduled task immediately (manage grant required). |

**servers**

| Tool | Scope | What it does |
|---|---|---|
| `add_server` | write | Add a server (team admin/owner only, like the HTTP API). Auth is by existing private_key_id or a write-only private_key PEM that is stored encrypted and never echoed. Password auth is not supported by Dockfin servers. |
| `delete_server` | destructive | Delete a server (team admin/owner only). Refused while it still has applications, services or databases. |
| `get_server` | read | Get one server. Never returns SSH keys or passwords; ip/port/user only for unrestricted members. |
| `test_server` | write | Test SSH reachability and Docker on a server and update its status (team admin/owner only). |

**services**

| Tool | Scope | What it does |
|---|---|---|
| `delete_service` | destructive | Delete a service and (by default) its volumes/configuration. Requires confirm=true. |
| `deploy_template` | deploy | Create a service from a one-click template (slug or name) in an environment and queue its deployment (deploy=false to only create). |
| `get_service` | read | Get one service with its compose units (name/image). Compose content/secrets are not returned. |
| `list_templates` | read | Search the one-click service template catalog by text and/or category. |
| `restart_service` | deploy | Restart a deployed service's containers. |
| `service_logs` | read | Recent logs for a service container (capped, secrets redacted). |
| `start_service` | deploy | Deploy/start a service (queues a service deployment). |
| `stop_service` | deploy | Stop a service's containers (data is kept). |

**system**

| Tool | Scope | What it does |
|---|---|---|
| `get_instance_settings` | admin | Get instance settings (instance admin only); SMTP username masked, passwords/keys absent (only *_set flags). |
| `get_version` | read | Dockfin version of this panel. |
| `panel_https_status` | admin | Panel HTTPS certificate status (instance admin only, like the API; enabled/state/expiry). |
| `renew_panel_https` | admin | Force panel HTTPS certificate renewal in the background (instance admin only); poll panel_https_status. Requires confirm=true. |
| `system_health` | read | Panel health: status, version and whether the MCP server is enabled. |
| `update_instance_settings` | admin | Update safe instance settings only (name, timezone, public URL/IPs, registration, tracking, DNS validation, sponsorship popup, update channel/frequencies, auto-update). Security fields stay panel-only. Requires confirm=true. |
| `update_now` | admin | Start a panel update now via the updater helper (instance admin only). Requires confirm=true. |
| `updater_status` | admin | Status of the dockfin-updater helper (instance admin only, like the API; no tokens are exposed). |

**teams**

| Tool | Scope | What it does |
|---|---|---|
| `get_current_team` | read | Get the team this MCP session is bound to, with the caller's role. |
| `list_team_members` | read | List team members; emails are included only for team admins/owners. |
| `whoami` | read | Who this MCP session acts as: user, team, role, granted scopes and instance-admin flag. |
