#!/usr/bin/env bash
set -euo pipefail

# Dockfin — local / development install
#
# Builds a local Docker image from this repo and runs compose (no registry pull).
# Uses the same install dir as production by default so rebuilds keep your DB.
# For production servers use scripts/install.sh instead (pulls from GHCR).
#
# Usage (from repo root):
#   sudo bash scripts/install-dev.sh
#
# Optional:
#   DOCKFIN_DIR=/data/dockfin      # same as production (default)
#   DOCKFIN_IMAGE=dockfin:local
#   DOCKFIN_VERSION=dev
#   DOCKFIN_HOST_PORT=8000         # host port published to the panel

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

DOCKFIN_DIR="${DOCKFIN_DIR:-/data/dockfin}"
COMPOSE_FILE="${DOCKFIN_DIR}/docker-compose.yml"
ENV_FILE="${DOCKFIN_DIR}/.env"
IMAGE="${DOCKFIN_IMAGE:-dockfin:local}"
VERSION="${DOCKFIN_VERSION:-dev}"
HOST_PORT="${DOCKFIN_HOST_PORT:-8000}"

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
# No leading zeros: bash arithmetic would read 08000 as octal.
if ! [[ "${HOST_PORT}" =~ ^(0|[1-9][0-9]*)$ ]] || (( HOST_PORT < 1 || HOST_PORT > 65535 )); then
  echo "DOCKFIN_HOST_PORT must be 1-65535" >&2; exit 1
fi

if ! [[ "${VERSION}" =~ ^[A-Za-z0-9][A-Za-z0-9._+-]*$ ]]; then
  echo "Invalid DOCKFIN_VERSION: ${VERSION}" >&2; exit 1
fi

echo "==> Dockfin development installer"
echo "    Repo:        ${REPO_ROOT}"
echo "    Install dir: ${DOCKFIN_DIR}"
echo "    Image:       ${IMAGE} (built locally — no pull)"
echo "    Port:        ${HOST_PORT}"

if [[ "${EUID}" -ne 0 ]]; then
  echo "Please run as root: sudo bash scripts/install-dev.sh"
  exit 1
fi

if [[ ! -f "${REPO_ROOT}/deploy/docker/Dockerfile.api" ]]; then
  echo "Dockerfile not found. Run this script from a dockfin git checkout:"
  echo "  cd /path/to/dockfin && sudo bash scripts/install-dev.sh"
  exit 1
fi

if ! command -v docker >/dev/null 2>&1; then
  # Same GPG-pinned apt-repo install as production; never curl|sh,
  # even for dev (this script runs as root, often on a real VPS).
  echo "==> Installing Docker (official apt repo, GPG-verified)…"
  # shellcheck disable=SC1091
  . /etc/os-release 2>/dev/null || true
  case "${ID:-}" in
    debian|ubuntu) ;;
    *)
      echo "Docker is not installed, and this installer only auto-installs it on Debian/Ubuntu (detected: ${ID:-unknown})." >&2
      echo "Install Docker Engine + the Compose plugin manually (https://docs.docker.com/engine/install/), then re-run." >&2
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

if ! docker info >/dev/null 2>&1; then
  systemctl start docker 2>/dev/null || service docker start 2>/dev/null || true
  if ! docker info >/dev/null 2>&1; then
    echo "Docker is installed but the daemon is not reachable; start it (systemctl start docker), then re-run." >&2
    exit 1
  fi
fi

if ! docker compose version >/dev/null 2>&1; then
  echo "Docker Compose plugin required."
  exit 1
fi

for cmd in curl openssl; do
  command -v "${cmd}" >/dev/null 2>&1 || { echo "Required command not found: ${cmd}" >&2; exit 1; }
done

