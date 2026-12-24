#!/usr/bin/env bash
set -euo pipefail

# Dockfin — production install (Ubuntu/Debian)
#
#   curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.7.6/scripts/install.sh | sudo bash
#
# Pulls the published image from GitHub Container Registry (GHCR), then starts
# Postgres + Dockfin via Docker Compose. No manual .env editing.
# Docker itself is installed from Docker's official apt repository with a
# pinned GPG fingerprint (Debian/Ubuntu); other distros must install Docker
# first. If cosign is present, the image signature is verified before start.
#
# Optional:
#   DOCKFIN_VERSION=2.7.6          # image tag (default: this release, pinned)
#   DOCKFIN_IMAGE=ghcr.io/...:...  # full override
#   DOCKFIN_DIR=/data/dockfin      # install directory
#   DOCKFIN_SKIP_COSIGN_VERIFY=1   # skip signature check (unsigned old tags)

DOCKFIN_DIR="${DOCKFIN_DIR:-/data/dockfin}"
COMPOSE_FILE="${DOCKFIN_DIR}/docker-compose.yml"
ENV_FILE="${DOCKFIN_DIR}/.env"

# Production default: GitHub Packages (GHCR)
GHCR_IMAGE="ghcr.io/foisalislambd/dockfin"
VERSION="${DOCKFIN_VERSION:-2.7.6}"
IMAGE="${DOCKFIN_IMAGE:-${GHCR_IMAGE}:${VERSION}}"

# Reject values that would break out of the generated .env / compose YAML.
# Normalize trailing slashes so the compose working_dir label, volume
# mount and paths below all agree ("/data/dockfin/" must be the same
# install as "/data/dockfin" on upgrade).
while [[ "${DOCKFIN_DIR}" != "/" && "${DOCKFIN_DIR}" == */ ]]; do
  DOCKFIN_DIR="${DOCKFIN_DIR%/}"
done
# The dir is interpolated into generated compose YAML and bind-mounted
# read-write into dockfin-updater, so keep it to a plain path alphabet
# and refuse system directories: mounting e.g. / or /etc into the
# updater (and chowning it below) would hand it far more than Dockfin.
if ! [[ "${DOCKFIN_DIR}" =~ ^/[A-Za-z0-9._/-]+$ ]] || [[ "${DOCKFIN_DIR}" == *"/../"* || "${DOCKFIN_DIR}" == */.. || "${DOCKFIN_DIR}" == *"//"* ]]; then
  echo "DOCKFIN_DIR must be a plain absolute path (letters, digits, '.', '_', '-', '/'; no '..')" >&2; exit 1
