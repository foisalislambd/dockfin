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
case "${DOCKFIN_DIR}" in
  /*) ;;
  *) echo "DOCKFIN_DIR must be an absolute path" >&2; exit 1 ;;
esac
case "${DOCKFIN_DIR}" in
  *[[:space:]:]*) echo "DOCKFIN_DIR must not contain whitespace or ':'" >&2; exit 1 ;;
esac
if ! [[ "${IMAGE}" =~ ^[A-Za-z0-9][A-Za-z0-9._/:@-]*$ ]]; then
  echo "Invalid image reference: ${IMAGE}" >&2; exit 1
fi
if ! [[ "${HOST_PORT}" =~ ^[0-9]+$ ]] || (( HOST_PORT < 1 || HOST_PORT > 65535 )); then
  echo "DOCKFIN_HOST_PORT must be 1-65535" >&2; exit 1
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
  echo "==> Installing Docker…"
  curl -fsSL https://get.docker.com | sh
  systemctl enable --now docker
fi

if ! docker compose version >/dev/null 2>&1; then
  echo "Docker Compose plugin required."
  exit 1
fi

for cmd in curl openssl; do
  command -v "${cmd}" >/dev/null 2>&1 || { echo "Required command not found: ${cmd}" >&2; exit 1; }
done

echo "==> Building ${IMAGE} from source…"
docker build \
  -f "${REPO_ROOT}/deploy/docker/Dockerfile.api" \
  --build-arg "VERSION=${VERSION}" \
  -t "${IMAGE}" \
  "${REPO_ROOT}"

mkdir -p "${DOCKFIN_DIR}"
cd "${DOCKFIN_DIR}"

PUBLIC_IP="$(curl -4 -fsS --max-time 5 https://api.ipify.org 2>/dev/null \
  || curl -4 -fsS --max-time 5 https://ifconfig.me/ip 2>/dev/null \
  || hostname -I 2>/dev/null | awk '{print $1}')"
PUBLIC_IP="$(echo "${PUBLIC_IP}" | tr -d '[:space:]')"
if ! [[ "${PUBLIC_IP}" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]]; then
  PUBLIC_IP="127.0.0.1"
fi

SETUP_TOKEN=""
SETUP_TOKEN_GENERATED=0
if [[ ! -f "${ENV_FILE}" ]]; then
  MASTER_KEY=$(openssl rand -hex 32)
  DB_PASS=$(openssl rand -hex 24)
  SETUP_TOKEN=$(openssl rand -hex 32)
  SETUP_TOKEN_GENERATED=1
  METRICS_TOKEN=$(openssl rand -hex 32)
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
DOCKFIN_AUTHORIZED_KEYS_FILE=/data/ssh/authorized_keys
EOF
  )
  chmod 600 "${ENV_FILE}"
  echo "==> Generated .env for development"
else
  if ! grep -q '^POSTGRES_PASSWORD=' "${ENV_FILE}"; then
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
  if ! grep -q '^DOCKFIN_SETUP_TOKEN=' "${ENV_FILE}"; then
    SETUP_TOKEN=$(openssl rand -hex 32)
    echo "DOCKFIN_SETUP_TOKEN=${SETUP_TOKEN}" >> "${ENV_FILE}"
    SETUP_TOKEN_GENERATED=1
  fi
  if ! grep -q '^DOCKFIN_AUTHORIZED_KEYS_FILE=' "${ENV_FILE}"; then
    echo "DOCKFIN_AUTHORIZED_KEYS_FILE=/data/ssh/authorized_keys" >> "${ENV_FILE}"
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

# Docker socket group: panel runs as uid 10001 and needs this group for
# self-update/backup docker access. Persist it in .env so later
# "docker compose pull && up -d" keeps it; entrypoint also detects it live.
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
# Mount host root .ssh so AuthorizePublicKey writes the bootstrap key on the VPS
# (container filesystem alone cannot SSH back to the host → "No Docker").
# Join external "dockfin" network so Traefik can route Settings Domain → panel :8000.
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

  dockfin:
    image: ${IMAGE}
    pull_policy: never
    env_file: .env
    environment:
      DOCKFIN_HTTP_ADDR: ":8000"
      # Auto-update runs "docker compose pull/up -d" against the install dir.
      DOCKFIN_DIR: /host/dockfin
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
    group_add:
      - "\${DOCKFIN_DOCKER_GID:-999}"
    ports:
      - "${HOST_PORT}:8000"
    volumes:
      - dockfin-data:/data
      - /var/run/docker.sock:/var/run/docker.sock
      - ${DOCKFIN_DIR}:/host/dockfin
    depends_on:
      postgres:
        condition: service_healthy
    restart: unless-stopped
    networks:
      default:
        aliases: [dockfin]
      dockfin:
        aliases: [dockfin]

networks:
  dockfin:
    external: true
    name: dockfin

volumes:
  dockfin-pg:
  dockfin-data:
EOF

echo "==> Starting (local image, skip pull)…"
unset DOCKFIN_DATABASE_URL DOCKFIN_MASTER_KEY DOCKFIN_HTTP_ADDR DOCKFIN_PUBLIC_URL DOCKFIN_DOCKER_GID 2>/dev/null || true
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
  local pub material
  pub="$(cat "${key}.pub")"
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
  # Self-update (panel uid 10001) rewrites compose and reads .env.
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
echo "Rebuild after code changes:"
echo "  sudo bash ${SCRIPT_DIR}/install-dev.sh"
echo ""
echo "Switch to production image (GHCR):"
echo "  curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.4.0/scripts/install.sh | sudo bash"
echo ""
if [[ "${ok}" -ne 1 ]]; then
  exit 1
fi
