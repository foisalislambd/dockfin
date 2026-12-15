#!/usr/bin/env bash
# Lightweight static checks for the install scripts and generated compose.
# No Docker, no network: syntax plus the safety properties production relies on.
set -euo pipefail
cd "$(dirname "$0")/.."

fail() { echo "install-check: $*" >&2; exit 1; }

for f in scripts/install.sh scripts/install-dev.sh scripts/e2e-smoke.sh scripts/vps-oneclick-test.sh; do
  bash -n "$f" || fail "syntax error in $f"
  grep -q 'set -euo pipefail' "$f" || fail "$f lacks set -euo pipefail"
done

for f in scripts/install.sh scripts/install-dev.sh; do
  grep -q 'umask 077; cat > "${ENV_FILE}"' "$f" || fail "$f must create .env with 0600 from the first byte"
  grep -q 'chmod 600 "${ENV_FILE}"' "$f" || fail "$f must tighten .env permissions on upgrade"
  grep -q 'openssl rand -hex' "$f" || fail "$f must generate hex secrets"
  grep -q 'DOCKFIN_SETUP_TOKEN=' "$f" || fail "$f must write a first-register setup token"
  grep -q 'register?setup=' "$f" || fail "$f must print the one-time setup register link"
  grep -q 'Invalid image reference' "$f" || fail "$f must validate the image reference"
  grep -q 'did not become healthy' "$f" || fail "$f must fail loudly when unhealthy"
  if grep -qE 'rm -rf|chmod 777|chmod -R 777' "$f"; then
    fail "$f contains a destructive/permissive command"
  fi
done

# Dev database/redis must not listen on the LAN with known passwords.
for f in deploy/compose/docker-compose.dev.yml deploy/compose/docker-compose.yml; do
  if grep -qE '^\s*- "(5432|6379):' "$f"; then
    fail "$f publishes a dev database port on all interfaces"
  fi
done

# Production image must carry a healthcheck.
grep -q '^HEALTHCHECK' deploy/docker/Dockerfile.api || fail "Dockerfile.api lacks HEALTHCHECK"

echo "install-check: ok"
