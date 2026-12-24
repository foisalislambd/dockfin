package proxy

import (
	"fmt"
	"strings"

	"github.com/dockfin/dockfin/internal/sshx"
	"golang.org/x/crypto/ssh"
)

// SkipProxyNetworkConnect reports networks that must never be attached to dockfin-proxy.
func SkipProxyNetworkConnect(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "bridge", "host", "none", "ingress", "docker_gwbridge":
		return true
	default:
		return false
	}
}

// ProxyReconnectNetwork reports whether the proxy may be (re)attached to a
// network discovered on a Traefik-enabled container. Only Dockfin-managed
// ingress/environment networks qualify:
//
//   - the shared destination network (default "dockfin"; a custom-named
//     destination network is the proxy's primary network from StartProxy
//     and persists across reboots, so it needs no reconnect), and
//   - per-environment internal networks (dockfin-env-<uuid>), which the
//     proxy must join to route to environment-only exposed containers, and
//   - per-preview isolated networks (dockfin-preview-<app-uuid>-pr-<n>),
//     which the proxy must join to route to preview containers. Only
//     Traefik-enabled containers trigger either join (script below), so
//     a preview's non-exposed compose services never pull the proxy in.
//
// Compose project default networks and arbitrary tenant networks are NOT
// joined: the proxy has no business reaching a stack's internal database
// containers, and joining every network of every dockfin-* container (the
// old behaviour, which included databases) gave a compromised proxy a
// path into every tenant's internals.
func ProxyReconnectNetwork(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if SkipProxyNetworkConnect(n) {
		return false
	}
	return n == "dockfin" || IsEnvironmentNetwork(n) || IsPreviewNetwork(n)
}

// proxyReconnectScript is kept as a const so tests can assert the exact
// filtering the remote shell applies.
const proxyReconnectScript = `
set +e
proxy=dockfin-proxy
docker inspect "$proxy" >/dev/null 2>&1 || exit 0
running=$(docker inspect -f '{{.State.Running}}' "$proxy" 2>/dev/null || echo false)
[ "$running" = "true" ] || exit 0
docker ps -q | while read -r id; do
  [ -n "$id" ] || continue
  name=$(docker inspect -f '{{.Name}}' "$id" 2>/dev/null || true)
  case "$name" in
    /dockfin-proxy) continue ;;
  esac
  en=$(docker inspect -f '{{index .Config.Labels "traefik.enable"}}' "$id" 2>/dev/null || true)
  keep=0
  if [ "$en" = "true" ] || [ "$en" = "True" ] || [ "$en" = "TRUE" ]; then keep=1; fi
  [ "$keep" = 1 ] || continue
  docker inspect -f '{{range $k, $v := .NetworkSettings.Networks}}{{println $k}}{{end}}' "$id" 2>/dev/null
done | sort -u | while read -r net; do
  [ -n "$net" ] || continue
  case "$net" in
    dockfin) ;;
    dockfin-env-????????-????-????-????-????????????) ;;
    dockfin-preview-????????-????-????-????-????????????-pr-[0-9]*)
      # The glob cannot express "digits only" for the PR suffix; reject
      # anything else (dockfin-preview-<uuid>-pr-evil and friends).
      pr=${net##*-pr-}
      case "$pr" in ''|*[!0-9]*|0*) continue ;; esac
      [ ${#pr} -le 9 ] || continue
      ;;
    *) continue ;;
  esac
  docker network connect "$net" "$proxy" >/dev/null 2>&1 || true
done
exit 0
`

// EnsureProxyJoinedResourceNetworks attaches dockfin-proxy to the managed
// ingress/environment networks used by Traefik-enabled containers. Docker
// drops extra attachments after a host reboot even when the proxy
// container itself comes back up. Only traefik.enable=true containers
// trigger a join — databases and other dockfin-* containers must not pull
// the proxy onto their internal networks.
func EnsureProxyJoinedResourceNetworks(client *ssh.Client) error {
	if client == nil {
		return fmt.Errorf("ssh client is nil")
	}
	_, errOut, err := sshx.RunArgs(client, "sh", "-c", proxyReconnectScript)
	if err != nil {
		return fmt.Errorf("proxy network reconnect: %v %s", err, strings.TrimSpace(errOut))
	}
	return nil
}
