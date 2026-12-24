package services

import (
	"strings"
	"testing"
)

// Screenshot High 1: two domains on the same unit, one saved without a
// port and one with the unit's inferred port, produced two Traefik
// services on one container with no router->service link, so Traefik
// 404'd both hosts ("cannot be linked automatically with multiple
// Services"). They must merge into one router, and every router must
// carry an explicit .service label.
func TestPrepareComposeSameUnitTwoDomainsMergeAndLink(t *testing.T) {
	raw := "services:\n  dashy:\n    image: lissy93/dashy\n    expose: [\"8080\"]\n"
	out, _, err := PrepareCompose(raw, PrepareOpts{
		RouterName: "demo-dashy-a670303c", Network: "dockfin",
		FQDN: "demo-dashy-429df344.203.0.113.10.sslip.io",
		Routes: []UnitRoute{
			{Unit: "dashy", Hosts: []string{"demo-dashy-429df344.203.0.113.10.sslip.io"}},
			{Unit: "dashy", Hosts: []string{"dashy-unit-97086e80.203.0.113.10.sslip.io"}, Port: "8080"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	labels := labelsOf(t, out, "dashy")
	services := 0
	for k := range labels {
		if strings.HasPrefix(k, "traefik.http.services.") && strings.HasSuffix(k, ".loadbalancer.server.port") {
			services++
		}
		if strings.HasPrefix(k, "traefik.http.routers.") && strings.HasSuffix(k, ".rule") {
			router := strings.TrimSuffix(strings.TrimPrefix(k, "traefik.http.routers."), ".rule")
			if labels["traefik.http.routers."+router+".service"] == "" {
				t.Fatalf("router %s has no explicit service link: %v", router, labels)
			}
		}
	}
	if services != 1 {
		t.Fatalf("same unit+port must merge to one Traefik service, got %d: %v\n%s", services, labels, out)
	}
	rule := labels["traefik.http.routers.demo-dashy-a670303c.rule"]
	if !strings.Contains(rule, "demo-dashy-429df344") || !strings.Contains(rule, "dashy-unit-97086e80") {
		t.Fatalf("merged rule must carry both hosts: %q", rule)
	}
	if labels["traefik.http.services.demo-dashy-a670303c.loadbalancer.server.port"] != "8080" {
		t.Fatalf("port = %v", labels)
	}
}

// Two genuinely different ports on one unit stay two routers, each
// explicitly linked to its own service.
func TestPrepareComposeSameUnitTwoPortsExplicitServiceLink(t *testing.T) {
	raw := "services:\n  app:\n    image: myapp\n    expose: [\"3000\", \"9000\"]\n"
	out, _, err := PrepareCompose(raw, PrepareOpts{
		RouterName: "app-abc", Network: "dockfin",
		FQDN: "app.203.0.113.10.sslip.io",
		Routes: []UnitRoute{
			{Unit: "app", Hosts: []string{"app.203.0.113.10.sslip.io"}, Port: "3000"},
			{Unit: "app", Hosts: []string{"admin.203.0.113.10.sslip.io"}, Port: "9000"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	labels := labelsOf(t, out, "app")
	routers := 0
	for k := range labels {
		if strings.HasPrefix(k, "traefik.http.routers.") && strings.HasSuffix(k, ".rule") {
			routers++
			router := strings.TrimSuffix(strings.TrimPrefix(k, "traefik.http.routers."), ".rule")
			svc := labels["traefik.http.routers."+router+".service"]
			if svc == "" || labels["traefik.http.services."+svc+".loadbalancer.server.port"] == "" {
				t.Fatalf("router %s not linked to a defined service: %v", router, labels)
			}
		}
	}
	if routers != 2 {
		t.Fatalf("want 2 routers, got %d: %v", routers, labels)
	}
}
