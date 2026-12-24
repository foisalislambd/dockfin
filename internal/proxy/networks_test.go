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

func TestPreviewNetworkName(t *testing.T) {
	id := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	want := "dockfin-preview-" + id + "-pr-42"
	if got := PreviewNetworkName(id, 42); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if got := PreviewNetworkName(strings.ToUpper(id), 42); got != want {
		t.Fatalf("uppercase uuid: got %q", got)
	}
	for _, tc := range []struct {
		id string
		pr int
	}{
		{"", 1}, {"dockfin", 1}, {"1111", 1}, {id + "; rm -rf /", 1},
		{"--network=host", 1}, {id, 0}, {id, -3}, {id, 1000000000},
	} {
		if got := PreviewNetworkName(tc.id, tc.pr); got != "" {
			t.Fatalf("PreviewNetworkName(%q,%d) = %q, want empty", tc.id, tc.pr, got)
		}
	}
}

func TestIsPreviewAndManagedNetwork(t *testing.T) {
	preview := "dockfin-preview-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee-pr-42"
	if !IsPreviewNetwork(preview) || !IsManagedNetworkName(preview) {
		t.Fatal("preview network must be recognized as managed")
	}
	if ValidDestinationNetwork(preview) {
		t.Fatal("preview network must never be a destination/ingress network")
	}
	for _, n := range []string{
		"dockfin-preview-not-a-uuid-pr-1",
		"dockfin-preview-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee-pr-0",
		"dockfin-preview-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee-pr-01",
		"dockfin-preview-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee-pr-evil",
		"dockfin-preview-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		"dockfin-preview-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee-pr-1_default",
	} {
		if IsPreviewNetwork(n) {
			t.Fatalf("%q must not validate as a preview network", n)
		}
		// The dockfin-preview- prefix is still managed territory: a
		// tenant must not claim any such name via compose.
		if !IsManagedNetworkName(n) {
			t.Fatalf("%q should be managed (prefix)", n)
		}
		if ProxyReconnectNetwork(n) {
			t.Fatalf("proxy must not reconnect to %q", n)
		}
	}
}

func TestProxyReconnectPreviewNetwork(t *testing.T) {
	preview := "dockfin-preview-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee-pr-42"
	if !ProxyReconnectNetwork(preview) {
		t.Fatal("proxy should reconnect to a preview network of a traefik-enabled container")
	}
	for _, want := range []string{"dockfin-preview-", "-pr-[0-9]", "traefik.enable"} {
		if !strings.Contains(proxyReconnectScript, want) {
			t.Fatalf("reconnect script missing %q", want)
		}
	}
}