fi
case "${DOCKFIN_DIR}" in
  /|/root|/root/*|/etc|/etc/*|/usr|/usr/*|/bin|/bin/*|/sbin|/sbin/*|/proc|/proc/*|/sys|/sys/*|/dev|/dev/*|/boot|/boot/*|/home|/home/*|/var|/var/lib|/var/lib/docker|/var/lib/docker/*|/data)
    echo "DOCKFIN_DIR must not be a system directory: ${DOCKFIN_DIR}" >&2; exit 1 ;;
esac
# A symlinked install dir (or .env/compose inside it) redirects root
# writes and the updater bind mount to wherever the link points; the
# updater owns this directory, so a planted link plus an installer
# re-run must not become a write primitive outside it.
if [[ -L "${DOCKFIN_DIR}" || -L "${DOCKFIN_DIR}/.env" || -L "${DOCKFIN_DIR}/docker-compose.yml" || -L "${DOCKFIN_DIR}/ssh" ]]; then
  echo "DOCKFIN_DIR or its .env/docker-compose.yml/ssh is a symbolic link; refusing: ${DOCKFIN_DIR}" >&2; exit 1
fi
COMPOSE_FILE="${DOCKFIN_DIR}/docker-compose.yml"
ENV_FILE="${DOCKFIN_DIR}/.env"
if ! [[ "${IMAGE}" =~ ^[A-Za-z0-9][A-Za-z0-9._/:@-]*$ ]]; then
  echo "Invalid image reference: ${IMAGE}" >&2; exit 1
fi

echo "==> Dockfin production installer"
echo "    Install dir: ${DOCKFIN_DIR}"
echo "    Image:       ${IMAGE}"
echo "    Registry:    GitHub Container Registry (ghcr.io)"

if [[ "${EUID}" -ne 0 ]]; then
  echo "Please run as root:"
  echo "  curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.7.6/scripts/install.sh | sudo bash"
  exit 1
fi

if ! command -v docker >/dev/null 2>&1; then
  echo "==> Installing Docker (official apt repo, GPG-verified)…"
  # shellcheck disable=SC1091
  . /etc/os-release 2>/dev/null || true
  case "${ID:-}" in
    debian|ubuntu) ;;
    *)
      echo "Docker is not installed, and this installer only auto-installs it on Debian/Ubuntu (detected: ${ID:-unknown})." >&2
      echo "Install Docker Engine + the Compose plugin manually (https://docs.docker.com/engine/install/), then re-run this installer." >&2
      exit 1
      ;;
  esac
  if [[ -z "${VERSION_CODENAME:-}" ]]; then
    echo "Cannot determine the ${ID} release codename from /etc/os-release; install Docker manually, then re-run." >&2
    exit 1
  fi
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -qq
  apt-get install -y -qq ca-certificates curl gnupg openssl >/dev/null
  install -m 0755 -d /etc/apt/keyrings
  curl -fsSL "https://download.docker.com/linux/${ID}/gpg" -o /etc/apt/keyrings/docker.asc
  chmod a+r /etc/apt/keyrings/docker.asc
  # Docker's release signing key fingerprint; fail closed on mismatch.
  # apt trusts EVERY key in the signed-by file, so require exactly one
  # key and pin its fingerprint (a second appended key must not pass).
  DOCKER_KEY_COUNT="$(gpg --show-keys --with-colons /etc/apt/keyrings/docker.asc 2>/dev/null | grep -c '^pub:' || true)"
  DOCKER_KEY_FP="$(gpg --show-keys --with-colons /etc/apt/keyrings/docker.asc 2>/dev/null | awk -F: '/^fpr:/{print $10; exit}')"
  if [[ "${DOCKER_KEY_COUNT}" != "1" || "${DOCKER_KEY_FP}" != "9DC858229FC7DD38854AE2D88D81803C0EBFCD88" ]]; then
    echo "Docker GPG key fingerprint mismatch: ${DOCKER_KEY_FP:-none}; refusing to install Docker." >&2
    exit 1
  fi
  echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/${ID} ${VERSION_CODENAME} stable" \
    > /etc/apt/sources.list.d/docker.list
  apt-get update -qq
  apt-get install -y -qq docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin >/dev/null
  systemctl enable --now docker 2>/dev/null || service docker start 2>/dev/null || true
fi

if ! docker compose version >/dev/null 2>&1; then
  echo "Docker Compose plugin required (install docker-compose-plugin)."
  exit 1
fi

if ! docker info >/dev/null 2>&1; then
  systemctl start docker 2>/dev/null || service docker start 2>/dev/null || true
  if ! docker info >/dev/null 2>&1; then
    echo "Docker is installed but the daemon is not reachable; start it (systemctl start docker), then re-run." >&2
    exit 1
  fi
fi

for cmd in curl openssl; do
  command -v "${cmd}" >/dev/null 2>&1 || { echo "Required command not found: ${cmd}" >&2; exit 1; }
done

# Preflight: the panel publishes :8000. If something else already listens
# there — most often a host dev panel (`go run ./cmd/dockfin serve`) backed
# by the dev Postgres — compose would fail to bind, or worse, the operator
# would not notice the production panel silently switched to the (possibly
# stale) ${DOCKFIN_DIR} database while the live data sits in the dev DB.
# The running Dockfin compose panel itself is fine (upgrade path).
if [[ "${DOCKFIN_SKIP_PORT_CHECK:-}" != "1" ]]; then
  if (exec 3<>/dev/tcp/127.0.0.1/8000) 2>/dev/null; then
    exec 3>&- 3<&- || true
    PANEL_CONTAINER="$(docker ps --filter 'publish=8000' \
      --filter "label=com.docker.compose.project.working_dir=${DOCKFIN_DIR}" \
      --filter 'label=com.docker.compose.service=dockfin' \
      --format '{{.Names}}' 2>/dev/null | head -n1)"
    if [[ -z "${PANEL_CONTAINER}" ]]; then
      echo "Port 8000 is already in use by something that is not the Dockfin" >&2
      echo "compose panel in ${DOCKFIN_DIR}." >&2
      echo "If this is a host dev panel (go run ./cmd/dockfin serve), stop it" >&2
      echo "first — and note its data lives in the dev Postgres, NOT in the" >&2
      echo "${DOCKFIN_DIR} volume this installer will use. Migrate that" >&2
      echo "database (and DOCKFIN_MASTER_KEY) before switching, or the panel" >&2
      echo "will come up on the old/empty production database." >&2
      echo "Set DOCKFIN_SKIP_PORT_CHECK=1 only if you know port 8000 is free" >&2
      echo "for the panel container." >&2
      exit 1
    fi
  fi
fi

mkdir -p "${DOCKFIN_DIR}"
# dockfin-updater runs as uid 10001 and must create its status file and
# compose-rewrite temp files IN this directory (atomic rename), so it
# needs write access to the directory itself, not just compose/.env.
# 0750 also keeps other local users from traversing to .env/proxy keys.
chown 10001:10001 "${DOCKFIN_DIR}" 2>/dev/null || true
chmod 750 "${DOCKFIN_DIR}"
cd "${DOCKFIN_DIR}"

PUBLIC_IP="$(curl -4 -fsS --max-time 5 https://api.ipify.org 2>/dev/null \
  || curl -4 -fsS --max-time 5 https://ifconfig.me/ip 2>/dev/null \
  || hostname -I 2>/dev/null | awk '{print $1}')"
PUBLIC_IP="$(echo "${PUBLIC_IP}" | tr -d '[:space:]')"
if ! [[ "${PUBLIC_IP}" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]]; then
  PUBLIC_IP="127.0.0.1"
else
  # Reject impossible octets (999.x) the regex above allows.
  IFS=. read -r _o1 _o2 _o3 _o4 <<< "${PUBLIC_IP}"
  if (( 10#${_o1} > 255 || 10#${_o2} > 255 || 10#${_o3} > 255 || 10#${_o4} > 255 )); then
    PUBLIC_IP="127.0.0.1"
  fi
fi
# True only for a globally routable IPv4 (Let's Encrypt will not issue an
# IP certificate for private/CGNAT/reserved/documentation addresses, and
# https PUBLIC_URL + Secure cookies on such an address locks the panel
# behind a cert that can never arrive).
is_public_ipv4() {
  local ip="$1" a b c d
  IFS=. read -r a b c d <<<"${ip}"
  for o in "${a}" "${b}" "${c}" "${d}"; do
    [[ "${o}" =~ ^[0-9]+$ ]] && (( o <= 255 )) || return 1
  done
  (( a == 0 || a == 10 || a == 127 || a >= 224 )) && return 1
  (( a == 100 && b >= 64 && b <= 127 )) && return 1
  (( a == 169 && b == 254 )) && return 1
  (( a == 172 && b >= 16 && b <= 31 )) && return 1
  (( a == 192 && b == 168 )) && return 1
  (( a == 192 && b == 0 )) && return 1
  (( a == 198 && (b == 18 || b == 19 || b == 51) )) && return 1
  (( a == 203 && b == 0 && c == 113 )) && return 1
  return 0
}
# Octets >255 pass the regex above; treat as undetected.
if [[ "${PUBLIC_IP}" != "127.0.0.1" ]] && ! is_public_ipv4 "${PUBLIC_IP}"; then
  case "${PUBLIC_IP}" in
    10.*|192.168.*|172.1[6-9].*|172.2[0-9].*|172.3[01].*|100.*) : ;; # LAN/CGNAT: keep for http URL, HTTPS gate below refuses
    *) PUBLIC_IP="127.0.0.1" ;;
  esac
fi

# Production panel HTTPS is on unless the operator disables it. When it
# is on, PUBLIC_URL must be the https origin so session cookies and
# generated links match how the dashboard is actually opened.
panel_https_wanted() {
  # Match config.parseBool: 0/false/no/off, any case.
  case "$(echo "${DOCKFIN_HTTPS_ENABLED:-}" | tr '[:upper:]' '[:lower:]')" in
    0|false|no|off) return 1 ;;
  esac
  if [[ -f "${ENV_FILE}" ]] && grep -qiE '^DOCKFIN_HTTPS_ENABLED=(0|false|no|off)[[:space:]]*$' "${ENV_FILE}"; then
    return 1
  fi
  is_public_ipv4 "${PUBLIC_IP}"
}

SETUP_TOKEN=""
SETUP_TOKEN_GENERATED=0
EXISTING_ENV=0
if [[ ! -f "${ENV_FILE}" ]]; then
  MASTER_KEY=$(openssl rand -hex 32)
  DB_PASS=$(openssl rand -hex 24)
  SETUP_TOKEN=$(openssl rand -hex 32)
  SETUP_TOKEN_GENERATED=1
  METRICS_TOKEN=$(openssl rand -hex 32)
  UPDATER_TOKEN=$(openssl rand -hex 32)
  PUBLIC_URL_VALUE="http://${PUBLIC_IP}:8000"
  if panel_https_wanted; then
    PUBLIC_URL_VALUE="https://${PUBLIC_IP}"
  fi
  (umask 077; cat > "${ENV_FILE}" <<EOF
DOCKFIN_ENV=production
DOCKFIN_HTTP_ADDR=:8000
DOCKFIN_DATABASE_URL=postgres://dockfin:${DB_PASS}@postgres:5432/dockfin?sslmode=disable
DOCKFIN_MASTER_KEY=${MASTER_KEY}
DOCKFIN_MASTER_KEY_OLD=
DOCKFIN_CORS_ORIGINS=http://${PUBLIC_IP}:8000,https://${PUBLIC_IP}
DOCKFIN_PUBLIC_URL=${PUBLIC_URL_VALUE}
DOCKFIN_PUBLIC_IP=${PUBLIC_IP}
DOCKFIN_BOOTSTRAP_SELF=1
DOCKFIN_DATA_DIR=/data
DOCKFIN_TEMPLATES_DIR=/app/templates
DOCKFIN_WEB_DIR=/app/web
POSTGRES_PASSWORD=${DB_PASS}
DOCKFIN_METRICS_TOKEN=${METRICS_TOKEN}
DOCKFIN_SETUP_TOKEN=${SETUP_TOKEN}
DOCKFIN_UPDATER_TOKEN=${UPDATER_TOKEN}
DOCKFIN_AUTHORIZED_KEYS_FILE=/data/ssh/authorized_keys
EOF
  )
  chmod 600 "${ENV_FILE}"
  echo "==> Generated secure secrets"
else
  # Tighten + back up BEFORE appending fresh secrets below: a
  # pre-existing world-readable .env must not briefly (or, on a
  # mid-script failure, permanently) expose the new tokens.
  chmod 600 "${ENV_FILE}"
  cp -a "${ENV_FILE}" "${ENV_FILE}.bak" 2>/dev/null && chmod 600 "${ENV_FILE}.bak" || true
  if ! grep -qE '^POSTGRES_PASSWORD=.+' "${ENV_FILE}"; then
    DBURL=$(grep '^DOCKFIN_DATABASE_URL=' "${ENV_FILE}" | cut -d= -f2-)
    DBPASS=$(echo "$DBURL" | sed -n 's#.*dockfin:\([^@]*\)@.*#\1#p')
    if [[ -n "${DBPASS}" ]]; then
      echo "POSTGRES_PASSWORD=${DBPASS}" >> "${ENV_FILE}"
    else
      echo "Existing ${ENV_FILE} has no POSTGRES_PASSWORD and none could be read from DOCKFIN_DATABASE_URL." >&2
      echo "Fix ${ENV_FILE} manually; refusing to start Postgres with an empty password." >&2
      exit 1
    fi
  fi
  # Ensure production env flag on existing installs
  if grep -q '^DOCKFIN_ENV=' "${ENV_FILE}"; then
    sed -i 's/^DOCKFIN_ENV=.*/DOCKFIN_ENV=production/' "${ENV_FILE}"
  else
    echo "DOCKFIN_ENV=production" >> "${ENV_FILE}"
  fi
  # An empty/short setup token must not count as present: it gates
  # the first (instance-admin) registration.
  if ! grep -qE '^DOCKFIN_SETUP_TOKEN=.{32,}' "${ENV_FILE}"; then
    SETUP_TOKEN=$(openssl rand -hex 32)
    if grep -q '^DOCKFIN_SETUP_TOKEN=' "${ENV_FILE}"; then
    sed -i "s/^DOCKFIN_SETUP_TOKEN=.*/DOCKFIN_SETUP_TOKEN=${SETUP_TOKEN}/" "${ENV_FILE}"
    else
    echo "DOCKFIN_SETUP_TOKEN=${SETUP_TOKEN}" >> "${ENV_FILE}"
    fi
    SETUP_TOKEN_GENERATED=1
  fi
  if ! grep -q '^DOCKFIN_AUTHORIZED_KEYS_FILE=' "${ENV_FILE}"; then
    echo "DOCKFIN_AUTHORIZED_KEYS_FILE=/data/ssh/authorized_keys" >> "${ENV_FILE}"
  fi
  # Metrics token: fresh installs get one; older .env files predate it and
  # the panel then denies /metrics with a startup warning. Generate on
  # upgrade too (preserve a valid existing token).
  if ! grep -qE '^DOCKFIN_METRICS_TOKEN=.{32,}' "${ENV_FILE}"; then
    METRICS_TOKEN=$(openssl rand -hex 32)
    if grep -q '^DOCKFIN_METRICS_TOKEN=' "${ENV_FILE}"; then
      sed -i "s/^DOCKFIN_METRICS_TOKEN=.*/DOCKFIN_METRICS_TOKEN=${METRICS_TOKEN}/" "${ENV_FILE}"
    else
      echo "DOCKFIN_METRICS_TOKEN=${METRICS_TOKEN}" >> "${ENV_FILE}"
    fi
  fi
  # Panel <-> dockfin-updater shared secret. Preserve a valid existing
  # token; generate one on upgrade from pre-updater installs (or if the
  # line is empty/too short, which the updater would refuse).
  if ! grep -qE '^DOCKFIN_UPDATER_TOKEN=.{32,}' "${ENV_FILE}"; then
    UPDATER_TOKEN=$(openssl rand -hex 32)
    if grep -q '^DOCKFIN_UPDATER_TOKEN=' "${ENV_FILE}"; then
      sed -i "s/^DOCKFIN_UPDATER_TOKEN=.*/DOCKFIN_UPDATER_TOKEN=${UPDATER_TOKEN}/" "${ENV_FILE}"
    else
      echo "DOCKFIN_UPDATER_TOKEN=${UPDATER_TOKEN}" >> "${ENV_FILE}"
    fi
  fi
  # Upgrade: rewrite only the installer default HTTP origin so a custom
  # domain PUBLIC_URL is left alone. HTTPS panel + matching PUBLIC_URL
  # is what marks session cookies Secure on Traefik HTTPS.
  if panel_https_wanted; then
    CURRENT_PUBLIC_URL=$(grep '^DOCKFIN_PUBLIC_URL=' "${ENV_FILE}" | cut -d= -f2- || true)
    if [[ "${CURRENT_PUBLIC_URL}" == "http://${PUBLIC_IP}:8000" || "${CURRENT_PUBLIC_URL}" == "http://${PUBLIC_IP}:8000/" ]]; then
      if grep -q '^DOCKFIN_PUBLIC_URL=' "${ENV_FILE}"; then
        sed -i "s|^DOCKFIN_PUBLIC_URL=.*|DOCKFIN_PUBLIC_URL=https://${PUBLIC_IP}|" "${ENV_FILE}"
      else
        echo "DOCKFIN_PUBLIC_URL=https://${PUBLIC_IP}" >> "${ENV_FILE}"
      fi
    elif [[ -z "${CURRENT_PUBLIC_URL}" ]]; then
      echo "DOCKFIN_PUBLIC_URL=https://${PUBLIC_IP}" >> "${ENV_FILE}"
    fi
  fi
  chmod 600 "${ENV_FILE}"
  EXISTING_ENV=1
  echo "==> Using existing ${ENV_FILE}"
