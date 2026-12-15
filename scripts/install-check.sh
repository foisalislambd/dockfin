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

# Privilege split: panel must not run as root or mount host SSH keys.
for f in scripts/install.sh scripts/install-dev.sh deploy/compose/docker-compose.yml; do
  if grep -qE ':/root/\.ssh|/root/\.ssh:' "$f"; then
    fail "$f mounts host /root/.ssh into the panel"
  fi
  grep -q 'cap_drop:' "$f" || fail "$f lacks cap_drop for the panel"
  grep -q 'no-new-privileges:true' "$f" || fail "$f lacks no-new-privileges for the panel"
  grep -q 'read_only: true' "$f" || fail "$f panel rootfs is not read-only"
  grep -q 'group_add:' "$f" || fail "$f lacks docker group_add for the panel"
  grep -q 'DOCKFIN_AUTHORIZED_KEYS_FILE' "$f" || fail "$f does not point bootstrap at the data-volume authorized_keys"
done
for f in scripts/install.sh scripts/install-dev.sh; do
  grep -q 'seed_bootstrap_key' "$f" || fail "$f does not pre-authorize/seed the bootstrap key"
  grep -q 'DOCKFIN_DOCKER_GID' "$f" || fail "$f does not persist the docker socket gid"
done
grep -q 'adduser -D -H -u 10001' deploy/docker/Dockerfile.api \
  || fail "Dockerfile.api does not create the unprivileged panel user"
grep -q 'dockfin-entrypoint' deploy/docker/Dockerfile.api \
  || fail "Dockerfile.api does not use the privilege-drop entrypoint"
sh -n deploy/docker/entrypoint.sh || fail "entrypoint.sh syntax error"
grep -q 'setpriv' deploy/docker/entrypoint.sh || fail "entrypoint.sh does not drop privileges with setpriv"
grep -q -- '--no-new-privs' deploy/docker/entrypoint.sh || fail "entrypoint.sh does not set no-new-privs"
grep -q 'PANEL_UID=10001' deploy/docker/entrypoint.sh || fail "entrypoint.sh panel uid drifted from Dockerfile"

# Supply chain: no curl|sh Docker install, pinned image tag, cosign verify,
# digest-pinned base/compose images, and version references that agree.
if grep -q 'get\.docker\.com' scripts/install.sh; then
  fail "install.sh must not pipe get.docker.com into a shell"
fi
grep -q 'download.docker.com/linux/' scripts/install.sh \
  || fail "install.sh must install Docker from the official apt repo"
grep -q '9DC858229FC7DD38854AE2D88D81803C0EBFCD88' scripts/install.sh \
  || fail "install.sh must pin the Docker GPG fingerprint"
if grep -q 'DOCKFIN_VERSION:-latest' scripts/install.sh; then
  fail "install.sh must default to a pinned release tag, not latest"
fi
grep -q 'cosign verify' scripts/install.sh \
  || fail "install.sh must verify the image signature when cosign is present"
grep -q "certificate-identity-regexp 'https://github.com/foisalislambd/dockfin/" scripts/install.sh \
  || fail "install.sh cosign verify must pin the release workflow identity"
grep -q 'DOCKFIN_SKIP_COSIGN_VERIFY' scripts/install.sh \
  || fail "install.sh must document the cosign opt-out for unsigned old tags"
grep -q 'postgres:16-alpine@sha256:' scripts/install.sh \
  || fail "install.sh generated compose must digest-pin postgres"
for f in deploy/compose/docker-compose.yml deploy/compose/docker-compose.dev.yml; do
  grep -q 'postgres:16-alpine@sha256:' "$f" || fail "$f postgres image is not digest-pinned"
  grep -q 'redis:7-alpine@sha256:' "$f" || fail "$f redis image is not digest-pinned"
done
if grep -E '^FROM ' deploy/docker/Dockerfile.api | grep -qv '@sha256:'; then
  fail "Dockerfile.api has a FROM line without a digest pin"
fi
grep -q 'package-ecosystem: github-actions' .github/dependabot.yml \
  || fail "dependabot must cover github-actions (SHA bump process)"
grep -q 'package-ecosystem: docker' .github/dependabot.yml \
  || fail "dependabot must cover docker (digest bump process)"
VERSION="$(tr -d '[:space:]' < VERSION.md)"
grep -q "\"version\": \"${VERSION}\"" apps/web/package.json \
  || fail "apps/web/package.json version does not match VERSION.md (${VERSION})"
grep -q "\"version\": \"${VERSION}\"" website/package.json \
  || fail "website/package.json version does not match VERSION.md (${VERSION})"
grep -q "dockfin/v${VERSION}/scripts/install.sh" README.md \
  || fail "README install command is not pinned to v${VERSION}"
grep -q "dockfin/v${VERSION}/scripts/install.sh" website/src/pages/index.astro \
  || fail "website install command is not pinned to v${VERSION}"
grep -q "dockfin/v${VERSION}/scripts/install.sh" scripts/install.sh \
  || fail "install.sh self-reference is not pinned to v${VERSION}"

echo "install-check: ok"
