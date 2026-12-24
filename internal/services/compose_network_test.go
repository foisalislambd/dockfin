package services

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const testEnvNet = "dockfin-env-11111111-2222-3333-4444-555555555555"
const victimEnvNet = "dockfin-env-99999999-8888-7777-6666-555555555555"

func serviceNetworks(t *testing.T, out, svc string) map[string]bool {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("parse prepared: %v\n%s", err, out)
	}
	svcs, _ := doc["services"].(map[string]any)
	s, _ := svcs[svc].(map[string]any)
	if s == nil {
		t.Fatalf("service %q missing:\n%s", svc, out)
	}
	got := map[string]bool{}
	switch n := s["networks"].(type) {
	case []any:
		for _, e := range n {
			if str, ok := e.(string); ok {
				got[str] = true
			}
		}
	case map[string]any:
		for k := range n {
			got[k] = true
		}
	}
	return got
}

// Tenant isolation assignment: every stack service joins the environment
// network; only the proxy-facing service joins the shared ingress network;
// internal services (db/cache) never touch shared.
func TestPrepareComposeEnvironmentIsolation(t *testing.T) {
	raw := `# port: 8080
services:
  web:
    image: nginx
    environment:
      - SERVICE_URL_WEB
  db:
    image: postgres
  cache:
    image: redis
    networks:
      - default
`
	out, _, err := PrepareCompose(raw, PrepareOpts{
		BaseURL: "http://app.example.com", FQDN: "app.example.com",
		Network: "dockfin", InternalNetwork: testEnvNet, RouterName: "app",
	})
	if err != nil {
		t.Fatal(err)
	}
	web := serviceNetworks(t, out, "web")
	if !web["dockfin"] || !web[testEnvNet] || !web["default"] {
		t.Fatalf("web networks = %v, want default+shared+env\n%s", web, out)
	}
	for _, svc := range []string{"db", "cache"} {
		nets := serviceNetworks(t, out, svc)
		if nets["dockfin"] {
			t.Fatalf("%s joined shared ingress network: %v\n%s", svc, nets, out)
		}
		if !nets[testEnvNet] || !nets["default"] {
			t.Fatalf("%s networks = %v, want default+env\n%s", svc, nets, out)
		}
	}
	if !strings.Contains(out, "traefik.docker.network: dockfin") &&
		!strings.Contains(out, "traefik.docker.network=dockfin") {
		t.Fatalf("expected traefik.docker.network=dockfin label:\n%s", out)
	}
}

// Environment-only stack (no shared network): exposed service is routed
// via the environment network label, nothing joins shared.
func TestPrepareComposeEnvironmentOnlyRouting(t *testing.T) {
	raw := "# port: 8080\nservices:\n  web:\n    image: nginx\n    environment:\n      - SERVICE_URL_WEB\n  db:\n    image: postgres\n"
	out, _, err := PrepareCompose(raw, PrepareOpts{
		BaseURL: "http://app.example.com", FQDN: "app.example.com",
		InternalNetwork: testEnvNet, RouterName: "app",
	})
	if err != nil {
		t.Fatal(err)
	}
	if nets := serviceNetworks(t, out, "web"); nets["dockfin"] || !nets[testEnvNet] {
		t.Fatalf("web networks = %v, want env only\n%s", nets, out)
	}
	if !strings.Contains(out, "traefik.docker.network") || !strings.Contains(out, testEnvNet) {
		t.Fatalf("expected traefik.docker.network label pointing at env network:\n%s", out)
	}
}

