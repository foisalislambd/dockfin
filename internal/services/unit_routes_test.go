package services

import (
	"strings"
	"testing"
	"time"

	"github.com/dockfin/dockfin/internal/store"
	"gopkg.in/yaml.v3"
)

// labelsOf parses prepared compose and returns one unit's labels.
func labelsOf(t *testing.T, prepared, unit string) map[string]string {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(prepared), &doc); err != nil {
		t.Fatal(err)
	}
	normalized, err := normalizeYAMLValue(doc)
	if err != nil {
		t.Fatal(err)
	}
	doc, _ = normalized.(map[string]any)
	services, _ := doc["services"].(map[string]any)
	svc, _ := services[unit].(map[string]any)
	if svc == nil {
		t.Fatalf("unit %s missing in:\n%s", unit, prepared)
	}
	return labelMap(svc)
}

func networksOf(t *testing.T, prepared, unit string) map[string]bool {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(prepared), &doc); err != nil {
		t.Fatal(err)
	}
	normalized, _ := normalizeYAMLValue(doc)
	doc, _ = normalized.(map[string]any)
	services, _ := doc["services"].(map[string]any)
	svc, _ := services[unit].(map[string]any)
	out := map[string]bool{}
	for _, n := range normalizeNetworkList(svc["networks"]) {
		if s, ok := n.(string); ok {
			out[s] = true
		}
	}
	if nets, ok := svc["networks"].(map[string]any); ok {
		for n := range nets {
			out[n] = true
		}
	}
	return out
}

