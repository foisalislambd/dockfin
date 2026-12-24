package proxy

import "testing"

func TestReservedProxyLabels(t *testing.T) {
	reserved := []string{
		"caddy=victim.example",
		"caddy_0=victim.example",
		"caddy_1.reverse_proxy={{upstreams 8080}}",
		"dockfin.app=00000000-0000-0000-0000-000000000000",
		"com.docker.compose.project=dockfin-abcdef12",
		"coolify.managed=true",
		"traefik.docker.network=host",
		"traefik.tcp.services.x.loadbalancer.server.port=22",
		"traefik.udp.routers.x.entrypoints=dns",
	}
	for _, l := range reserved {
		if !isReservedProxyLabel(l) {
			t.Errorf("label must be reserved: %s", l)
		}
	}
	for _, l := range []string{"myapp.tier=web", "com.example.owner=team"} {
		if isReservedProxyLabel(l) {
			t.Errorf("benign label must pass: %s", l)
		}
	}
}

func TestValidDestinationNetwork(t *testing.T) {
	for _, bad := range []string{"host", "bridge", "none", "ingress", "docker_gwbridge",
		"dockfin-build-net", "dockfin-env-123e4567-e89b-12d3-a456-426614174000",
		"dockfin-svc-abcdef12", "dockfin-proxy", "-evil", ""} {
		if ValidDestinationNetwork(bad) {
			t.Errorf("network must be rejected: %q", bad)
		}
	}
	for _, good := range []string{"dockfin", "coolify", "my-ingress"} {
		if !ValidDestinationNetwork(good) {
			t.Errorf("network must pass: %q", good)
		}
	}
}
