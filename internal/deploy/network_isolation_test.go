package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

var (
	testEnvID  = uuid.MustParse("11111111-2222-3333-4444-555555555555")
	testEnvNet = "dockfin-env-11111111-2222-3333-4444-555555555555"
)

func netTestApp() *store.Application {
	return &store.Application{
		ID:                   uuid.MustParse("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"),
		EnvironmentID:        testEnvID,
		Name:                 "web",
		FQDN:                 "web.example.com",
		PortsExposes:         "80",
		CustomNetworkAliases: "web-alias, api",
	}
}

func netTestReq(app *store.Application) Request {
	return Request{
		App:         app,
		Server:      &store.Server{ProxyType: "traefik"},
		Destination: &store.Destination{Network: "dockfin", Kind: "docker"},
	}
}

func TestAppEnvironmentNetwork(t *testing.T) {
	if got := appEnvironmentNetwork(nil); got != "" {
		t.Fatalf("nil app: %q", got)
	}
	if got := appEnvironmentNetwork(&store.Application{}); got != "" {
		t.Fatalf("nil environment id must not invent a network: %q", got)
	}
	if got := appEnvironmentNetwork(netTestApp()); got != testEnvNet {
		t.Fatalf("env network: %q want %q", got, testEnvNet)
	}
}

func TestPrimaryRunNetworkPrefersEnvironment(t *testing.T) {
	if got := primaryRunNetwork(netTestReq(netTestApp())); got != testEnvNet {
		t.Fatalf("primary network: %q want env network", got)
	}
	legacy := netTestApp()
	legacy.EnvironmentID = uuid.Nil
	if got := primaryRunNetwork(netTestReq(legacy)); got != "dockfin" {
		t.Fatalf("legacy primary network: %q want shared", got)
	}
}

func TestDockerRunBaseArgsOnEnvironmentNetworkWithAliases(t *testing.T) {
	p := &Pipeline{}
	args, _, err := p.dockerRunBaseArgs(context.Background(), nil, netTestReq(netTestApp()))
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--network "+testEnvNet) {
		t.Fatalf("container must be created on env network: %s", joined)
	}
	for i, a := range args {
		if a == "--network" && i+1 < len(args) && args[i+1] == "dockfin" {
			t.Fatalf("container must not be created on shared network: %s", joined)
		}
	}
	if !strings.Contains(joined, "--network-alias web-alias") || !strings.Contains(joined, "--network-alias api") {
		t.Fatalf("aliases must ride the primary (env) network: %s", joined)
	}
}

func TestAppExposedViaProxy(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Request)
		want   bool
	}{
		{"fqdn traefik", func(r *Request) {}, true},
		{"fqdn caddy", func(r *Request) { r.Server.ProxyType = "caddy" }, true},
		{"fqdn proxy none", func(r *Request) { r.Server.ProxyType = "none" }, false},
		{"no fqdn", func(r *Request) { r.App.FQDN = "" }, false},
		{"preview with fqdn", func(r *Request) { r.PullRequestID = 3; r.PreviewFQDN = "pr-3.example.com" }, true},
		{"preview without fqdn", func(r *Request) { r.PullRequestID = 3; r.PreviewFQDN = "" }, false},
		{"no server fqdn set", func(r *Request) { r.Server = nil }, true},
	}
	for _, tc := range cases {
		req := netTestReq(netTestApp())
		tc.mutate(&req)
		if got := appExposedViaProxy(req); got != tc.want {
			t.Errorf("%s: exposed=%v want %v", tc.name, got, tc.want)
		}
	}
}

func TestSharedNetworkConnectArgs(t *testing.T) {
	req := netTestReq(netTestApp())
	got := strings.Join(sharedNetworkConnectArgs(req, "dockfin-web"), " ")
	if got != "docker network connect dockfin dockfin-web" {
		t.Fatalf("exposed connect args: %q", got)
	}

	notExposed := netTestApp()
	notExposed.FQDN = ""
	if args := sharedNetworkConnectArgs(netTestReq(notExposed), "dockfin-web"); args != nil {
		t.Fatalf("non-exposed app must stay env-only, got %v", args)
	}

	legacy := netTestApp()
	legacy.EnvironmentID = uuid.Nil
	if args := sharedNetworkConnectArgs(netTestReq(legacy), "dockfin-web"); args != nil {
		t.Fatalf("no env network = created on shared already, got %v", args)
	}

	sameNet := netTestReq(netTestApp())
	sameNet.Destination.Network = testEnvNet
	if args := sharedNetworkConnectArgs(sameNet, "dockfin-web"); args != nil {
		t.Fatalf("shared == env needs no connect, got %v", args)
	}
}

func TestSwarmNetworkArgs(t *testing.T) {
	req := netTestReq(netTestApp())
	req.Destination.Kind = "swarm"
	got := strings.Join(swarmNetworkArgs(req), " ")
	want := "--network name=" + testEnvNet + ",alias=web-alias,alias=api --network dockfin"
	if got != want {
		t.Fatalf("swarm exposed args:\n got %q\nwant %q", got, want)
	}

	notExposed := netTestApp()
	notExposed.FQDN = ""
	notExposed.CustomNetworkAliases = ""
	req2 := netTestReq(notExposed)
	req2.Destination.Kind = "swarm"
	if got := strings.Join(swarmNetworkArgs(req2), " "); got != "--network "+testEnvNet {
		t.Fatalf("swarm non-exposed must be env overlay only: %q", got)
	}

	legacy := netTestApp()
	legacy.EnvironmentID = uuid.Nil
	if got := strings.Join(swarmNetworkArgs(netTestReq(legacy)), " "); got != "--network dockfin" {
		t.Fatalf("swarm legacy fallback: %q", got)
	}
}

func TestWithTraefikDockerNetworkStripsTenantValue(t *testing.T) {
	args := []string{"-l", "traefik.enable=true", "-l", "traefik.docker.network=dockfin-env-99999999-8888-7777-6666-555555555555"}
	got := strings.Join(withTraefikDockerNetwork(args, "dockfin"), " ")
	if strings.Contains(got, "99999999") {
		t.Fatalf("tenant traefik.docker.network must be stripped: %s", got)
	}
	if !strings.Contains(got, "-l traefik.docker.network=dockfin") {
		t.Fatalf("shared network label missing: %s", got)
	}
}

func TestProxyLabelArgsReqTraefikNetworkIsShared(t *testing.T) {
	p := &Pipeline{}
	app := netTestApp()
	app.CustomLabels = "traefik.docker.network=" + testEnvNet
	args, err := p.proxyLabelArgsReqE(netTestReq(app))
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "traefik.docker.network=dockfin") {
		t.Fatalf("traefik must route via shared network: %s", joined)
	}
	if strings.Contains(joined, "traefik.docker.network="+testEnvNet) {
		t.Fatalf("tenant/env traefik network label must not survive: %s", joined)
	}

	caddyReq := netTestReq(netTestApp())
	caddyReq.Server.ProxyType = "caddy"
	args, err = p.proxyLabelArgsReqE(caddyReq)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(args, " "), "traefik.docker.network") {
		t.Fatalf("caddy labels must not carry traefik network: %v", args)
	}
}
