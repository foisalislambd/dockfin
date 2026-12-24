# Git push auto-deploy and preview deployments

## Auto-deploy on push

1. Application → **Webhooks**: copy the **Git webhook URL** and click
   **Generate webhook secret** (shown once).
2. In your Git provider (GitHub, GitLab, Gitea, Bitbucket), add a webhook:
   - Payload URL: the Dockfin webhook URL (add `?provider=github` etc. if
     your provider is not detected).
   - Content type: `application/json`.
   - Secret: the generated secret. Dockfin verifies the HMAC signature
     (GitLab: the token header).
   - Events: push (and pull/merge requests if you want previews).
3. Application settings: enable **Auto deploy on git push / webhook** and save.

Now a push to the configured branch queues a deployment. Commits where every
message contains `[skip ci]` or `[skip cd]` are skipped. Regenerating the
secret invalidates the old one immediately — update the provider webhook.

GitHub App sources need no manual webhook: installing the app wires push and
pull-request events automatically.

## Preview deployments

A preview is a temporary deployment of a pull request branch on its own URL.

1. Application settings: enable **Enable preview deployments**.
2. **Preview Deployments** section: set the URL template, default
   `{{pr_id}}.{{domain}}` (e.g. `42.app.example.com`). Add a wildcard DNS
   record (`*`) pointing at the server so preview hosts resolve and get
   certificates.
3. Open a pull request. With a GitHub App source (or webhook PR events),
   Dockfin deploys the preview and removes it when the PR closes.
4. You can also deploy one manually from the **Preview Deployments** section
   (PR number + branch).

Preview environment variables: when previews are enabled, **Environment
Variables** gains Production / Preview tabs. Preview values override
production ones for preview deployments only — point previews at a staging
database/API, never production data.

Public PR previews (from forks) are off unless you enable them; treat them
carefully, since preview code runs on your server.
