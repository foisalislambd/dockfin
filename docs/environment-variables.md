# Environment variables

Each application, database, and service has **Environment Variables**.
Changes apply on the **next deploy** (or restart for databases) — saving a
variable does not restart a running container.

## Add a variable

**Add**, then set key and value. Options:

- **Runtime** — available to the running container. On by default.
- **Buildtime** — available while building. Required for values baked into
  the build, e.g. `NEXT_PUBLIC_*` / `VITE_*`. A variable can be both.
- **Build secret** — buildtime value passed as a BuildKit secret, not stored
  in image layers.
- **Multiline** — value may contain newlines (keys, certificates).
- **Literal** — do not expand `{{...}}` references in the value.
- **Lock** — prevents edits until unlocked. Locked variables show a lock icon.
- **Comment** — a note for your team.

A variable with an empty value that the app requires blocks deployment until
filled. Values are masked in the list; reveal one with the eye button.

## Import a .env file

Open the resource's **Environment Variables** tab and choose **Import**.
Paste the `.env` contents or upload the file, pick overwrite or skip for
existing keys, optionally mark imported keys as build-time (for example
`NEXT_PUBLIC_*` frontend variables), preview the counts, then import.
**Export** downloads the current variables as a `.env` file (step-up
re-authentication required; treat the file as a secret).

Notes:

- Create the API token under **Security → API tokens**.
- Values with `=` inside are kept (only the first `=` splits).
- Quoted values keep their quotes — remove surrounding quotes in the file
  first if your app does not expect them.
- After importing, mark build-time variables (e.g. `NEXT_PUBLIC_*`) as
  **Buildtime** in the panel, then deploy.

The same works for services and databases with
`--resource-type service|database`.

## Magic variables (services)

One-click templates and Compose stacks use magic variables that Dockfin
fills in at deploy time. They appear in the list marked **Managed**:

| Variable | Meaning |
|---|---|
| `SERVICE_URL_<NAME>` | Public URL of a unit, e.g. `https://app.example.com` |
| `SERVICE_FQDN_<NAME>` | Hostname only, e.g. `app.example.com` |
| `SERVICE_URL_<NAME>_<PORT>` | URL for a unit that listens on a specific port |
| `SERVICE_PASSWORD_<NAME>` | Generated password, stable across deploys |
| `SERVICE_USER_<NAME>` | Generated username |

Reference them in Compose YAML as `${SERVICE_PASSWORD_DB}` etc. Do not edit
managed values by hand — change the domain instead and `SERVICE_URL_*`
follows. Adding a domain updates the URL variables on the next deploy.

## Shared variables

Variables shared across resources live under **Shared Variables** (team,
project, environment, or server scope). Reference one from a resource
variable:

```text
{{team.KEY}}  {{project.KEY}}  {{environment.KEY}}  {{server.KEY}}
```

Use this for values many apps share, such as an SMTP host. Secret managers
(Doppler, Infisical, Vault) can also supply values at deploy time; see
**Security → Secret managers**.

## Frontend build-time variables

`NEXT_PUBLIC_*`, `VITE_*`, and similar are compiled into the frontend bundle.
They must be **Buildtime** variables, and changing one needs a redeploy with
a rebuild. They are public — never put secrets in them. Full wiring for a
separate API domain: [Compose guide](deploy-compose.md#frontend-and-api-on-separate-domains).
