# MCP server

Dockfin exposes a Model Context Protocol (MCP) server so AI agents can
inspect and operate one team's resources. It is on by default and
token-gated; instance admins can turn it off in **Settings → MCP server**
(`is_mcp_server_enabled`). Manage tokens from the sidebar **MCP** page.

## Endpoints

| Endpoint | Auth | Notes |
|---|---|---|
| `POST /mcp` | MCP token (`dfmcp_…` Bearer) | Preferred. Stateless Streamable HTTP, JSON-RPC 2.0. `GET`/`DELETE` answer 405. |
| `POST /api/v1/mcp` | Browser session or REST API token | Back-compat. API-token abilities map to scopes (below). |
| `GET /api/v1/mcp` | Session / API token | Probe: server info + tools the caller may call. |

Protocol revisions negotiated on `initialize`: `2025-06-18`,
`2025-03-26`, `2024-11-05`. Supported methods: `initialize`, `ping`,
`tools/list`, `tools/call`, `notifications/*` (202, no body). Batches are
accepted (max 20); bodies are capped at 1 MiB. A browser `Origin` header,
when present, must match the panel host/public URL (DNS-rebinding defence).

## MCP tokens

Create tokens in the dashboard (sidebar **MCP** page) or via
`POST /api/v1/mcp-tokens` (browser session + step-up re-auth). The
plaintext (`dfmcp_` + 32 random bytes) is shown **once**; only its SHA-256
hash is stored. Tokens are bound to one user + team, can expire
(`expires_in_days`, 0 = never, max 365), and can be revoked instantly
(`DELETE /api/v1/mcp-tokens/{id}`). A token stops working when it expires,
is revoked, or its user leaves the team.

Scopes:

| Scope | Grants | Who can mint |
|---|---|---|
| `read` | Read tools (any scope also implies read) | Any team member |
| `write` | Create/update tools | Team admin/owner |
| `deploy` | Deploy/start/stop/restart tools | Team admin/owner |
| `destructive` | Delete/restore tools (also implies write) | Team admin/owner |
| `admin` | Instance-level tools (implies all) | Instance admin only |

Scopes are re-checked against the caller's current role on every
request: if the user stops being an instance admin, `admin` is stripped,
and a team admin demoted to member keeps only `read` on dedicated MCP
tokens. On the legacy `/api/v1/mcp` path a plain member's REST
`root`/`write` API token never gains `destructive`/`admin`. Destructive tools additionally
require `"confirm": true` in the arguments. `tools/list` only returns
tools the token may call, each annotated with `scope`, `group` and
`destructive`.

REST API-token abilities map to scopes on `/api/v1/mcp`: `read` → read,
`deploy` → read+deploy, `write` → read+write+deploy, `root` → all scopes
(admin still requires instance-admin status). Browser sessions get
read+write+deploy, plus destructive for team admins/owners and admin for
instance admins. Project ACLs apply inside tools exactly as in the API.

Limits and audit: 120 tool calls/minute per token (protocol methods are
bounded separately); tool results are capped at 256 KiB; failed token auth is
rate-limited per IP. Every `tools/call` is written to the audit log
(category `mcp`) with tool name, scopes, outcome and the target resource
UUID — never argument values. Team admins can review it at
`GET /api/v1/mcp/activity`; `GET /api/v1/mcp/tools` returns the grouped
catalog for the UI.

## stdio clients

For MCP clients that only speak stdio, the Dockfin binary bridges
newline-delimited JSON-RPC to the HTTP endpoint:

```bash
DOCKFIN_MCP_TOKEN=dfmcp_... dockfin mcp
# optional: DOCKFIN_MCP_URL=https://panel.example.com/mcp
# default URL: http://127.0.0.1:8000/mcp
```

Example client config:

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