// A tenant must not join another environment's network by referencing it
// in service networks, fixing a network name:, or network_mode container:.
func TestPrepareComposeRejectsForeignNetworkJoins(t *testing.T) {
	raw := `services:
  web:
    image: nginx
    networks:
      - default
      - ` + victimEnvNet + `
      - dockfin
  db:
    image: postgres
    networks:
      ` + victimEnvNet + `:
        aliases: [db]
networks:
  sneaky:
    name: ` + victimEnvNet + `
  shared:
    name: dockfin
`
	out, _, err := PrepareCompose(raw, PrepareOpts{
		BaseURL: "http://app.example.com", FQDN: "app.example.com",
		Network: "dockfin", InternalNetwork: testEnvNet, RouterName: "app",
		ProxyService: "web",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, svc := range []string{"web", "db"} {
		if serviceNetworks(t, out, svc)[victimEnvNet] {
			t.Fatalf("%s joined victim environment network:\n%s", svc, out)
		}
	}
	if serviceNetworks(t, out, "db")["dockfin"] {
		t.Fatalf("db joined shared network:\n%s", out)
	}
	// Fixed names aliasing managed networks are stripped, so compose
	// creates stack-local networks instead of joining the real ones.
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	nets, _ := doc["networks"].(map[string]any)
	for _, key := range []string{"sneaky", "shared"} {
		entry, _ := nets[key].(map[string]any)
		if entry == nil {
			continue
		}
		if _, has := entry["name"]; has {
			t.Fatalf("networks.%s kept fixed managed name: %v\n%s", key, entry, out)
		}
		if _, has := entry["external"]; has {
			t.Fatalf("networks.%s kept external: %v\n%s", key, entry, out)
		}
	}
}

func TestPrepareComposeRejectsContainerNetworkMode(t *testing.T) {
	for _, mode := range []string{"container:dockfin-db-11111111-2222-3333-4444-555555555555", "ns:/proc/1/ns/net"} {
		raw := "services:\n  web:\n    image: nginx\n    network_mode: \"" + mode + "\"\n"
		if _, _, err := PrepareCompose(raw, PrepareOpts{Network: "dockfin", InternalNetwork: testEnvNet}); err == nil {
			t.Fatalf("network_mode %q accepted, want error", mode)
		}
	}
	// host / service: stay for shipped templates.
	for _, mode := range []string{"host", "service:web"} {
		raw := "services:\n  web:\n    image: nginx\n  side:\n    image: busybox\n    network_mode: \"" + mode + "\"\n"
		if _, _, err := PrepareCompose(raw, PrepareOpts{Network: "dockfin", InternalNetwork: testEnvNet}); err != nil {
			t.Fatalf("network_mode %q rejected: %v", mode, err)
		}
	}
}

// Map-form networks keep aliases while gaining env + (proxy only) shared.
func TestPrepareComposeMapFormNetworksKeepAliases(t *testing.T) {
	raw := `services:
  web:
    image: nginx
    networks:
      default:
        aliases: [app]
  db:
    image: postgres
    networks:
      default:
        aliases: [database]
`
	out, _, err := PrepareCompose(raw, PrepareOpts{
		BaseURL: "http://app.example.com", FQDN: "app.example.com",
		Network: "dockfin", InternalNetwork: testEnvNet, RouterName: "app",
		ProxyService: "web",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "database") || !strings.Contains(out, "aliases") {
		t.Fatalf("aliases dropped:\n%s", out)
	}
	if nets := serviceNetworks(t, out, "db"); nets["dockfin"] || !nets[testEnvNet] {
		t.Fatalf("db networks = %v\n%s", nets, out)
	}
}

// Preview isolation: with the preview network as InternalNetwork, every
// stack service joins it (never the production environment network), only
// the routed service joins shared ingress, and tenant compose cannot
// claim/join the production environment network or another preview's
// network by fixing a network name.
func TestPrepareComposePreviewIsolation(t *testing.T) {
	const previewNet = "dockfin-preview-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee-pr-7"
	const otherPreviewNet = "dockfin-preview-99999999-8888-7777-6666-555555555555-pr-3"
	raw := "# port: 8080\nservices:\n  web:\n    image: nginx\n    environment:\n      - SERVICE_URL_WEB\n    networks:\n      - default\n      - " + testEnvNet + "\n      - " + otherPreviewNet + "\n  db:\n    image: postgres\nnetworks:\n  prod:\n    name: " + testEnvNet + "\n    external: true\n  other:\n    name: " + otherPreviewNet + "\n    external: true\n"
	out, _, err := PrepareCompose(raw, PrepareOpts{
		BaseURL: "http://7.app.example.com", FQDN: "7.app.example.com",
		Network: "dockfin", InternalNetwork: previewNet, RouterName: "app-pr-7",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, testEnvNet) || strings.Contains(out, otherPreviewNet) {
		t.Fatalf("preview compose must not reference production/other-preview networks:\n%s", out)
	}
	web := serviceNetworks(t, out, "web")
	if !web["dockfin"] || !web[previewNet] || !web["default"] {
		t.Fatalf("web networks = %v, want default+shared+preview\n%s", web, out)
	}
	db := serviceNetworks(t, out, "db")
	if db["dockfin"] || !db[previewNet] {
		t.Fatalf("db networks = %v, want preview only (+default)\n%s", db, out)
	}
}