fi

echo "==> Ensuring host SSH authorized_keys for bootstrap (first-user auto-add server)…"
# The panel container no longer bind-mounts host /root/.ssh. This installer
# (host root) pre-authorizes the bootstrap key below; the panel only keeps
# its own record at /data/ssh/authorized_keys.
SSH_USER_HOME="/root"
mkdir -p "${SSH_USER_HOME}/.ssh"
chmod 700 "${SSH_USER_HOME}/.ssh"
touch "${SSH_USER_HOME}/.ssh/authorized_keys"
chmod 600 "${SSH_USER_HOME}/.ssh/authorized_keys"
mkdir -p "${DOCKFIN_DIR}/ssh"
chmod 700 "${DOCKFIN_DIR}/ssh"

# Docker socket group: only the dockfin-updater helper mounts docker.sock
# (the panel no longer does) and it runs as uid 10001, so it needs this
# group. Persist it in .env so later "docker compose pull && up -d" keeps
# it; the entrypoint also detects it live from the socket.
DOCKER_GID="$(stat -c %g /var/run/docker.sock 2>/dev/null || getent group docker 2>/dev/null | cut -d: -f3 || true)"
case "${DOCKER_GID}" in ''|*[!0-9]*) DOCKER_GID=999 ;; esac
if grep -q '^DOCKFIN_DOCKER_GID=' "${ENV_FILE}"; then
  sed -i "s/^DOCKFIN_DOCKER_GID=.*/DOCKFIN_DOCKER_GID=${DOCKER_GID}/" "${ENV_FILE}"