func TestPrepareComposeMultiUnitRouting(t *testing.T) {
	raw := `
services:
  web:
    image: nginx
    expose: ["3000"]
    environment:
      - SERVICE_URL_WEB
      - API_URL=${SERVICE_URL_API}
  api:
    image: myapi
    expose: ["8080"]
    environment:
      - SERVICE_URL_API
  db:
    image: postgres:16
`
	out, env, err := PrepareCompose(raw, PrepareOpts{
		ServiceID: "abc", RouterName: "shop-abc", Network: "dockfin",
		InternalNetwork: "dockfin-env-test",
		FQDN:            "shop.example.com",
		Routes: []UnitRoute{
			{Unit: "web", Hosts: []string{"shop.example.com", "www.shop.example.com"}, Port: "3000", Redirect: "non-www", ForceHTTPS: true},
			{Unit: "api", Hosts: []string{"api.shop.example.com"}, Port: "8080", NoIndex: true, ForceHTTPS: false},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	web := labelsOf(t, out, "web")
	if web["traefik.http.routers.shop-abc.rule"] != "Host(`shop.example.com`) || Host(`www.shop.example.com`)" {
		t.Fatalf("web rule = %v\n%s", web, out)
	}
	if web["traefik.http.services.shop-abc.loadbalancer.server.port"] != "3000" {
		t.Fatalf("web port = %v", web)
	}
	if web["traefik.http.routers.shop-abc.tls.certresolver"] != "letsencrypt" {
		t.Fatalf("web TLS = %v", web)
	}
	if _, ok := web["traefik.http.middlewares.shop-abc-redirect.redirectscheme.scheme"]; !ok {
		t.Fatalf("web force-https redirect missing: %v", web)
	}
	if _, ok := web["traefik.http.middlewares.shop-abc-to-non-www.redirectregex.regex"]; !ok {
		t.Fatalf("web www redirect missing: %v", web)
	}
	api := labelsOf(t, out, "api")
	if api["traefik.http.routers.shop-abc-api.rule"] != "Host(`api.shop.example.com`)" {
		t.Fatalf("api rule = %v\n%s", api, out)
	}
	if api["traefik.http.services.shop-abc-api.loadbalancer.server.port"] != "8080" {
		t.Fatalf("api port = %v", api)
	}
	if _, ok := api["traefik.http.middlewares.shop-abc-api-redirect.redirectscheme.scheme"]; ok {
		t.Fatalf("api force_https=false must not redirect: %v", api)
	}
	if api["traefik.http.middlewares.shop-abc-api-noindex.headers.customresponseheaders.X-Robots-Tag"] == "" {
		t.Fatalf("api noindex missing: %v", api)
	}
	if db := labelsOf(t, out, "db"); len(db) != 0 {
		t.Fatalf("db must have no proxy labels: %v", db)
	}
	// Only routed units join the shared proxy network; all join env net.
	for unit, wantShared := range map[string]bool{"web": true, "api": true, "db": false} {
		nets := networksOf(t, out, unit)
		if nets["dockfin"] != wantShared || !nets["dockfin-env-test"] {
			t.Fatalf("%s networks = %v, want shared=%v + env", unit, nets, wantShared)
		}
	}
	// Distinct per-unit magic values.
	if env["SERVICE_URL_WEB"] != "https://shop.example.com" ||
		env["SERVICE_URL_API"] != "https://api.shop.example.com" ||
		env["SERVICE_FQDN_WEB"] != "shop.example.com" ||
		env["SERVICE_FQDN_API"] != "api.shop.example.com" {
		t.Fatalf("magic env = %v", env)
	}
	if !strings.Contains(out, "API_URL=https://api.shop.example.com") {
		t.Fatalf("cross-unit SERVICE_URL_API not expanded per-unit:\n%s", out)
	}
	if !ComposeHasUnitRoutes(out, []UnitRoute{
		{Unit: "web", Hosts: []string{"shop.example.com"}, Port: "3000"},
		{Unit: "api", Hosts: []string{"api.shop.example.com"}, Port: "8080"},
	}, "traefik") {
		t.Fatal("ComposeHasUnitRoutes false on freshly prepared compose")
	}
}

func TestPrepareComposeMultiUnitCaddy(t *testing.T) {
	raw := `
services:
  frontend:
    image: nginx
    expose: ["3000"]
  backend:
    image: myapi
    expose: ["8080"]
`
	out, _, err := PrepareCompose(raw, PrepareOpts{
		RouterName: "app-abc", Network: "dockfin", ProxyType: "caddy",
		FQDN: "create.example.com",
		Routes: []UnitRoute{
			{Unit: "frontend", Hosts: []string{"create.example.com"}, Port: "3000", ForceHTTPS: true},
			{Unit: "backend", Hosts: []string{"create-api.example.com"}, Port: "8080", NoIndex: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	fe := labelsOf(t, out, "frontend")
	if fe["caddy"] != "create.example.com" || fe["caddy.reverse_proxy"] != "{{upstreams 3000}}" {
		t.Fatalf("frontend caddy labels = %v\n%s", fe, out)
	}
	be := labelsOf(t, out, "backend")
	if be["caddy"] != "create-api.example.com" || be["caddy.reverse_proxy"] != "{{upstreams 8080}}" {
		t.Fatalf("backend caddy labels = %v", be)
	}
	if be["caddy.header.X-Robots-Tag"] != "noindex" {
		t.Fatalf("backend noindex = %v", be)
	}
	if strings.Contains(out, "traefik.enable") {
		t.Fatalf("caddy prepare must not emit traefik labels:\n%s", out)
	}
}

func TestPrepareComposeRouteUnknownUnitDroppedNotAliased(t *testing.T) {
	raw := "services:\n  web:\n    image: nginx\n    expose: [\"3000\"]\n"
	out, _, err := PrepareCompose(raw, PrepareOpts{
		RouterName: "app", FQDN: "web.example.com",
		Routes: []UnitRoute{
			{Unit: "web", Hosts: []string{"web.example.com"}, Port: "3000"},
			{Unit: "ghost", Hosts: []string{"api.example.com"}, Port: "8080"},
			{Unit: "web", Hosts: []string{"web.example.com"}, Port: "9999"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "api.example.com") {
		t.Fatalf("unknown-unit host must not alias onto web:\n%s", out)
	}
	web := labelsOf(t, out, "web")
	if web["traefik.http.services.app.loadbalancer.server.port"] != "3000" {
		t.Fatalf("duplicate host route must not steal the router: %v", web)
	}
}

func TestServiceDomainRoutesUsesAllPublishedRows(t *testing.T) {
	now := time.Now()
	port3000, port8080 := 3000, 8080
	rows := []store.ServiceDomain{
		{UnitName: "web", Host: "shop.example.com", InternalPort: &port3000, ForceHTTPS: true, CreatedAt: now},
		{UnitName: "api", Host: "api.shop.example.com", InternalPort: &port8080, NoIndex: true, CreatedAt: now.Add(time.Minute)},
		{UnitName: "web", Host: "www.shop.example.com", InternalPort: &port3000, ForceHTTPS: true, CreatedAt: now.Add(2 * time.Minute)},
		// Magic host on a different unit still publishes; magic on web
		// (which has custom hosts) does not.
		{UnitName: "admin", Host: "admin.1.2.3.4.sslip.io", CreatedAt: now.Add(3 * time.Minute)},
		{UnitName: "web", Host: "shop.1.2.3.4.sslip.io", CreatedAt: now.Add(4 * time.Minute)},
	}
	published := PublishedServiceDomains(rows)
	if len(published) != 4 {
		t.Fatalf("published = %#v, want 4 (web magic suppressed only)", published)
	}
	routes := ServiceDomainRoutes(published)
	if len(routes) != 3 {
		t.Fatalf("routes = %#v, want web+api+admin", routes)
	}
	byUnit := map[string]UnitRoute{}
	for _, r := range routes {
		byUnit[r.Unit] = r
	}
	if len(byUnit["web"].Hosts) != 2 || byUnit["web"].Port != "3000" || !byUnit["web"].ForceHTTPS {
		t.Fatalf("web route = %#v", byUnit["web"])
	}
	if byUnit["api"].Port != "8080" || !byUnit["api"].NoIndex {
		t.Fatalf("api route = %#v", byUnit["api"])
	}
	if len(byUnit["admin"].Hosts) != 1 {
		t.Fatalf("admin route = %#v", byUnit["admin"])
	}
}

func TestComposeDomainsBackCompatParse(t *testing.T) {
	domains := ParseComposeDomainsJSON([]byte(`{
		"web": {"domain": "shop.example.com"},
		"api": {"domain": "api.shop.example.com", "port": 8080},
		"admin": "admin.shop.example.com",
		"worker": {"domain": "worker.shop.example.com", "port": "9000", "noindex": true}
	}`))
	if domains["web"].Domain != "shop.example.com" || domains["web"].Port != nil {
		t.Fatalf("legacy entry = %#v", domains["web"])
	}
	if domains["api"].Port == nil || *domains["api"].Port != 8080 {
		t.Fatalf("port entry = %#v", domains["api"])
	}
	if domains["admin"].Domain != "admin.shop.example.com" {
		t.Fatalf("bare-string entry = %#v", domains["admin"])
	}
	if domains["worker"].Port == nil || *domains["worker"].Port != 9000 || !domains["worker"].NoIndex {
		t.Fatalf("string-port entry = %#v", domains["worker"])
	}
	routes := ComposeDomainRoutes(domains, "both", false, true)
	if len(routes) != 4 || routes[0].Unit != "admin" {
		t.Fatalf("routes = %#v (want sorted by unit)", routes)
	}
	for _, r := range routes {
		if r.Unit == "api" && (r.Port != "8080" || !r.ForceHTTPS) {
			t.Fatalf("api route = %#v", r)
		}
	}
}

func TestComposeHasUnitRoutesDetectsStaleSingleRouter(t *testing.T) {
	raw := `
services:
  web:
    image: nginx
    expose: ["3000"]
  api:
    image: myapi
    expose: ["8080"]
`
	// Legacy prepare: both hosts on one router/unit.
	stale, _, err := PrepareCompose(raw, PrepareOpts{
		RouterName: "app", FQDN: "shop.example.com,api.shop.example.com", Port: "3000",
	})
	if err != nil {
		t.Fatal(err)
	}
	routes := []UnitRoute{
		{Unit: "web", Hosts: []string{"shop.example.com"}, Port: "3000"},
		{Unit: "api", Hosts: []string{"api.shop.example.com"}, Port: "8080"},
	}
	if ComposeHasUnitRoutes(stale, routes, "traefik") {
		t.Fatal("stale single-router compose reported as per-unit ready")
	}
	if ComposeHasUnitRoutes(stale, routes, "caddy") {
		t.Fatal("traefik compose reported as caddy ready")
	}
}

// Owner reference shapes (structure only): the four production stacks that
// per-service domains must cover when migrating to Dockfin.
func TestOwnerReferenceShapes(t *testing.T) {
	shapes := []struct {
		name    string
		compose string
		routes  []UnitRoute
		// unit -> expected Host rule hosts + port; units absent here must
		// have no proxy labels and stay off the shared network.
		routed map[string]struct {
			hosts []string
			port  string
		}
		internal []string
	}{
		{
			name: "vocatai backend+ocr+postgres",
			compose: `
services:
  backend:
    image: vocatai-backend
    expose: ["8000"]
    environment: [SERVICE_URL_BACKEND]
  ocr:
    image: vocatai-ocr
    expose: ["5000"]
  postgres:
    image: postgres:16
`,
			routes: []UnitRoute{
				{Unit: "backend", Hosts: []string{"vocatai.foisal.org"}, Port: "8000", ForceHTTPS: true},
				{Unit: "backend", Hosts: []string{"admin.vocatai.cryptodeta.com"}, Port: "8000", ForceHTTPS: true},
			},
			routed: map[string]struct {
				hosts []string
				port  string
			}{
				"backend": {[]string{"vocatai.foisal.org", "admin.vocatai.cryptodeta.com"}, "8000"},
			},
			internal: []string{"ocr", "postgres"},
		},
		{
			name: "local-pc-shop frontend+backend+postgres",
			compose: `
services:
  frontend:
    image: shop-frontend
    expose: ["3000"]
  backend:
    image: shop-backend
    expose: ["8080"]
  postgres:
    image: postgres:16
`,
			routes: []UnitRoute{
				{Unit: "frontend", Hosts: []string{"localpc.shop"}, Port: "3000", ForceHTTPS: true},
			},
			routed: map[string]struct {
				hosts []string
				port  string
			}{
				"frontend": {[]string{"localpc.shop"}, "3000"},
			},
			internal: []string{"backend", "postgres"},
		},
		{
			name: "crypto-token-generator frontend+backend",
			compose: `
services:
  frontend:
    image: token-frontend
    expose: ["3000"]
    environment: [SERVICE_URL_FRONTEND, "API_URL=${SERVICE_URL_BACKEND}"]
  backend:
    image: token-backend
    expose: ["8080"]
    environment: [SERVICE_URL_BACKEND]
`,
			routes: []UnitRoute{
				{Unit: "frontend", Hosts: []string{"create.cryptodeta.com"}, Port: "3000", ForceHTTPS: true},
				{Unit: "backend", Hosts: []string{"create-coin-api.cryptodeta.com"}, Port: "8080", ForceHTTPS: true},
			},
			routed: map[string]struct {
				hosts []string
				port  string
			}{
				"frontend": {[]string{"create.cryptodeta.com"}, "3000"},
				"backend":  {[]string{"create-coin-api.cryptodeta.com"}, "8080"},
			},
		},
		{
			name: "foisal-portfolio web+api+postgres",
			compose: `
services:
  web:
    image: portfolio-web
    expose: ["3000"]
  api:
    image: portfolio-api
    expose: ["8080"]
  postgres:
    image: postgres:16
`,
			routes: []UnitRoute{
				{Unit: "web", Hosts: []string{"foisal.org"}, Port: "3000", ForceHTTPS: true},
				{Unit: "api", Hosts: []string{"api.foisal.org"}, Port: "8080", ForceHTTPS: true},
			},
			routed: map[string]struct {
				hosts []string
				port  string
			}{
				"web": {[]string{"foisal.org"}, "3000"},
				"api": {[]string{"api.foisal.org"}, "8080"},
			},
			internal: []string{"postgres"},
		},
	}
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			out, env, err := PrepareCompose(shape.compose, PrepareOpts{
				RouterName: "stack-abc", Network: "dockfin",
				InternalNetwork: "dockfin-env-test",
				FQDN:            shape.routes[0].Hosts[0],
				Routes:          shape.routes,
			})
			if err != nil {
				t.Fatal(err)
			}
			for unit, want := range shape.routed {
				labels := labelsOf(t, out, unit)
				rule, port := "", ""
				for k, v := range labels {
					if strings.HasPrefix(k, "traefik.http.routers.") && strings.HasSuffix(k, ".rule") &&
						!strings.Contains(k, "-http.") {
						rule = v
					}
					if strings.HasSuffix(k, ".loadbalancer.server.port") {
						port = v
					}
				}
				for _, h := range want.hosts {
					if !strings.Contains(rule, "Host(`"+h+"`)") {
						t.Fatalf("%s rule %q missing host %s\n%s", unit, rule, h, out)
					}
				}
				if port != want.port {
					t.Fatalf("%s port = %q, want %s (labels %v)", unit, port, want.port, labels)
				}
				if !networksOf(t, out, unit)["dockfin"] {
					t.Fatalf("%s must join shared proxy network", unit)
				}
				// Distinct per-unit magic URL.
				key := "SERVICE_URL_" + unitMagicSuffix(unit)
				if !strings.Contains(env[key], want.hosts[0]) {
					t.Fatalf("%s = %q, want host %s", key, env[key], want.hosts[0])
				}
			}
			for _, unit := range shape.internal {
				if labels := labelsOf(t, out, unit); len(labels) != 0 {
					t.Fatalf("internal %s must have no proxy labels: %v", unit, labels)
				}
				if networksOf(t, out, unit)["dockfin"] {
					t.Fatalf("internal %s must stay off shared proxy network", unit)
				}
			}
			if !ComposeHasUnitRoutes(out, shape.routes, "traefik") {
				t.Fatalf("prepared compose not recognised as per-unit routed:\n%s", out)
			}
		})
	}
}
