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
  # A literal backslash-quote (\"${ENV_FILE}\") passes bash -n but
  # makes chmod/cp operate on a filename containing quote characters,
  # breaking the existing-.env upgrade path under set -e.
  if grep -qF '\\"${' "$f"; then
    fail "$f contains a literal backslash-quote before a variable expansion"
  fi
  grep -q 'unset .*COMPOSE_FILE' "$f" || fail "$f must unset host COMPOSE_* overrides before compose"
  # ...but COMPOSE_FILE is referenced again later under set -u, so it
  # must be re-set after the unset (2.7.1 shipped without this and the
  # installer died with "COMPOSE_FILE: unbound variable" on upgrade).
  awk '/^unset .*COMPOSE_FILE/{u=NR} /^COMPOSE_FILE=/{r=NR} END{exit !(u && r>u)}' "$f" \
    || fail "$f must re-set COMPOSE_FILE after unsetting host COMPOSE_* overrides"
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

# Extract one compose service block (2-space service keys) from a compose
# file or from an installer's compose heredoc, so panel vs updater
# assertions do not bleed into each other.
service_block() { # file service
  awk -v svc="$2" '
    $0 ~ "^  " svc ":" { inblock = 1; print; next }
    inblock && /^  [A-Za-z0-9_-]+:/ { exit }
    inblock && /^  #/ { exit }
    inblock && /^[^ ]/ { exit }
    inblock { print }
  ' "$1"
}

# Privilege split: panel must not run as root, mount host SSH keys, or hold
# docker.sock / the host install dir / the docker group. Only the
# dockfin-updater helper gets the socket (host-root trust boundary), on the
# default compose network with no published port and no env_file (so it
# never sees the master key or DB password).
for f in scripts/install.sh scripts/install-dev.sh deploy/compose/docker-compose.yml; do
  if grep -qE ':/root/\.ssh|/root/\.ssh:' "$f"; then
    fail "$f mounts host /root/.ssh into the panel"
  fi
  grep -q 'cap_drop:' "$f" || fail "$f lacks cap_drop"
  grep -q 'no-new-privileges:true' "$f" || fail "$f lacks no-new-privileges"
  grep -q 'read_only: true' "$f" || fail "$f rootfs is not read-only"
  grep -q 'DOCKFIN_AUTHORIZED_KEYS_FILE' "$f" || fail "$f does not point bootstrap at the data-volume authorized_keys"
  if grep -qE '^[[:space:]]*-[[:space:]]*"[^"]*:8090"' "$f"; then
    fail "$f publishes the updater port 8090"
  fi
  panel="$(service_block "$f" dockfin)"
  updater="$(service_block "$f" dockfin-updater)"
  [ -n "$panel" ] || fail "$f has no dockfin panel service block"
  [ -n "$updater" ] || fail "$f has no dockfin-updater service block"
  if printf '%s\n' "$panel" | grep -q 'docker.sock'; then
    fail "$f panel service mounts docker.sock (updater only)"
  fi
  if printf '%s\n' "$panel" | grep -q 'group_add:'; then
    fail "$f panel service has group_add (docker group is updater only)"
  fi
  if printf '%s\n' "$panel" | grep -q '/host/dockfin'; then
    fail "$f panel service mounts the host install dir (updater only)"
  fi
  printf '%s\n' "$panel" | grep -q 'DOCKFIN_UPDATER_URL: http://dockfin-updater:8090' \
    || fail "$f panel does not point DOCKFIN_UPDATER_URL at dockfin-updater"
  printf '%s\n' "$panel" | grep -qE '^[[:space:]]+dockfin-updater:$' \
    || fail "$f panel does not depend_on dockfin-updater"
  printf '%s\n' "$updater" | grep -q 'command: \["updater"\]' \
    || fail "$f updater does not run the updater command"
  printf '%s\n' "$updater" | grep -q '/var/run/docker.sock:/var/run/docker.sock' \
    || fail "$f updater lacks the docker.sock mount"
  printf '%s\n' "$updater" | grep -q ':/host/dockfin' \
    || fail "$f updater lacks the host install-dir mount"
  printf '%s\n' "$updater" | grep -q 'group_add:' \
    || fail "$f updater lacks docker group_add"
  printf '%s\n' "$updater" | grep -q 'DOCKFIN_UPDATER_TOKEN:.*DOCKFIN_UPDATER_TOKEN:?' \
    || fail "$f updater token is not fail-closed interpolation"
  printf '%s\n' "$updater" | grep -q 'cap_drop:' \
    || fail "$f updater lacks cap_drop"
  printf '%s\n' "$updater" | grep -q 'no-new-privileges:true' \
    || fail "$f updater lacks no-new-privileges"
  printf '%s\n' "$updater" | grep -q 'read_only: true' \
    || fail "$f updater rootfs is not read-only"
  printf '%s\n' "$updater" | grep -q -- '- default' \
    || fail "$f updater is not on the default compose network"
  if printf '%s\n' "$updater" | grep -qE 'env_file:|ports:|dockfin-data|aliases:'; then
    fail "$f updater must have no env_file, no ports, no data volume, no tenant-network alias"
  fi