else
  echo "DOCKFIN_DOCKER_GID=${DOCKER_GID}" >> "${ENV_FILE}"
fi

echo "==> Ensuring shared Docker network (Traefik ↔ panel)…"
docker network create dockfin >/dev/null 2>&1 || true
mkdir -p "${DOCKFIN_DIR}/proxy/traefik/dynamic" "${DOCKFIN_DIR}/proxy/traefik/letsencrypt"

if [[ -f "${COMPOSE_FILE}" ]]; then cp -a "${COMPOSE_FILE}" "${COMPOSE_FILE}.bak"; fi
cat > "${COMPOSE_FILE}" <<EOF
services:
  postgres:
    image: postgres:16-alpine@sha256:38fc304aa5b136f221507ef048367b45c83eb46f171b72bb944de128966a79d6
    environment:
      POSTGRES_USER: dockfin
      POSTGRES_PASSWORD: \${POSTGRES_PASSWORD:?POSTGRES_PASSWORD is required}
      POSTGRES_DB: dockfin
    volumes:
      - dockfin-pg:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U dockfin"]
      interval: 5s
      timeout: 5s
      retries: 30
    restart: unless-stopped
    networks:
      - default

  # The panel has NO docker.sock and NO host install-dir mount: self-update
  # goes through dockfin-updater (token-authenticated, compose-network
  # only). The updater is the host-root trust boundary, not the panel.
  dockfin:
    image: ${IMAGE}
    # missing, not always: the installer pulls + cosign-verifies this
    # exact image first; "always" would re-pull the mutable tag during
    # "compose up" and could run a different, unverified digest.
    # Self-update pulls explicitly before up, so it is unaffected.
    pull_policy: missing
    env_file: .env
    environment:
      DOCKFIN_HTTP_ADDR: ":8000"
      DOCKFIN_UPDATER_URL: http://dockfin-updater:8090
      # DOCKFIN_UPDATER_TOKEN comes from .env via env_file above.
      DOCKFIN_AUTHORIZED_KEYS_FILE: /data/ssh/authorized_keys
    # Panel drops to uid 10001 in its entrypoint; these caps exist only for
    # that root ownership-migration phase and are dropped before exec.
    cap_drop:
      - ALL
    cap_add:
      - CHOWN
      - DAC_OVERRIDE
      - FOWNER
      - SETGID
      - SETUID
    security_opt:
      - no-new-privileges:true
    read_only: true
    tmpfs:
      - /tmp:rw,nosuid,nodev,size=2g
    ports:
      - "8000:8000"
    volumes:
      - dockfin-data:/data
    depends_on:
      postgres:
        condition: service_healthy
      # service_started, not service_healthy: a broken updater must
      # degrade auto-update, not block the panel from starting.
      dockfin-updater:
        condition: service_started
    restart: unless-stopped
    networks:
      default:
        aliases: [dockfin]
      dockfin:
        aliases: [dockfin]

  # Self-update helper: the ONLY service with docker.sock (host-root-
  # equivalent) and the host install dir. Same image, "dockfin updater".
  # No published port, default compose network only (never the external
  # tenant "dockfin" network), no data volume, and deliberately NO
  # env_file: only the token/dir/addr below, never the master key or DB
  # password. The token is interpolated by Compose from .env beside this
  # file; Compose fails closed if it is unset.
  dockfin-updater:
    image: ${IMAGE}
    pull_policy: missing
    command: ["updater"]
    environment:
      DOCKFIN_UPDATER_TOKEN: "\${DOCKFIN_UPDATER_TOKEN:?DOCKFIN_UPDATER_TOKEN is required in .env}"
      DOCKFIN_UPDATER_ADDR: ":8090"
      DOCKFIN_DIR: /host/dockfin
    # Same entrypoint ownership phase as the panel (uid 10001 drop).
    cap_drop:
      - ALL
    cap_add:
      - CHOWN
      - DAC_OVERRIDE
      - FOWNER
      - SETGID
      - SETUID
    security_opt:
      - no-new-privileges:true
    read_only: true
    tmpfs:
      - /tmp:rw,nosuid,nodev,size=2g
      # No data volume: /data is scratch HOME for the entrypoint/docker CLI.
      - /data:rw,nosuid,nodev,size=64m
    group_add:
      - "\${DOCKFIN_DOCKER_GID:-999}"
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - ${DOCKFIN_DIR}:/host/dockfin
    # Overrides the image HEALTHCHECK (panel :8000/health). /healthz needs
    # the bearer token; double-dollar escapes Compose interpolation so the
    # container shell expands the token from its own environment.
    healthcheck:
      test: ["CMD-SHELL", 'wget -q -O /dev/null --header="Authorization: Bearer \$\$DOCKFIN_UPDATER_TOKEN" http://127.0.0.1:8090/healthz']
      interval: 30s
      timeout: 5s
      start_period: 10s
      retries: 3
    restart: unless-stopped
    networks:
      - default