# Dev-panel trap (same as production): if a host dev panel
# (go run ./cmd/dockfin serve) already holds the port, compose would
# fail to bind and its data lives in the dev Postgres, not this stack.
if [[ "${DOCKFIN_SKIP_PORT_CHECK:-}" != "1" ]]; then
  if (exec 3<>"/dev/tcp/127.0.0.1/${HOST_PORT}") 2>/dev/null; then
    exec 3>&- 3<&- || true
    PANEL_CONTAINER="$(docker ps --filter "publish=${HOST_PORT}" \
      --filter "label=com.docker.compose.project.working_dir=${DOCKFIN_DIR}" \
      --filter 'label=com.docker.compose.service=dockfin' \
      --format '{{.Names}}' 2>/dev/null | head -n1)"
    if [[ -z "${PANEL_CONTAINER}" ]]; then
      echo "Port ${HOST_PORT} is already in use by something that is not the Dockfin" >&2
      echo "compose panel in ${DOCKFIN_DIR}. Stop the host dev panel first;" >&2
      echo "its data lives in the dev Postgres, NOT in this stack's volume." >&2
      exit 1
    fi
  fi
fi

echo "==> Building ${IMAGE} from source…"
docker build \
  -f "${REPO_ROOT}/deploy/docker/Dockerfile.api" \
  --build-arg "VERSION=${VERSION}" \
  -t "${IMAGE}" \
  "${REPO_ROOT}"

