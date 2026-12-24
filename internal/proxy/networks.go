package proxy

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/dockfin/dockfin/internal/sshx"
	"golang.org/x/crypto/ssh"
)

// Tenant network isolation model (residual round R2):
//
//   - The destination/proxy network (default "dockfin") is the SHARED
//     ingress network. Only the proxy, the panel, the maintenance
//     container and proxy-exposed containers belong on it.
//   - Each environment additionally gets its own internal network,
//     EnvironmentNetworkName(envID). Every resource of that environment
//     (apps, databases, all compose-stack services) joins it, so
//     same-environment service discovery (app -> database by container
//     name / alias) keeps working while other environments/tenants have
//     no network path to it at all.
//   - Preview deployments (PR previews) get their own isolated network
//     per application+PR, PreviewNetworkName(appID, prID), by default:
//     a preview cannot reach the production environment network (its
//     databases/services) at all. Only an explicit per-application
//     opt-in lets trusted previews join the environment network, and
//     public (fork) previews never do. The proxy joins a preview
//     network only for Traefik-enabled preview containers, exactly as
//     for environment networks.
//   - Databases and non-exposed compose services must join ONLY the
//     environment network (plus their compose project default network),
//     never the shared ingress network.
//   - The proxy joins an environment network only when a Traefik-enabled
//     container lives there (EnsureProxyJoinedResourceNetworks), which is
//     what lets an exposed container be reachable without the shared
//     network on Traefik destinations. Caddy destinations keep exposed
//     containers on the shared network because caddy-docker-proxy routes
//     only containers sharing its CADDY_INGRESS_NETWORKS list, which is
//     fixed at proxy start.

