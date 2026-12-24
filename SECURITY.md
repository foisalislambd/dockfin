# Security Policy

## Supported versions

Dockfin is under active development. Security fixes are applied to the `main` branch.

| Branch | Supported |
|--------|-----------|
| `main` | Yes |
| Older tags / forks | Best effort |

## Reporting a vulnerability

Please **do not** open a public GitHub issue for security vulnerabilities.

Instead, use [GitHub Security Advisories](https://github.com/foisalislambd/dockfin/security/advisories/new) for this repository (private report) with:

- A description of the issue
- Steps to reproduce
- Impact assessment (e.g. RCE, secret leak, auth bypass)
- Any proof-of-concept (non-destructive)

We aim to acknowledge reports within **7 days** and to provide a remediation timeline after triage.

## Safe harbor

We will not pursue legal action against good-faith security research that:

- Avoids privacy violations, data destruction, and service disruption
- Does not exploit the issue beyond what is needed to demonstrate it
- Reports findings privately first

## Hardening notes for operators

- Use a strong `DOCKFIN_MASTER_KEY` (32+ random characters)
- Restrict API/dashboard exposure with a reverse proxy and TLS
- Keep SSH private keys encrypted at rest (Dockfin encrypts key material in Postgres)
- Prefer host-key fingerprints after first validate (TOFU)
- Rotate webhook secrets periodically
- Backups are encrypted with a master-key-derived key; keep an encrypted
  off-server copy of `DOCKFIN_MASTER_KEY` or backups are unrecoverable.
  Rotate it with `DOCKFIN_MASTER_KEY_OLD` set during the transition
  (see docs/PRODUCTION.md, "Backup encryption and master-key rotation")
