#!/bin/sh
# Dockfin entrypoint, shared by the panel (`dockfin serve`) and the
# dockfin-updater helper (`dockfin updater`): fix ownership as root, then
# drop to the unprivileged "dockfin" user (uid/gid 10001) before exec.
#
# Why root at all: existing installs have a root-owned /data volume (the
# panel used to run as root). A plain `USER 10001` image could not read or
# write that volume and every upgrade would break. So the entrypoint starts
# as root ONLY to chown the data volume (panel; the updater gets a scratch
# tmpfs /data instead) and the compose/.env files the updater rewrites,
# then drops uid/gid, supplementary groups, all capabilities, and sets
# no-new-privs. Neither process itself ever runs as root.
#
# Trust boundary: the panel mounts NO docker.sock and NO host install dir;
# it reaches the updater over the compose network with a bearer token.
# Only the updater container holds /var/run/docker.sock (plus the install
# dir), and socket access is host-root-equivalent no matter which uid
# holds it — so the socket-group logic below only ever fires in the
# updater, where the socket exists. Treat updater compromise as host
# compromise; panel compromise alone no longer is. See docs/PRODUCTION.md.
#
# Escape hatch: DOCKFIN_RUN_AS_ROOT=1 skips the drop (debugging only).
set -eu

PANEL_UID=10001
PANEL_GID=10001
DATA_DIR="${DOCKFIN_DATA_DIR:-/data}"
# The root phase below chown -R's DATA_DIR: refuse system paths so a
# stray DOCKFIN_DATA_DIR=/etc (or /) cannot re-own the container/host
# filesystem to uid 10001 before the drop.
case "${DATA_DIR}" in
  /*) ;;
  *) echo "dockfin-entrypoint: ERROR DOCKFIN_DATA_DIR must be absolute: ${DATA_DIR}" >&2; exit 1 ;;
esac
case "${DATA_DIR}" in
  */../*|*/..)
    echo "dockfin-entrypoint: ERROR DOCKFIN_DATA_DIR must not contain '..': ${DATA_DIR}" >&2; exit 1 ;;
esac
case "${DATA_DIR}" in
  /|/etc|/etc/*|/usr|/usr/*|/bin|/bin/*|/sbin|/sbin/*|/proc|/proc/*|/sys|/sys/*|/dev|/dev/*|/root|/root/*|/host|/host/*)
    echo "dockfin-entrypoint: ERROR refusing system DOCKFIN_DATA_DIR: ${DATA_DIR}" >&2; exit 1 ;;
esac

# Already non-root (compose `user:` or rootless runtime): nothing to fix,
# ownership is the operator's responsibility in that mode.
if [ "$(id -u)" != "0" ]; then
  exec "$@"
fi

if [ "${DOCKFIN_RUN_AS_ROOT:-}" = "1" ]; then
  echo "dockfin-entrypoint: WARNING DOCKFIN_RUN_AS_ROOT=1, process runs as root" >&2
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
  # ssh/home are small; always fix recursively so a root-owned
  # bootstrap private key inside an otherwise panel-owned volume
  # (partial migration / restored backup) stays readable by uid 10001.
  chown -R "${PANEL_UID}:${PANEL_GID}" "${DATA_DIR}/ssh" "${DATA_DIR}/home" 2>/dev/null || true
fi
chmod 700 "${DATA_DIR}/ssh" 2>/dev/null || true

# Updater only: self-update rewrites docker-compose.yml and reads .env in
# the install dir (mounted at /host/dockfin in the updater; the panel has
# no such mount, so this loop is a no-op there). Hand those two files to
# uid 10001; the rest of the host tree stays root-owned.
for f in /host/dockfin/docker-compose.yml /host/dockfin/.env; do
  if [ -e "${f}" ] && [ "$(stat -c %u "${f}" 2>/dev/null || echo unknown)" != "${PANEL_UID}" ]; then
    chown "${PANEL_UID}:${PANEL_GID}" "${f}" 2>/dev/null \
      || echo "dockfin-entrypoint: WARNING could not chown ${f}; self-update may fail" >&2
  fi
done

# git/docker CLIs want a writable HOME; keep it inside /data (panel data
# volume, updater scratch tmpfs) so a read-only root filesystem works.
case "${HOME:-}" in
  ""|/root) HOME="${DATA_DIR}/home"; export HOME ;;
esac

# --- drop privileges -----------------------------------------------------
# Supplementary groups: the dockfin group, plus — updater only, the sole
# container with the socket mounted — the docker socket's group (the
# socket is root:docker 0660 on most hosts; without its group the updater
# loses docker access after the uid drop). The panel has no socket, so it
# keeps only its own group.
groups="${PANEL_GID}"
if [ -S /var/run/docker.sock ]; then
  sock_gid="$(stat -c %g /var/run/docker.sock 2>/dev/null || echo '')"
  case "${sock_gid}" in
    ''|*[!0-9]*) ;;
    "${PANEL_GID}") ;;
    # Never add the root group: socket access is already host-root
    # equivalent, gid 0 would also expose root-group files.
    0) echo "dockfin-entrypoint: WARNING docker.sock group is 0; not adding root group" >&2 ;;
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
# supplementary groups, so updater docker.sock access then relies on
# compose group_add. Capabilities are cleared by the kernel on uid change.
if command -v su-exec >/dev/null 2>&1; then
  echo "dockfin-entrypoint: WARNING util-linux setpriv missing, falling back to su-exec" >&2
  exec su-exec "${PANEL_UID}:${PANEL_GID}" "$@"
fi

echo "dockfin-entrypoint: ERROR neither setpriv nor su-exec available; refusing to run as root" >&2
echo "dockfin-entrypoint: set DOCKFIN_RUN_AS_ROOT=1 only if you accept running as root" >&2
exit 1
