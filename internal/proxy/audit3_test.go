package proxy

import (
	"strings"
	"testing"
)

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

func TestManagedNetworkPanelAndStackProjects(t *testing.T) {
	for _, n := range []string{"dockfin_default", "coolify_default",
		"dockfin-abcdef12_default", "dockfin-abcdef12", "dockfin-build-net",
		"dockfin-updater", "DOCKFIN_DEFAULT"} {
		if !IsManagedNetworkName(n) {
			t.Errorf("%q must be managed", n)
		}
	}
	for _, n := range []string{"runtimes", "prod-net"} {
		if IsManagedNetworkName(n) {
			t.Errorf("%q must not be managed", n)
		}
	}
	for _, bad := range []string{"dockfin_default", "myapp_default", "dockfin-abcdef12_default"} {
		if ValidDestinationNetwork(bad) {
			t.Errorf("destination network %q must be rejected", bad)
		}
	}
}

func TestCaddyDirectiveLabelsGroups(t *testing.T) {
	single := CaddyLabels("app", "a.example.com", "8080", false)
	got := CaddyDirectiveLabels(single, "basicauth=alice hash", true)
	if len(got) != 1 || got[0] != "caddy.basicauth=alice hash" {
		t.Fatalf("single-host directive = %v", got)
	}
	multi := CaddyLabels("app", "a.example.com,b.example.com", "8080", false)
	got = CaddyDirectiveLabels(multi, "basicauth=alice hash", true)
	if len(got) != 2 || got[0] != "caddy_0.basicauth=alice hash" || got[1] != "caddy_1.basicauth=alice hash" {
		t.Fatalf("multi-host directive = %v", got)
	}
	got = CaddyDirectiveLabels(multi, "redir=https://www.a.example.com{uri}", false)
	if len(got) != 1 || got[0] != "caddy_0.redir=https://www.a.example.com{uri}" {
		t.Fatalf("first-group directive = %v", got)
	}
}

func TestWantAutoHTTPSExclusions(t *testing.T) {
	for _, d := range []string{"foo.localhost", "intranet", "192.0.2.10",
		"app.local", "app.internal", "app.lan", "*.example.com",
		"app.example.com,web.203.0.113.10.sslip.io"} {
		if WantAutoHTTPS(d) {
			t.Errorf("WantAutoHTTPS(%q) must be false", d)
		}
	}
	if !WantAutoHTTPS("app.example.com") {
		t.Error("custom domain must want auto HTTPS")
	}
}

func TestTraefikStackComposeCaserverAndDigest(t *testing.T) {
	t.Setenv("DOCKFIN_ACME_DIRECTORY", "https://acme-staging-v02.api.letsencrypt.org/directory")
	out, err := TraefikStackCompose("traefik:v3.6@sha256:abcdef", "dockfin", "a@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if got := countOccurrences(out, "acme.caserver="); got != 2 {
		t.Errorf("swarm stack caserver lines = %d, want 2:\n%s", got, out)
	}
	t.Setenv("DOCKFIN_ACME_DIRECTORY", "https://evil.example.com/\n      - --api.insecure=true")
	if _, err := TraefikStackCompose("traefik:v3.6", "dockfin", "a@example.com"); err == nil {
		t.Error("newline in ACME directory must be rejected")
	}
}

func countOccurrences(s, sub string) int {
	n := 0
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			n++
		}
	}
	return n
}

func TestTraefikWildcardHostRule(t *testing.T) {
	got := TraefikHostRule([]string{"*.example.com", "app.example.com"})
	want := "HostRegexp(`^.+\\.example\\.com$`) || Host(`app.example.com`)"
	if got != want {
		t.Fatalf("wildcard rule = %q, want %q", got, want)
	}
}

func TestPanelRoutePriority(t *testing.T) {
	yaml := buildPanelDynamicYAML("panel.example.com", "http://dockfin:8000", true)
	if !strings.Contains(yaml, "priority: 10000") {
		t.Fatalf("panel route missing priority:\n%s", yaml)
	}
}
