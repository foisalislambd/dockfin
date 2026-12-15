package proxy

import (
	"strings"
	"testing"
)

func TestTraefikComposeLabelsNoInjectionFallback(t *testing.T) {
	// Used to emit the raw host into a Host(`...`) rule when the safe rule
	// builder rejected it.
	if got := TraefikComposeLabels("app", "a`)||Host(`evil.example.com", "80", "dockfin"); got != nil {
		t.Fatalf("injection host produced labels: %#v", got)
	}
	if got := TraefikComposeLabels("app", "app.example.com", "99999", "dockfin"); got != nil {
		t.Fatalf("bad port produced labels: %#v", got)
	}
	if got := TraefikComposeLabels("!!!", "app.example.com", "80", "dockfin"); got != nil {
		t.Fatalf("empty router produced labels: %#v", got)
	}
}

func TestTraefikLabelsBadPortAndAuth(t *testing.T) {
	if TraefikLabelsHTTPS("app", "app.example.com", "0", false) != nil {
		t.Fatal("port 0 accepted")
	}
	if TraefikLabelsHTTPS("app", "app.example.com", "80x", false) != nil {
		t.Fatal("port 80x accepted")
	}
	if TraefikBasicAuthLabels("app", "user:hash\ntraefik.enable=true") != nil {
		t.Fatal("newline in basic auth users accepted")
	}
	if TraefikBasicAuthLabels("app", "nohash") != nil {
		t.Fatal("user without hash accepted")
	}
	if TraefikBasicAuthLabels("app", "a:h1,b:h2") == nil {
		t.Fatal("two valid users rejected")
	}
}

func TestParseCustomLabelsDropsRoutingKeys(t *testing.T) {
	got := ParseCustomLabels(strings.Join([]string{
		"traefik.http.routers.victim.rule=Host(`victim.example.com`)",
		"traefik.http.routers.app.middlewares=",
		"traefik.http.middlewares.app-basicauth.basicauth.users=attacker:x",
		"caddy=victim.example.com",
		"caddy.reverse_proxy={{upstreams 80}}",
		"com.example.team=blue",
		"traefik.enable=true",
	}, "\n"))
	joined := strings.Join(got, "\n")
	if strings.Contains(joined, "victim") || strings.Contains(joined, "attacker") ||
		strings.Contains(joined, "middlewares=") {
		t.Fatalf("routing labels survived: %s", joined)
	}
	if !strings.Contains(joined, "com.example.team=blue") || !strings.Contains(joined, "traefik.enable=true") {
		t.Fatalf("benign labels dropped: %s", joined)
	}
}

func TestCaddyLabelsMultiDomainAndStrictHost(t *testing.T) {
	labels := CaddyLabels("app", "a.example.com,b.example.com", "8080", false)
	joined := strings.Join(labels, "\n")
	if !strings.Contains(joined, "caddy_0=http://a.example.com") ||
		!strings.Contains(joined, "caddy_1=http://b.example.com") {
		t.Fatalf("multi-domain caddy labels: %s", joined)
	}
	for _, bad := range []string{"a..b.com", "-bad-.com", ".example.com", "exa mple.com", "a.*.example.com"} {
		if CaddyLabels("app", bad, "80", false) != nil {
			t.Fatalf("bad host %q accepted", bad)
		}
	}
	if CaddyLabels("app", "example.com", "99999", false) != nil {
		t.Fatal("port 99999 accepted (breaks whole Caddy config)")
	}
	if CaddyLabels("app", "example.com", "0", false) != nil {
		t.Fatal("port 0 accepted")
	}
}

func TestNormalizeDomainEntryPortAndWildcard(t *testing.T) {
	if got := NormalizeDomainEntry("example.com:99999"); got != "" {
		t.Fatalf("port 99999 kept: %q", got)
	}
	if got := NormalizeDomainEntry("example.com:0"); got != "" {
		t.Fatalf("port 0 kept: %q", got)
	}
	if got := NormalizeDomainEntry("*.example.com"); got != "https://*.example.com" {
		t.Fatalf("wildcard dropped: %q", got)
	}
	if WantAutoHTTPS("*.example.com") {
		t.Fatal("wildcard must not use HTTP challenge")
	}
	if got := NormalizeDomainEntry(`example.com/a\b`); got != "" {
		t.Fatalf("backslash path kept: %q", got)
	}
}

