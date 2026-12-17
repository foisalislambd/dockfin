#!/bin/sh
# Dockfin panel entrypoint: fix ownership as root, then drop to the
# unprivileged "dockfin" user (uid/gid 10001) before exec'ing the panel.
#
# Why root at all: existing installs have a root-owned /data volume (the
# panel used to run as root). A plain `USER 10001` image could not read or
# write that volume and every upgrade would break. So the entrypoint starts
# as root ONLY to chown the data volume (and the compose/.env files the
# self-updater rewrites), then drops uid/gid, supplementary groups (keeping
# only the docker socket's group, so self-update still works), all
# capabilities, and sets no-new-privs. The panel process itself never runs
# as root.
#
# Honest limit: access to /var/run/docker.sock is host-root-equivalent no
# matter which uid holds it. Non-root still matters — a panel RCE no longer
# starts as container root with host /root/.ssh mounted — but treat panel
# compromise as host compromise. See docs/PRODUCTION.md.
#
# Escape hatch: DOCKFIN_RUN_AS_ROOT=1 skips the drop (debugging only).
set -eu

PANEL_UID=10001
PANEL_GID=10001
DATA_DIR="${DOCKFIN_DATA_DIR:-/data}"

# Already non-root (compose `user:` or rootless runtime): nothing to fix,
# ownership is the operator's responsibility in that mode.
if [ "$(id -u)" != "0" ]; then
  exec "$@"
fi

if [ "${DOCKFIN_RUN_AS_ROOT:-}" = "1" ]; then
  echo "dockfin-entrypoint: WARNING DOCKFIN_RUN_AS_ROOT=1, panel runs as root" >&2
  exec "$@"
fi

# --- ownership migration -------------------------------------------------
# Only chown -R when the volume root is not already panel-owned, so steady
# state restarts do not walk a large backup tree.
mkdir -p "${DATA_DIR}/ssh" "${DATA_DIR}/home" 2>/dev/null || true
data_owner="$(stat -c %u "${DATA_DIR}" 2>/dev/null || echo unknown)"
if [ "${data_owner}" != "${PANEL_UID}" ]; then
  echo "dockfin-entrypoint: migrating ${DATA_DIR} ownership to ${PANEL_UID}:${PANEL_GID} (one-time)" >&2
  chown -R "${PANEL_UID}:${PANEL_GID}" "${DATA_DIR}" 2>/dev/null \
    || echo "dockfin-entrypoint: WARNING could not chown ${DATA_DIR}; panel may fail to write its data dir" >&2
else
  chown "${PANEL_UID}:${PANEL_GID}" "${DATA_DIR}/ssh" "${DATA_DIR}/home" 2>/dev/null || true
fi
chmod 700 "${DATA_DIR}/ssh" 2>/dev/null || true

# Self-update rewrites docker-compose.yml and reads .env in the install dir
# (mounted at /host/dockfin). Hand those two files to the panel user; the
# rest of the host tree stays root-owned.
for f in /host/dockfin/docker-compose.yml /host/dockfin/.env; do
  if [ -e "${f}" ] && [ "$(stat -c %u "${f}" 2>/dev/null || echo unknown)" != "${PANEL_UID}" ]; then
    chown "${PANEL_UID}:${PANEL_GID}" "${f}" 2>/dev/null \
      || echo "dockfin-entrypoint: WARNING could not chown ${f}; self-update may fail" >&2
  fi
done

# git/docker CLIs want a writable HOME; keep it inside the data volume so a
# read-only root filesystem works.
case "${HOME:-}" in
  ""|/root) HOME="${DATA_DIR}/home"; export HOME ;;
esac

# --- drop privileges -----------------------------------------------------
# Supplementary groups: panel group plus the docker socket's group (the
# socket is root:docker 0660 on most hosts; without its group, self-update
# and instance backup lose docker access after the uid drop).
groups="${PANEL_GID}"
if [ -S /var/run/docker.sock ]; then
  sock_gid="$(stat -c %g /var/run/docker.sock 2>/dev/null || echo '')"
  case "${sock_gid}" in
    ''|*[!0-9]*) ;;
    "${PANEL_GID}") ;;
    *) groups="${groups},${sock_gid}" ;;
  esac
fi

# BusyBox setpriv lacks --reuid; only use the util-linux one.
# No --bounding-set=-all: with compose cap_drop ALL (no CAP_SETPCAP) newer
# util-linux setpriv fails EPERM applying it (alpine 3.25); cap_drop already
# empties the bounding set and the uid drop clears permitted/effective caps.
if command -v setpriv >/dev/null 2>&1 && setpriv --help 2>&1 | grep -q -- '--reuid'; then
  exec setpriv \
    --reuid="${PANEL_UID}" --regid="${PANEL_GID}" --groups="${groups}" \
    --inh-caps=-all --ambient-caps=-all \
    --no-new-privs \
    "$@"
fi

# Fallback (no setpriv in image): su-exec drops uid/gid and clears
# supplementary groups, so docker.sock access then relies on compose
# group_add. Capabilities are cleared by the kernel on uid change.
if command -v su-exec >/dev/null 2>&1; then
  echo "dockfin-entrypoint: WARNING util-linux setpriv missing, falling back to su-exec" >&2
  exec su-exec "${PANEL_UID}:${PANEL_GID}" "$@"
fi

echo "dockfin-entrypoint: ERROR neither setpriv nor su-exec available; refusing to run panel as root" >&2
echo "dockfin-entrypoint: set DOCKFIN_RUN_AS_ROOT=1 only if you accept running as root" >&2
exit 1
