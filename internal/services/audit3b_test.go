package services

import (
	"strings"
	"testing"
)

// A tenant compose fixing a network name to the panel stack's project
// network (dockfin_default: panel + postgres + updater) or another
// app's compose project network must have the fixed name stripped, so
// the network becomes project-local instead of joining the victim.
func TestPrepareComposeStripsPanelAndStackProjectNetworks(t *testing.T) {
	for _, fixed := range []string{"dockfin_default", "dockfin-abcdef12_default", "dockfin-build-net", "dockfin-updater"} {
		raw := "services:\n  web:\n    image: nginx\n    networks: [sneaky]\nnetworks:\n  sneaky:\n    name: " + fixed + "\n"
		out, _, err := PrepareCompose(raw, PrepareOpts{
			BaseURL: "http://app.example.com", FQDN: "app.example.com",
			Network: "dockfin", InternalNetwork: testEnvNet, RouterName: "app-12345678",
		})
		if err != nil {
			t.Fatalf("%s: %v", fixed, err)
		}
		if strings.Contains(out, "name: "+fixed) {
			t.Errorf("fixed network name %q survived prepare:\n%s", fixed, out)
		}
	}
}

// Multi-host Caddy routes use indexed label groups; basic auth and
// noindex must be replicated into every group or caddy-docker-proxy
// drops them and the route serves unauthenticated.
func TestCaddyMultiHostDirectivesInEveryGroup(t *testing.T) {
	raw := "services:\n  web:\n    image: nginx\n    environment:\n      - SERVICE_URL_WEB\n"
	out, _, err := PrepareCompose(raw, PrepareOpts{
		BaseURL: "https://a.example.com", FQDN: "a.example.com,b.example.com",
		Network: "dockfin", InternalNetwork: testEnvNet, RouterName: "app-12345678",
		ProxyType: "caddy", BasicAuthUsers: "alice:$2y$05$abcdefghijklmnopqrstuu",
		NoIndex: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"caddy_0.basicauth", "caddy_1.basicauth",
		"caddy_0.header.X-Robots-Tag", "caddy_1.header.X-Robots-Tag"} {
		if !strings.Contains(out, want) {
			t.Errorf("prepared compose missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "caddy.basicauth") {
		t.Errorf("orphaned bare caddy.basicauth label present:\n%s", out)
	}
}

// TCP router entrypoints labels are preserved for templates like
// mosquitto but the router name must be scoped to this resource:
// Traefik router names are global, so "mqtt" would collide across
// tenants and let one tenant rewrite another's router.
func TestTCPEntrypointsLabelScoped(t *testing.T) {
	raw := "services:\n  mqtt:\n    image: eclipse-mosquitto\n    labels:\n      - traefik.tcp.routers.mqtt.entrypoints=mqtt\n"
	out, _, err := PrepareCompose(raw, PrepareOpts{
		BaseURL: "http://mqtt.example.com", FQDN: "mqtt.example.com",
		Network: "dockfin", InternalNetwork: testEnvNet, RouterName: "mqtt-12345678",
		ProxyService: "mqtt",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "traefik.tcp.routers.mqtt-12345678-mqtt.entrypoints") {
		t.Errorf("tcp router name not scoped:\n%s", out)
	}
	if strings.Contains(out, "traefik.tcp.routers.mqtt.entrypoints") {
		t.Errorf("unscoped tcp router name survived:\n%s", out)
	}
}

func TestExtraLabelAllowedMiddlewareScope(t *testing.T) {
	router := "app-12345678"
	if extraLabelAllowed("traefik.http.middlewares.victim-87654321-basicauth.basicauth.users", router) {
		t.Error("defining another tenant's middleware must be rejected")
	}
	if extraLabelAllowed("traefik.http.middlewares."+router+"-basicauth.basicauth.users", router) {
		t.Error("redefining the generated basicauth middleware must be rejected")
	}
	if !extraLabelAllowed("traefik.http.middlewares."+router+"-headers.headers.customrequestheaders.X-Test", router) {
		t.Error("own scoped middleware definition should be allowed")
	}
	if extraLabelAllowed("traefik.tcp.routers.mqtt.entrypoints", router) {
		t.Error("unscoped tcp router entrypoints via extra labels must be rejected")
	}
}

func TestCheckPreviewComposeSafety(t *testing.T) {
	bad := []string{
		"services:\n  web:\n    image: nginx\n    privileged: true\n",
		"services:\n  web:\n    image: nginx\n    cap_add: [SYS_ADMIN]\n",
		"services:\n  web:\n    image: nginx\n    network_mode: host\n",
		"services:\n  web:\n    image: nginx\n    volumes:\n      - /var/run/docker.sock:/var/run/docker.sock\n",
		"services:\n  web:\n    image: nginx\n    volumes:\n      - type: bind\n        source: /etc\n        target: /host-etc\n",
		"services:\n  web:\n    image: nginx\n    devices: [/dev/kvm]\n",
	}
	for _, raw := range bad {
		if err := CheckPreviewComposeSafety(raw); err == nil {
			t.Errorf("dangerous preview compose accepted:\n%s", raw)
		}
	}
	good := "services:\n  web:\n    image: nginx\n    volumes:\n      - data:/data\n      - ./site:/usr/share/nginx/html:ro\nvolumes:\n  data:\n"
	if err := CheckPreviewComposeSafety(good); err != nil {
		t.Errorf("safe preview compose rejected: %v", err)
	}
}

// Mixed magic + custom hosts on one unit must split into two routers
// so the custom host keeps Let's Encrypt.
func TestMixedMagicCustomHostsSplitRoutes(t *testing.T) {
	raw := "services:\n  web:\n    image: nginx\n    environment:\n      - SERVICE_URL_WEB\n"
	out, _, err := PrepareCompose(raw, PrepareOpts{
		BaseURL: "https://app.example.com", FQDN: "app.example.com",
		Network: "dockfin", InternalNetwork: testEnvNet, RouterName: "app-12345678",
		Routes: []UnitRoute{{Unit: "web", Hosts: []string{"app.example.com", "web.203.0.113.10.sslip.io"}, Port: "80"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "certresolver") {
		t.Errorf("custom host lost its cert resolver in mixed route:\n%s", out)
	}
	if strings.Count(out, "traefik.http.routers.") < 2 {
		t.Errorf("expected two routers for mixed hosts:\n%s", out)
	}
}

func TestDockerfileFinalStagePortAndArgs(t *testing.T) {
	df := "FROM node:22 AS build\nEXPOSE 5173\nRUN npm run build\nFROM nginx:alpine\nEXPOSE 8080\n"
	if got := PortFromDockerfile(df); got != 8080 {
		t.Errorf("PortFromDockerfile = %d, want final-stage 8080", got)
	}
	out := InjectDockerfileBuildArgs(df, []string{"NEXT_PUBLIC_API"})
	if strings.Count(out, "ARG NEXT_PUBLIC_API") != 2 {
		t.Errorf("ARG must be injected into every stage:\n%s", out)
	}
	df2 := "ARG TOKEN\nFROM alpine\nARG TOKEN\nFROM alpine\n"
	out = InjectDockerfileBuildArgs(df2, []string{"TOKEN"})
	if strings.Count(out, "ARG TOKEN") != 3 {
		t.Errorf("global ARG must be redeclared in stages lacking it:\n%s", out)
	}
}

func TestComposeEnvRefBuildtimeOnlyFromBuildArgs(t *testing.T) {
	raw := "services:\n  web:\n    build:\n      context: .\n      args:\n        - NEXT_PUBLIC_API=${NEXT_PUBLIC_API}\n    environment:\n      - DATABASE_URL=${DATABASE_URL}\n"
	refs := ComposeEnvForUI(raw)
	if !refs["NEXT_PUBLIC_API"].Buildtime {
		t.Error("build.args ref must be buildtime")
	}
	if refs["DATABASE_URL"].Buildtime {
		t.Error("runtime environment ref must not be buildtime")
	}
}
