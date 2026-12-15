package proxy

import (
	"strings"
	"testing"
)

func TestEnvironmentNetworkName(t *testing.T) {
	id := "11111111-2222-3333-4444-555555555555"
	if got := EnvironmentNetworkName(id); got != "dockfin-env-"+id {
		t.Fatalf("got %q", got)
	}
	if got := EnvironmentNetworkName(strings.ToUpper(id)); got != "dockfin-env-"+id {
		t.Fatalf("uppercase uuid: got %q", got)
	}
	for _, bad := range []string{"", "dockfin", "1111", id + "; rm -rf /", "--network=host", "dockfin-env-" + id} {
		if got := EnvironmentNetworkName(bad); got != "" {
			t.Fatalf("EnvironmentNetworkName(%q) = %q, want empty", bad, got)
		}
	}
}

func TestIsEnvironmentAndManagedNetwork(t *testing.T) {
	env := "dockfin-env-11111111-2222-3333-4444-555555555555"
	if !IsEnvironmentNetwork(env) || !IsManagedNetworkName(env) {
		t.Fatal("env network must be recognized as managed")
	}
	for _, n := range []string{"dockfin", "coolify", "bridge", "host", "dockfin-svc-abcd1234_default", "dockfin-env-not-a-uuid"} {
		if !IsManagedNetworkName(n) {
			t.Fatalf("%q should be managed", n)
		}
	}
	for _, n := range []string{"runtimes", "myapp_default", "prod-net", ""} {
		if IsManagedNetworkName(n) {
			t.Fatalf("%q should not be managed", n)
		}
	}
	if IsEnvironmentNetwork("dockfin-env-not-a-uuid") {
		t.Fatal("non-uuid env name must not validate")
	}
}

func TestProxyReconnectNetworkAllowlist(t *testing.T) {
	for _, n := range []string{"dockfin", "dockfin-env-11111111-2222-3333-4444-555555555555"} {
		if !ProxyReconnectNetwork(n) {
			t.Fatalf("proxy should reconnect to %q", n)
		}
	}
	// Compose project defaults, tenant networks and infra networks must
	// never pull the proxy in.
	for _, n := range []string{"", "bridge", "host", "none", "ingress", "docker_gwbridge",
		"dockfin-svc-abcd1234_default", "myapp_default", "runtimes", "prod-net"} {
		if ProxyReconnectNetwork(n) {
			t.Fatalf("proxy must not reconnect to %q", n)
		}
	}
}

func TestProxyReconnectScriptFiltering(t *testing.T) {
	// Only traefik.enable containers trigger a join; the old dockfin-*
	// name heuristic (which pulled the proxy onto database networks)
	// must stay gone.
	if strings.Contains(proxyReconnectScript, "/dockfin-*") {
		t.Fatal("reconnect script still joins networks of all dockfin-* containers")
	}
	if !strings.Contains(proxyReconnectScript, "traefik.enable") {
		t.Fatal("reconnect script must gate on traefik.enable")
	}
	for _, want := range []string{"dockfin)", "dockfin-env-"} {
		if !strings.Contains(proxyReconnectScript, want) {
			t.Fatalf("reconnect script missing allowlist case %q", want)
		}
	}
}