networks:
  dockfin:
    external: true
    name: dockfin

volumes:
  dockfin-pg:
  dockfin-data:
EOF

echo "==> Pulling ${IMAGE}…"
# Avoid host-exported DOCKFIN_* overriding compose/.env (breaks DB hostname).
unset DOCKFIN_DATABASE_URL DOCKFIN_MASTER_KEY DOCKFIN_HTTP_ADDR DOCKFIN_PUBLIC_URL DOCKFIN_DOCKER_GID DOCKFIN_UPDATER_TOKEN DOCKFIN_UPDATER_URL POSTGRES_PASSWORD COMPOSE_FILE COMPOSE_PROJECT_NAME COMPOSE_PROFILES COMPOSE_ENV_FILES 2>/dev/null || true
# COMPOSE_FILE is still needed below (seed_bootstrap_key chown/chmod);
# re-set it unexported so compose itself does not inherit a host value.
COMPOSE_FILE="${DOCKFIN_DIR}/docker-compose.yml"

if ! docker compose pull; then
  echo ""
  echo "Failed to pull ${IMAGE}"
  echo "If the GHCR package is private, make it public under:"
  echo "  https://github.com/users/foisalislambd/packages/container/dockfin/settings"
  echo "Or login first:  echo \$GHCR_TOKEN | docker login ghcr.io -u USERNAME --password-stdin"
  exit 1
