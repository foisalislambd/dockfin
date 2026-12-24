#!/usr/bin/env bash
# Build the files attached to a GitHub Release:
#   dockfin-<version>-install.sh          production installer, pinned to <version>
#   dockfin-<version>-docker-compose.yml  production compose the installer writes
#   checksums.txt                         SHA-256 of the two files above
#
# Usage: bash scripts/release-assets.sh <version> <output-dir>
# No secrets: the compose asset carries only ${...} references that
# Compose fills from the operator's own .env at install time.
set -euo pipefail
cd "$(dirname "$0")/.."

VER="${1:-}"
OUT="${2:-}"
if ! [[ "${VER}" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "usage: release-assets.sh <X.Y.Z> <output-dir>" >&2
  exit 1
fi
if [[ -z "${OUT}" ]]; then
  echo "usage: release-assets.sh <X.Y.Z> <output-dir>" >&2
  exit 1
fi
mkdir -p "${OUT}"

INSTALL_ASSET="dockfin-${VER}-install.sh"
COMPOSE_ASSET="dockfin-${VER}-docker-compose.yml"

# Installer asset: the repo installer with its default version and the
# raw-GitHub URLs in its comments pinned to this release, so a user who
# downloads it from the release page installs exactly this version.
sed -E \
  -e "s#VERSION=\"\\\$\{DOCKFIN_VERSION:-[0-9]+\.[0-9]+\.[0-9]+\}\"#VERSION=\"\${DOCKFIN_VERSION:-${VER}}\"#" \
  -e "s#DOCKFIN_VERSION=[0-9]+\.[0-9]+\.[0-9]+#DOCKFIN_VERSION=${VER}#g" \
  -e "s#dockfin/v[0-9]+\.[0-9]+\.[0-9]+/scripts/install\.sh#dockfin/v${VER}/scripts/install.sh#g" \
  scripts/install.sh > "${OUT}/${INSTALL_ASSET}"
chmod +x "${OUT}/${INSTALL_ASSET}"
bash -n "${OUT}/${INSTALL_ASSET}"
grep -q "DOCKFIN_VERSION:-${VER}" "${OUT}/${INSTALL_ASSET}" || {
  echo "release-assets: installer asset is not pinned to ${VER}" >&2
  exit 1
}

# Compose asset: the exact production compose heredoc from install.sh
# (deploy/compose/docker-compose.yml is the dev stack with a known dev
# password and must never ship as a release asset). Installer-expanded
# values are resolved for a default install; \${...} escapes become the
# literal ${...} Compose interpolation the installer would write.
{
  echo "# Dockfin ${VER} — production Docker Compose stack."
  echo "#"
  echo "# This is the compose file scripts/install.sh writes to"
  echo "# /data/dockfin/docker-compose.yml, attached for reference and"
  echo "# manual installs. The installer is the supported path: it also"
  echo "# generates the .env secrets this file references, creates the"
  echo "# external \"dockfin\" network, and verifies the image signature."
  echo "# Manual use needs a .env beside this file (POSTGRES_PASSWORD,"
  echo "# DOCKFIN_MASTER_KEY, DOCKFIN_UPDATER_TOKEN, ...) and:"
  echo "#   docker network create dockfin"
  awk '
    /^cat > "\$\{COMPOSE_FILE\}" <<EOF$/ { inblock = 1; next }
    inblock && /^EOF$/ { exit }
    inblock { print }
  ' scripts/install.sh \
    | sed -e "s#\${IMAGE}#ghcr.io/foisalislambd/dockfin:${VER}#g" \
          -e "s#\${DOCKFIN_DIR}#/data/dockfin#g" \
          -e 's#\\\$#$#g'
} > "${OUT}/${COMPOSE_ASSET}"

# Fail closed if extraction or substitution went wrong.
grep -q '^services:' "${OUT}/${COMPOSE_ASSET}" || {
  echo "release-assets: compose asset has no services" >&2; exit 1; }
grep -q "ghcr.io/foisalislambd/dockfin:${VER}" "${OUT}/${COMPOSE_ASSET}" || {
  echo "release-assets: compose asset image is not pinned to ${VER}" >&2; exit 1; }
if grep -qE '\$\{(IMAGE|DOCKFIN_DIR)\}|\\\$' "${OUT}/${COMPOSE_ASSET}"; then
  echo "release-assets: compose asset still has installer placeholders" >&2
  exit 1
fi
# No secret values, only ${...} references filled from the operator .env.
if grep -qE '(PASSWORD|MASTER_KEY|TOKEN):[[:space:]]*"?[A-Za-z0-9+/=_-]{16,}' "${OUT}/${COMPOSE_ASSET}"; then
  echo "release-assets: compose asset looks like it contains a secret" >&2
  exit 1
fi

(cd "${OUT}" && sha256sum "${INSTALL_ASSET}" "${COMPOSE_ASSET}" > checksums.txt)

echo "release-assets: ${INSTALL_ASSET} ${COMPOSE_ASSET} checksums.txt -> ${OUT}"