var envNetworkRE = regexp.MustCompile(`^dockfin-env-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// EnvironmentNetworkName returns the per-environment internal Docker
// network name for an environment UUID, or "" when the id is not a UUID
// (callers must treat "" as "no internal network", never invent a name
// from unvalidated input: the name ends up in docker argv and compose).
func EnvironmentNetworkName(environmentID string) string {
	id := strings.ToLower(strings.TrimSpace(environmentID))
	if !uuidRE.MatchString(id) {
		return ""
	}
	return "dockfin-env-" + id
}

// IsEnvironmentNetwork reports whether name is a Dockfin per-environment
// internal network.
func IsEnvironmentNetwork(name string) bool {
	return envNetworkRE.MatchString(strings.ToLower(strings.TrimSpace(name)))
}

var previewNetworkRE = regexp.MustCompile(`^dockfin-preview-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}-pr-[1-9][0-9]{0,9}$`)

// PreviewNetworkName returns the isolated per-preview Docker network
// name dockfin-preview-<app-uuid>-pr-<n>, or "" when the app id is not
// a UUID or the PR number is out of range (callers must treat "" as
// "no preview network", never invent a name from unvalidated input:
// the name ends up in docker argv and compose).
func PreviewNetworkName(applicationID string, pullRequestID int) string {
	id := strings.ToLower(strings.TrimSpace(applicationID))
	if !uuidRE.MatchString(id) || pullRequestID < 1 || pullRequestID > 999999999 {
		return ""
	}
	return "dockfin-preview-" + id + "-pr-" + strconv.Itoa(pullRequestID)
}

// IsPreviewNetwork reports whether name is a Dockfin per-preview
// isolated network.
func IsPreviewNetwork(name string) bool {
	return previewNetworkRE.MatchString(strings.ToLower(strings.TrimSpace(name)))
}

// IsManagedNetworkName reports whether name is a host-global network name
// Dockfin itself manages (shared ingress, per-environment, compose stack
// projects, proxy infra). Tenant compose must never be able to claim or
// join one of these by fixing a network `name:` — that would put the
// tenant's containers on another tenant's (or the panel's) network.
var stackProjectNetworkRE = regexp.MustCompile(`^dockfin-[0-9a-f]{8}([_-].*)?$`)

func IsManagedNetworkName(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	switch n {
	case "dockfin", "coolify", "bridge", "host", "none", "ingress", "docker_gwbridge",
		// The panel's own compose project default network (project
		// "dockfin" in /data/dockfin): panel + postgres + updater live
		// there, so a tenant fixing this name joins the control plane.
		"dockfin_default", "coolify_default",
		// Per-app BuildKit build network and infra container names a
		// tenant must not claim as a network identity either.
		"dockfin-build-net", "dockfin-updater", "dockfin-postgres",
		"dockfin-redis", "dockfin-sentinel", "dockfin-db",
		"dockfin-cloudflared", "dockfin-buildkit":
		return true
	}
	return IsEnvironmentNetwork(n) || IsPreviewNetwork(n) ||
		// Application/service compose projects are named
		// dockfin-<id8>; their default (and any fixed) networks are
		// dockfin-<id8>_default etc. Joining one crosses into another
		// tenant's stack.
		stackProjectNetworkRE.MatchString(n) ||
		strings.HasPrefix(n, "dockfin-env-") ||
		strings.HasPrefix(n, "dockfin-preview-") ||
		strings.HasPrefix(n, "dockfin-svc-") ||
		strings.HasPrefix(n, "dockfin-proxy") ||
		strings.HasPrefix(n, "dockfin-maintenance")
}

// ValidDestinationNetwork reports whether name may be used as a shared
// destination/proxy (ingress) network. Docker built-ins (host = host
// network namespace, bridge, none, swarm plumbing), per-environment
// internal networks and compose stack project networks are refused: a
// destination pointing at one would place tenant containers inside
// another tenant's isolation boundary (or the host's).
func ValidDestinationNetwork(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if !validDockerNetworkName(n) || sshx.ReservedNetworkName(n) {
		return false
	}
	if IsEnvironmentNetwork(n) || IsPreviewNetwork(n) || strings.HasPrefix(n, "dockfin-env-") ||
		strings.HasPrefix(n, "dockfin-preview-") ||
		strings.HasPrefix(n, "dockfin-svc-") || strings.HasPrefix(n, "dockfin-proxy") ||
		strings.HasPrefix(n, "dockfin-maintenance") {
		return false
	}
	// A compose project default network (<project>_default) is some
	// stack's private network — for the panel project it holds the
	// panel, its Postgres and the updater. It is never a legitimate
	// shared ingress network. The shared network itself ("dockfin")
	// stays valid.
	if strings.HasSuffix(n, "_default") || stackProjectNetworkRE.MatchString(n) {
		return false
	}
	return true
}

// EnsureEnvironmentNetwork creates the environment's internal network on
// the target host if missing. Swarm destinations need an overlay
// attachable network so `docker service create --network` and compose
// external networks can use it across nodes; plain destinations get a
// normal bridge network. The network is deliberately NOT --internal:
// same-environment containers still need outbound internet (package
// registries, APIs); isolation here is about inbound reachability from
// other tenants, which a dedicated bridge already removes.
func EnsureEnvironmentNetwork(client *ssh.Client, environmentID string, swarm bool) (string, error) {
	name := EnvironmentNetworkName(environmentID)
	if name == "" {
		return "", fmt.Errorf("invalid environment id %q", environmentID)
	}
	return ensureManagedNetwork(client, name, swarm)
}

// EnsurePreviewNetwork creates the preview's isolated network on the
// target host if missing (overlay attachable for swarm destinations,
// like EnsureEnvironmentNetwork).
func EnsurePreviewNetwork(client *ssh.Client, applicationID string, pullRequestID int, swarm bool) (string, error) {
	name := PreviewNetworkName(applicationID, pullRequestID)
	if name == "" {
		return "", fmt.Errorf("invalid preview network identity %q pr %d", applicationID, pullRequestID)
	}
	return ensureManagedNetwork(client, name, swarm)
}

func ensureManagedNetwork(client *ssh.Client, name string, swarm bool) (string, error) {
	if client == nil {
		return "", fmt.Errorf("ssh client is nil")
	}
	if _, _, err := sshx.RunArgs(client, "docker", "network", "inspect", name); err == nil {
		return name, nil
	}
	var err error
	if swarm {
		_, _, err = sshx.RunArgs(client, "docker", "network", "create", "-d", "overlay", "--attachable", name)
		if err != nil {
			// Lost a create race with a concurrent deploy: fine if it exists now.
			if _, _, ierr := sshx.RunArgs(client, "docker", "network", "inspect", name); ierr == nil {
				return name, nil
			}
			return "", fmt.Errorf("create network %s: %w", name, err)
		}
		return name, nil
	}
	if err := sshx.EnsureNetwork(client, name); err != nil {
		return "", err
	}
	return name, nil
}

// RemoveEnvironmentNetwork best-effort removes an environment network
// (environment deletion / move). It disconnects the proxy first and
// never touches any other network. Errors are ignored: a network with
// containers still attached simply stays until they are gone, and a
// later cleanup can retry.
func RemoveEnvironmentNetwork(client *ssh.Client, environmentID string) {
	removeManagedNetwork(client, EnvironmentNetworkName(environmentID))
}

// RemovePreviewNetwork best-effort removes a preview's isolated network
// (preview deletion). It disconnects the proxy first and never touches
// any other network; a network with containers still attached stays
// until they are gone.
func RemovePreviewNetwork(client *ssh.Client, applicationID string, pullRequestID int) {
	removeManagedNetwork(client, PreviewNetworkName(applicationID, pullRequestID))
}

func removeManagedNetwork(client *ssh.Client, name string) {
	if name == "" || client == nil {
		return
	}
	_, _, _ = sshx.RunArgs(client, "docker", "network", "disconnect", "-f", name, TraefikContainer)
	_, _, _ = sshx.RunArgs(client, "docker", "network", "rm", name)
}