func TestGenerateFQDNWildcardValidation(t *testing.T) {
	id := [16]byte{1}
	_ = id
	if host := WildcardHost("https://*.apps.example.com:8080"); host != "apps.example.com" {
		t.Fatalf("wildcard host with port: %q", host)
	}
	if host := WildcardHost("not a host!"); host != "" {
		t.Fatalf("invalid wildcard accepted: %q", host)
	}
}

func TestFQDNUsesUnusableMagicIPLoopbackRange(t *testing.T) {
	if !FQDNUsesUnusableMagicIP("app.127.0.0.2.sslip.io") {
		t.Fatal("127.0.0.2 sslip not flagged")
	}
	if FQDNUsesUnusableMagicIP("app.128.0.0.2.sslip.io") {
		t.Fatal("public IP flagged")
	}
}

func TestMaintenanceNginxDollarAndRouterCollision(t *testing.T) {
	cfg, err := BuildMaintenanceConfig([]MaintenanceHost{
		{ID: "x", Host: "a-b.example.com", Message: "ip is $remote_addr\nback soon"},
		{ID: "x", Host: "a.b-example.com", Message: "other"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cfg.NginxConf, "$remote_addr") {
		t.Fatalf("nginx variable expansion in maintenance page:\n%s", cfg.NginxConf)
	}
	if strings.Count(cfg.TraefikYAML, "dockfin-maint-") != 2 {
		t.Fatalf("router name collision dropped a host:\n%s", cfg.TraefikYAML)
	}
	if !strings.Contains(cfg.NginxConf, "a-b.example.com") || !strings.Contains(cfg.NginxConf, "a.b-example.com") {
		t.Fatalf("nginx hosts missing:\n%s", cfg.NginxConf)
	}
}

func TestCatchallDollarEscapedAndSpaceRejected(t *testing.T) {
	raw, err := BuildCatchallYAML(CatchallConfig{Enabled: true, URL: "https://example.com/?next=$1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, "$$1") {
		t.Fatalf("replacement $ not escaped:\n%s", raw)
	}
	if _, err := BuildCatchallYAML(CatchallConfig{Enabled: true, URL: "https://example.com/a b"}); err == nil {
		t.Fatal("space in catch-all URL accepted")
	}
	if _, err := BuildCatchallYAML(CatchallConfig{Enabled: true, URL: "https://user:pass@example.com"}); err == nil {
		t.Fatal("userinfo in catch-all URL accepted")
	}
}

func TestValidImageRefAndEmail(t *testing.T) {
	for _, bad := range []string{"--privileged", "-v=/:/host", "traefik:v3.6;id", "a b", "a//b", ""} {
		if validImageRef(bad) {
			t.Fatalf("image %q accepted", bad)
		}
	}
	for _, ok := range []string{"traefik:v3.6", "ghcr.io/acme/app:latest", "localhost:5000/app"} {
		if !validImageRef(ok) {
			t.Fatalf("image %q rejected", ok)
		}
	}
	if validACMEEmail("ops@example.com\ninjected: x") || validACMEEmail("not-an-email") {
		t.Fatal("bad ACME email accepted")
	}
	if !validACMEEmail("ops@example.com") {
		t.Fatal("good ACME email rejected")
	}
}

func TestCollectLinksSkipsWildcardAndJunk(t *testing.T) {
	links := CollectLinks("*.example.com,real.example.com", "SERVICE_URL_X=http://exa mple.com")
	for _, l := range links {
		if strings.Contains(l.URL, "*") || strings.Contains(l.URL, " ") {
			t.Fatalf("junk link %+v", l)
		}
	}
}

func TestParseDNSResolversHostPort(t *testing.T) {
	got := ParseDNSResolvers("1.1.1.1:53, [2606:4700:4700::1111]")
	if len(got) != 2 || got[0] != "1.1.1.1" {
		t.Fatalf("%#v", got)
	}
}