fi

# Verify the release image signature before running it, when cosign is
# available. Custom images are not signed by the Dockfin release workflow,
# so they skip; unsigned pre-signing tags need the explicit opt-out.
if [[ "${DOCKFIN_SKIP_COSIGN_VERIFY:-}" == "1" ]]; then
  echo "==> Skipping cosign verification (DOCKFIN_SKIP_COSIGN_VERIFY=1)"
elif command -v cosign >/dev/null 2>&1; then
  case "${IMAGE}" in
    ghcr.io/foisalislambd/dockfin:*|ghcr.io/foisalislambd/dockfin@*|foisalislambd/dockfin:*|foisalislambd/dockfin@*|docker.io/foisalislambd/dockfin:*|docker.io/foisalislambd/dockfin@*)
      echo "==> Verifying image signature (cosign)…"
      # Verify the digest that was actually pulled, not the mutable
      # tag: the tag could move between pull and verify, and compose
      # (pull_policy: missing) runs the pulled digest.
      VERIFY_REF="${IMAGE}"
      PULLED_DIGEST="$(docker image inspect --format '{{index .RepoDigests 0}}' "${IMAGE}" 2>/dev/null || true)"
      case "${PULLED_DIGEST}" in
        *@sha256:*) VERIFY_REF="${PULLED_DIGEST}" ;;
      esac
      if ! cosign verify "${VERIFY_REF}" \
          --certificate-identity-regexp 'https://github.com/foisalislambd/dockfin/\.github/workflows/(release|docker-publish)\.yml@refs/(heads/main|tags/v.*)' \
          --certificate-oidc-issuer https://token.actions.githubusercontent.com >/dev/null; then
        echo "cosign verification FAILED for ${IMAGE}; refusing to start it." >&2
        echo "Releases from before image signing are unsigned; set DOCKFIN_SKIP_COSIGN_VERIFY=1 only if you accept that." >&2
        exit 1
      fi
      ;;
    *)
      echo "==> Custom image ${IMAGE}: skipping cosign verification (not a Dockfin release image)"
      ;;
  esac
