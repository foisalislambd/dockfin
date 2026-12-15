#!/usr/bin/env bash
set -euo pipefail

# Dockfin — production install (Ubuntu/Debian)
#
#   curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.4.0/scripts/install.sh | sudo bash
#
# Pulls the published image from GitHub Container Registry (GHCR), then starts
# Postgres + Dockfin via Docker Compose. No manual .env editing.
# Docker itself is installed from Docker's official apt repository with a
# pinned GPG fingerprint (Debian/Ubuntu); other distros must install Docker
# first. If cosign is present, the image signature is verified before start.
#
# Optional:
#   DOCKFIN_VERSION=2.4.0          # image tag (default: this release, pinned)
#   DOCKFIN_IMAGE=ghcr.io/...:...  # full override
#   DOCKFIN_DIR=/data/dockfin      # install directory
#   DOCKFIN_SKIP_COSIGN_VERIFY=1   # skip signature check (unsigned old tags)

DOCKFIN_DIR="${DOCKFIN_DIR:-/data/dockfin}"
COMPOSE_FILE="${DOCKFIN_DIR}/docker-compose.yml"
ENV_FILE="${DOCKFIN_DIR}/.env"

# Production default: GitHub Packages (GHCR)
GHCR_IMAGE="ghcr.io/foisalislambd/dockfin"
VERSION="${DOCKFIN_VERSION:-2.4.0}"
IMAGE="${DOCKFIN_IMAGE:-${GHCR_IMAGE}:${VERSION}}"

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

echo "==> Dockfin production installer"
echo "    Install dir: ${DOCKFIN_DIR}"
echo "    Image:       ${IMAGE}"
echo "    Registry:    GitHub Container Registry (ghcr.io)"

if [[ "${EUID}" -ne 0 ]]; then
  echo "Please run as root:"
  echo "  curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v2.4.0/scripts/install.sh | sudo bash"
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
  DOCKER_KEY_FP="$(gpg --show-keys --with-colons /etc/apt/keyrings/docker.asc 2>/dev/null | awk -F: '/^fpr:/{print $10; exit}')"
  if [[ "${DOCKER_KEY_FP}" != "9DC858229FC7DD38854AE2D88D81803C0EBFCD88" ]]; then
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
DOCKFIN_ENV=production
DOCKFIN_HTTP_ADDR=:8000
DOCKFIN_DATABASE_URL=postgres://dockfin:${DB_PASS}@postgres:5432/dockfin?sslmode=disable
DOCKFIN_MASTER_KEY=${MASTER_KEY}
DOCKFIN_MASTER_KEY_OLD=
DOCKFIN_CORS_ORIGINS=http://${PUBLIC_IP}:8000
DOCKFIN_PUBLIC_URL=http://${PUBLIC_IP}:8000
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
  echo "==> Generated secure secrets"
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
  # Ensure production env flag on existing installs
  if grep -q '^DOCKFIN_ENV=' "${ENV_FILE}"; then
    sed -i 's/^DOCKFIN_ENV=.*/DOCKFIN_ENV=production/' "${ENV_FILE}"
  else
    echo "DOCKFIN_ENV=production" >> "${ENV_FILE}"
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
    pull_policy: always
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
      - "8000:8000"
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

echo "==> Pulling ${IMAGE}…"
# Avoid host-exported DOCKFIN_* overriding compose/.env (breaks DB hostname).
unset DOCKFIN_DATABASE_URL DOCKFIN_MASTER_KEY DOCKFIN_HTTP_ADDR DOCKFIN_PUBLIC_URL DOCKFIN_DOCKER_GID 2>/dev/null || true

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
      if ! cosign verify "${IMAGE}" \
          --certificate-identity-regexp 'https://github.com/foisalislambd/dockfin/.*' \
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
IP="${IP:-$PUBLIC_IP}"

echo ""
if [[ "${ok}" -eq 1 ]]; then
  echo "Dockfin is ready (production)."
else
  echo "Containers started but Dockfin did not become healthy." >&2
  echo "Check: cd ${DOCKFIN_DIR} && docker compose logs -f dockfin" >&2
fi
echo ""
echo "  Dashboard: http://${IP}:8000/"
echo "  Health:    http://${IP}:8000/health"
echo "  Version:   http://${IP}:8000/api/v1/version"
echo "  Data:      ${DOCKFIN_DIR}"
echo "  Image:     ${IMAGE}"
echo ""
if [[ "${SETUP_TOKEN_GENERATED}" -eq 1 ]]; then
  echo "Next: register your admin account NOW using this one-time setup link:"
  echo "  http://${IP}:8000/register?setup=${SETUP_TOKEN}"
  echo "The setup token is required for the first account, so nobody else can claim"
  echo "this instance first. It is also saved in ${ENV_FILE} (keep it secret)."
  echo "If an admin account already exists, the token is no longer needed."
else
  echo "Next: open the URL and register your admin account (setup token is in ${ENV_FILE})."
fi
echo "First register auto-adds this VPS as a server. Then create a project and deploy."
echo ""
echo "Update later (this install is pinned to ${IMAGE}):"
echo "  re-run the installer from the newer release tag, or:"
echo "  sudo DOCKFIN_VERSION=<newer> bash -c 'curl -fsSL https://raw.githubusercontent.com/foisalislambd/dockfin/v<newer>/scripts/install.sh | bash'"
echo "  (plain 'docker compose pull' only refreshes the pinned tag)"
echo ""
if [[ "${ok}" -ne 1 ]]; then
  exit 1
fi