mkdir -p "${DOCKFIN_DIR}"
# Updater (uid 10001) creates status/compose temp files in this dir.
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
  IFS=. read -r _o1 _o2 _o3 _o4 <<< "${PUBLIC_IP}"
  if (( 10#${_o1} > 255 || 10#${_o2} > 255 || 10#${_o3} > 255 || 10#${_o4} > 255 )); then
    PUBLIC_IP="127.0.0.1"
  fi
fi

SETUP_TOKEN=""
SETUP_TOKEN_GENERATED=0
if [[ ! -f "${ENV_FILE}" ]]; then
  MASTER_KEY=$(openssl rand -hex 32)
  DB_PASS=$(openssl rand -hex 24)
  SETUP_TOKEN=$(openssl rand -hex 32)
  SETUP_TOKEN_GENERATED=1
  METRICS_TOKEN=$(openssl rand -hex 32)
  UPDATER_TOKEN=$(openssl rand -hex 32)
  (umask 077; cat > "${ENV_FILE}" <<EOF
DOCKFIN_ENV=development
DOCKFIN_HTTP_ADDR=:8000
DOCKFIN_DATABASE_URL=postgres://dockfin:${DB_PASS}@postgres:5432/dockfin?sslmode=disable
DOCKFIN_MASTER_KEY=${MASTER_KEY}
DOCKFIN_MASTER_KEY_OLD=
DOCKFIN_CORS_ORIGINS=http://${PUBLIC_IP}:${HOST_PORT}
DOCKFIN_PUBLIC_URL=http://${PUBLIC_IP}:${HOST_PORT}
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
  echo "==> Generated .env for development"
else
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
  if ! grep -qE '^DOCKFIN_SETUP_TOKEN=.{32,}' "${ENV_FILE}"; then
    SETUP_TOKEN=$(openssl rand -hex 32)
    if grep -q '^DOCKFIN_SETUP_TOKEN=' "${ENV_FILE}"; then
    sed -i "s/^DOCKFIN_SETUP_TOKEN=.*/DOCKFIN_SETUP_TOKEN=${SETUP_TOKEN}/" "${ENV_FILE}"
    else
    echo "DOCKFIN_SETUP_TOKEN=${SETUP_TOKEN}" >> "${ENV_FILE}"
    fi
    SETUP_TOKEN_GENERATED=1
  fi
  # Metrics token parity with production installer on existing .env.
  if ! grep -qE '^DOCKFIN_METRICS_TOKEN=.{32,}' "${ENV_FILE}"; then
    METRICS_TOKEN=$(openssl rand -hex 32)
    if grep -q '^DOCKFIN_METRICS_TOKEN=' "${ENV_FILE}"; then
      sed -i "s/^DOCKFIN_METRICS_TOKEN=.*/DOCKFIN_METRICS_TOKEN=${METRICS_TOKEN}/" "${ENV_FILE}"
    else
      echo "DOCKFIN_METRICS_TOKEN=${METRICS_TOKEN}" >> "${ENV_FILE}"
    fi
  fi
  if ! grep -q '^DOCKFIN_AUTHORIZED_KEYS_FILE=' "${ENV_FILE}"; then
    echo "DOCKFIN_AUTHORIZED_KEYS_FILE=/data/ssh/authorized_keys" >> "${ENV_FILE}"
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
  chmod 600 "${ENV_FILE}"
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

# Same volume names as production so switching install.sh ↔ install-dev.sh keeps DB/data.
# The panel mounts neither host /root/.ssh nor docker.sock: bootstrap is
# pre-authorized by seed_bootstrap_key below, self-update goes through the
# dockfin-updater helper. Panel joins external "dockfin" network so Traefik
# can route Settings Domain → panel :8000; the updater stays on the default
# compose network only, with no published port.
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
    pull_policy: never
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
      - "${HOST_PORT}:8000"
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
    pull_policy: never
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

echo "==> Starting (local image, skip pull)…"
unset DOCKFIN_DATABASE_URL DOCKFIN_MASTER_KEY DOCKFIN_HTTP_ADDR DOCKFIN_PUBLIC_URL DOCKFIN_DOCKER_GID DOCKFIN_UPDATER_TOKEN DOCKFIN_UPDATER_URL POSTGRES_PASSWORD COMPOSE_FILE COMPOSE_PROJECT_NAME COMPOSE_PROFILES COMPOSE_ENV_FILES 2>/dev/null || true
# COMPOSE_FILE is still needed below (seed_bootstrap_key chown/chmod);
# re-set it unexported so compose itself does not inherit a host value.
COMPOSE_FILE="${DOCKFIN_DIR}/docker-compose.yml"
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

docker compose up -d --pull never --force-recreate --remove-orphans

echo "==> Waiting for health…"
ok=0
for i in $(seq 1 60); do
  if curl -fsS --max-time 2 "http://127.0.0.1:${HOST_PORT}/health" >/dev/null 2>&1; then
    ok=1
    break
  fi
  sleep 2
done

IP="$(hostname -I 2>/dev/null | awk '{print $1}')"
if [[ "${PUBLIC_IP}" != "127.0.0.1" ]]; then IP="${PUBLIC_IP}"; fi
IP="${IP:-$PUBLIC_IP}"

echo ""
if [[ "${ok}" -eq 1 ]]; then
  echo "Dockfin is ready (development)."
else
  echo "Containers started but Dockfin did not become healthy." >&2
  echo "  cd ${DOCKFIN_DIR} && docker compose logs -f dockfin" >&2
fi
echo ""
echo "  Dashboard: http://${IP}:${HOST_PORT}/"
echo "  Health:    http://${IP}:${HOST_PORT}/health"
echo "  Data:      ${DOCKFIN_DIR}"
echo "  Image:     ${IMAGE}"
echo ""
if [[ "${SETUP_TOKEN_GENERATED}" -eq 1 ]]; then
  echo "Register your admin account using this one-time setup link:"
  echo "  http://${IP}:${HOST_PORT}/register?setup=${SETUP_TOKEN}"
  echo "The setup token is required for the first account and is saved in ${ENV_FILE}."
  echo "If an admin account already exists, the token is no longer needed."
  echo ""
fi
echo "Auto-update runs through the dockfin-updater helper container (the only"
echo "service with docker.sock; no published port). If it is unhealthy, check:"
echo "  cd ${DOCKFIN_DIR} && docker compose ps && docker compose logs dockfin-updater"
echo ""
echo "Rebuild after code changes:"
echo "  sudo bash ${SCRIPT_DIR}/install-dev.sh"
echo ""
echo "Switch to production image (GHCR):"
echo "  curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.7.5/scripts/install.sh | sudo bash"
echo ""
if [[ "${ok}" -ne 1 ]]; then
  exit 1
fi