else
  echo "==> cosign not found; skipping image signature verification (install cosign to enable it)"
fi

# Pre-authorize the bootstrap SSH key on the host and seed it into the panel
# data volume, so the panel container never needs host /root/.ssh mounted.
# Existing panel keys in the volume are never overwritten (upgrade path:
# the key sshd already trusts stays the key the panel presents).
seed_bootstrap_key() {
  local key="${DOCKFIN_DIR}/ssh/id_ed25519"
  if [[ ! -f "${key}" ]]; then
    echo "==> Generating bootstrap SSH key…"
    docker run --rm --entrypoint ssh-keygen \
      -v "${DOCKFIN_DIR}/ssh:/keys" "${IMAGE}" \
      -t ed25519 -N '' -f /keys/id_ed25519 -C dockfin-bootstrap >/dev/null
    chmod 600 "${key}"
    chmod 644 "${key}.pub"
  fi
  if [[ ! -f "${key}.pub" ]]; then
    # Private key survived but .pub was lost: re-derive it instead of
    # aborting the install (or worse, authorizing a mismatched key).
    docker run --rm --entrypoint ssh-keygen \
      -v "${DOCKFIN_DIR}/ssh:/keys" "${IMAGE}" \
      -y -f /keys/id_ed25519 > "${key}.pub"
    chmod 644 "${key}.pub"
  fi
  local pub material
  pub="$(cat "${key}.pub")"
  # The .pub content is appended verbatim to host root authorized_keys:
  # require exactly one plain ed25519 line so a planted multi-line or
  # options-prefixed (command=, from=) file cannot inject extra keys.
  if [[ "$(grep -c '' "${key}.pub")" -ne 1 ]] || ! [[ "${pub}" =~ ^ssh-ed25519[[:space:]][A-Za-z0-9+/=]+([[:space:]][^[:space:]]+)?$ ]]; then
    echo "Refusing to authorize malformed bootstrap public key: ${key}.pub" >&2
    exit 1
  fi
  material="$(awk '{print $1" "$2}' "${key}.pub")"
  if ! awk '{print $1" "$2}' "${SSH_USER_HOME}/.ssh/authorized_keys" | grep -qxF "${material}"; then
    echo "${pub}" >> "${SSH_USER_HOME}/.ssh/authorized_keys"
    chmod 600 "${SSH_USER_HOME}/.ssh/authorized_keys"
    echo "==> Authorized bootstrap key for host SSH (root)"
  fi
  docker compose run --rm --no-deps -T --entrypoint sh dockfin -c '
    mkdir -p /data/ssh /data/home
    if [ ! -f /data/ssh/id_ed25519 ]; then
      cat > /data/ssh/id_ed25519
      chmod 600 /data/ssh/id_ed25519
      printf "%s\n" "$1" > /data/ssh/id_ed25519.pub
      chmod 644 /data/ssh/id_ed25519.pub
    else
      cat >/dev/null
    fi
    chown -R 10001:10001 /data/ssh /data/home 2>/dev/null || true
    chmod 700 /data/ssh
  ' sh "${pub}" < "${key}"
  # The dockfin-updater helper (uid 10001) rewrites compose during
  # self-update and reads .env for Compose interpolation; the panel itself
  # no longer mounts the install dir. Keep .env 0600 either way.
  chown 10001:10001 "${COMPOSE_FILE}" "${ENV_FILE}" 2>/dev/null || true
  chmod 644 "${COMPOSE_FILE}"
  chmod 600 "${ENV_FILE}"
}
seed_bootstrap_key