done
for f in scripts/install.sh scripts/install-dev.sh; do
  grep -q 'UPDATER_TOKEN=$(openssl rand -hex 32)' "$f" \
    || fail "$f does not generate the updater token"
  grep -q 'DOCKFIN_UPDATER_TOKEN=${UPDATER_TOKEN}' "$f" \
    || fail "$f does not write DOCKFIN_UPDATER_TOKEN to .env"
  grep -qE "grep -qE '\^DOCKFIN_UPDATER_TOKEN=" "$f" \
    || fail "$f does not add the updater token to existing installs"
  grep -q 'unset .*DOCKFIN_UPDATER_TOKEN .*DOCKFIN_UPDATER_URL' "$f" \
    || fail "$f does not unset host updater vars before compose"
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
for f in scripts/install.sh scripts/install-dev.sh; do
  if grep -q 'get\.docker\.com' "$f"; then
    fail "$f must not pipe get.docker.com into a shell"
  fi
  grep -q 'chown 10001:10001 "${DOCKFIN_DIR}"' "$f" \
    || fail "$f must give uid 10001 write access to the install dir (updater status/compose temp files)"
  grep -q "grep -qE '\^DOCKFIN_SETUP_TOKEN=.{32,}'" "$f" \
    || fail "$f must regenerate an empty/short setup token on upgrade"
done
if grep -q 'pull_policy: always' scripts/install.sh; then
  fail "install.sh compose must not re-pull the mutable tag after cosign verification (pull_policy: missing)"
fi
grep -q 'pull_policy: missing' scripts/install.sh \
  || fail "install.sh compose must pin the pulled/verified image with pull_policy: missing"
grep -q 'is_public_ipv4' scripts/install.sh \
  || fail "install.sh must not treat a private/CGNAT IP as the https panel address"
grep -q 'download.docker.com/linux/' scripts/install.sh \
  || fail "install.sh must install Docker from the official apt repo"
grep -q '9DC858229FC7DD38854AE2D88D81803C0EBFCD88' scripts/install.sh \
  || fail "install.sh must pin the Docker GPG fingerprint"
if grep -q 'DOCKFIN_VERSION:-latest' scripts/install.sh; then
  fail "install.sh must default to a pinned release tag, not latest"
fi
grep -q 'VERIFY_REF' scripts/install.sh \
  || fail "install.sh must cosign-verify the pulled digest, not the mutable tag"
grep -q 'cosign verify' scripts/install.sh \
  || fail "install.sh must verify the image signature when cosign is present"
# Panel HTTPS must come up during install, before first register: the
# installer waits for the IP certificate and prints the https register
# link (http fallback only while issuance is pending).
grep -q 'HTTPS_READY' scripts/install.sh || fail "install.sh does not wait for panel HTTPS"
grep -q 'PANEL_BASE}/register?setup=' scripts/install.sh || fail "install.sh register link does not prefer https"
grep -q 'PUBLIC_URL_VALUE="https://${PUBLIC_IP}"' scripts/install.sh \
  || fail "install.sh must set DOCKFIN_PUBLIC_URL to https://IP when panel HTTPS is enabled"
grep -q 'DOCKFIN_PUBLIC_URL=https://${PUBLIC_IP}' scripts/install.sh \
  || fail "install.sh upgrade path must rewrite the default HTTP PUBLIC_URL to https"
if grep -q 'issued automatically after first register' scripts/install.sh; then
  fail "install.sh still claims HTTPS waits for first register"
fi

grep -qF "workflows/(release|docker-publish)" scripts/install.sh \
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
grep -q "dockfin/v\${VERSION}/scripts/install.sh" website/src/data.ts \
  && grep -q "VERSION = \"${VERSION}\"" website/src/data.ts \
  || fail "website install command is not pinned to v${VERSION}"
grep -q "dockfin/v${VERSION}/scripts/install.sh" scripts/install.sh \
  || fail "install.sh self-reference is not pinned to v${VERSION}"

# Release page assets: installer + production compose + checksums are
# attached by the release workflow, generated from the tagged tree.
bash -n scripts/release-assets.sh || fail "syntax error in scripts/release-assets.sh"
grep -q 'scripts/release-assets.sh' .github/workflows/release.yml \
  || fail "release workflow does not build release assets"
grep -q 'fail_on_unmatched_files: true' .github/workflows/release.yml \
  || fail "release workflow must fail if an asset file is missing"
ASSET_TMP="$(mktemp -d)"
trap 'rm -rf "${ASSET_TMP}"' EXIT
bash scripts/release-assets.sh "${VERSION}" "${ASSET_TMP}" >/dev/null \
  || fail "release-assets.sh failed for ${VERSION}"
(cd "${ASSET_TMP}" && sha256sum -c checksums.txt >/dev/null) \
  || fail "release asset checksums do not verify"
grep -q "ghcr.io/foisalislambd/dockfin:${VERSION}" \
  "${ASSET_TMP}/dockfin-${VERSION}-docker-compose.yml" \
  || fail "compose release asset image is not pinned to ${VERSION}"
if grep -q 'POSTGRES_PASSWORD: dockfin' \
    "${ASSET_TMP}/dockfin-${VERSION}-docker-compose.yml"; then
  fail "compose release asset contains the known dev password"
fi

echo "install-check: ok"