echo "==> Starting Dockfin…"
# Recreate so a newly pulled digest actually replaces a running container.
docker compose up -d --force-recreate --remove-orphans

echo "==> Waiting for health…"
ok=0
for i in $(seq 1 60); do
  if curl -fsS --max-time 2 "http://127.0.0.1:8000/health" >/dev/null 2>&1; then
    ok=1
    break
  fi
  sleep 2
done

IP="$(hostname -I 2>/dev/null | awk '{print $1}')"
# Prefer the public IP for printed URLs: hostname -I is often the
# private NAT address, which the operator cannot open from outside.
if is_public_ipv4 "${PUBLIC_IP}"; then IP="${PUBLIC_IP}"; fi
IP="${IP:-$PUBLIC_IP}"

# Panel HTTPS comes up during install (proxy + Let's Encrypt IP
# certificate), before first register. Wait for the certificate so the
# register link printed below is the warning-free https URL. If
# issuance is still pending (e.g. port 80 blocked), fall back to the
# plain HTTP link with a clear note — never block the install on it.
HTTPS_READY=0
if [[ "${ok}" -eq 1 ]] && is_public_ipv4 "${PUBLIC_IP}" && ! grep -qiE '^DOCKFIN_HTTPS_ENABLED=(0|false|no|off)[[:space:]]*$' "${ENV_FILE}"; then
  echo "==> Waiting for panel HTTPS certificate (https://${PUBLIC_IP}/)…"
  for i in $(seq 1 60); do
    if curl -fsS --max-time 5 "https://${PUBLIC_IP}/health" >/dev/null 2>&1; then
      HTTPS_READY=1
      break
    fi
    sleep 5
  done
fi
if [[ "${HTTPS_READY}" -eq 1 ]]; then
  PANEL_BASE="https://${PUBLIC_IP}"
else
  PANEL_BASE="http://${IP}:8000"
fi

echo ""
if [[ "${ok}" -eq 1 ]]; then
  echo "Dockfin is ready (production)."
else
  echo "Containers started but Dockfin did not become healthy." >&2
  echo "Check: cd ${DOCKFIN_DIR} && docker compose logs -f dockfin" >&2
fi
echo ""
echo "  Dashboard: http://${IP}:8000/"
if [[ "${HTTPS_READY}" -eq 1 ]]; then
  echo "  HTTPS:     https://${PUBLIC_IP}/ (Let's Encrypt IP certificate, ready)"
else
  echo "  HTTPS:     https://${PUBLIC_IP}/ (certificate still issuing — check"
  echo "             ports 80/443 are open; plain HTTP above works meanwhile)"
fi
echo "  Health:    http://${IP}:8000/health"
echo "  Version:   http://${IP}:8000/api/v1/version"
echo "  Data:      ${DOCKFIN_DIR}"
echo "  Image:     ${IMAGE}"
echo ""
if [[ "${SETUP_TOKEN_GENERATED}" -eq 1 && "${EXISTING_ENV}" -eq 1 ]]; then
  echo "A setup token was added to ${ENV_FILE} (this install predates it)."
  echo "It is only needed if no admin account exists yet:"
  echo "  ${PANEL_BASE}/register?setup=${SETUP_TOKEN}"
  echo "If you already have an admin account, just sign in — the token is"
  echo "not needed and registration stays closed."
elif [[ "${SETUP_TOKEN_GENERATED}" -eq 1 ]]; then
  echo "Next: register your admin account NOW using this one-time setup link:"
  echo "  ${PANEL_BASE}/register?setup=${SETUP_TOKEN}"
  echo "The setup token is required for the first account, so nobody else can claim"
  echo "this instance first. It is also saved in ${ENV_FILE} (keep it secret)."
  echo "If an admin account already exists, the token is no longer needed."
else
  echo "Next: open the URL and register your admin account (setup token is in ${ENV_FILE})."
fi
echo "First register auto-adds this VPS as a server. Then create a project and deploy."
echo ""
echo "Auto-update runs through the dockfin-updater helper container (the only"
echo "service with docker.sock; no published port). If it is unhealthy, check:"
echo "  cd ${DOCKFIN_DIR} && docker compose ps && docker compose logs dockfin-updater"
echo ""
echo "Update later (this install is pinned to ${IMAGE}):"
echo "  re-run the installer from the newer release tag, or:"
echo "  sudo DOCKFIN_VERSION=<newer> bash -c 'curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v<newer>/scripts/install.sh | bash'"
echo "  (plain 'docker compose pull' only refreshes the pinned tag)"
echo ""
if [[ "${ok}" -ne 1 ]]; then
  exit 1
fi
