package proxy

import (
	"fmt"
	"os"
	"strings"

	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/dockfin/dockfin/internal/storagemount"
	"golang.org/x/crypto/ssh"
)

const TraefikContainer = "dockfin-proxy"

func StartTraefik(client *ssh.Client, image, network, acmeEmail string) error {
	if network == "" {
		network = "dockfin"
	}
	if image == "" {
		// Docker Engine 29+ requires Traefik ≥ v3.6 (API negotiation).
		image = "traefik:v3.6"
	}
	if acmeEmail == "" {
		acmeEmail = "admin@sslip.io"
	}
	if !validImageRef(image) {
		return fmt.Errorf("invalid traefik image %q", image)
	}
	if !ValidDestinationNetwork(network) {
		return fmt.Errorf("invalid docker network %q", network)
	}
	if !validACMEEmail(acmeEmail) {
		return fmt.Errorf("invalid ACME email %q", acmeEmail)
	}
	if err := sshx.EnsureNetwork(client, network); err != nil {
		return err
	}
	if _, errOut, err := sshx.Run(client, "mkdir -p /data/dockfin/proxy/traefik/letsencrypt /data/dockfin/proxy/traefik/dynamic && touch /data/dockfin/proxy/traefik/letsencrypt/acme.json /data/dockfin/proxy/traefik/letsencrypt/acme-ip.json && chmod 600 /data/dockfin/proxy/traefik/letsencrypt/acme.json /data/dockfin/proxy/traefik/letsencrypt/acme-ip.json"); err != nil {
		return fmt.Errorf("prepare traefik dirs: %v %s", err, strings.TrimSpace(errOut))
	}
	if SwarmManager(client) {
		compose, err := TraefikStackCompose(image, network, acmeEmail)
		if err != nil {
			return err
		}
		return deploySwarmStack(client, compose)
	}
	accessLog := trafficAnalyticsEnabled(client)
	if accessLog {
		if err := prepareAccessLog(client); err != nil {
			return err
		}
	}
	// Pull first: removing the running proxy before the new image is known
	// to exist turns a bad tag into downtime for every site on the server.
	if _, errOut, err := sshx.RunArgs(client, "docker", "pull", image); err != nil {
		return fmt.Errorf("pull traefik image: %v %s", err, strings.TrimSpace(errOut))
	}
	_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", TraefikContainer)

	args := []string{
		"docker", "run", "-d",
		"--name", TraefikContainer,
		"--restart", "unless-stopped",
		"--network", network,
		"-p", "80:80",
		"-p", "443:443",
		"-v", "/var/run/docker.sock:/var/run/docker.sock:ro",
		"-v", "/data/dockfin/proxy/traefik/letsencrypt:/letsencrypt",
		"-v", "/data/dockfin/proxy/traefik/dynamic:/dynamic",
	}
	if accessLog {
		args = append(args, "-v", "/data/dockfin/proxy/traefik/access.log:/traefik/access.log")
	}
	args = append(args,
		image,
		"--providers.docker=true",
		"--providers.docker.exposedbydefault=false",
		"--providers.docker.network="+network,
		"--providers.file.directory=/dynamic",
		"--providers.file.watch=true",
		"--entrypoints.http.address=:80",
		"--entrypoints.https.address=:443",
		"--certificatesresolvers.letsencrypt.acme.httpchallenge=true",
		"--certificatesresolvers.letsencrypt.acme.httpchallenge.entrypoint=http",
		"--certificatesresolvers.letsencrypt.acme.email="+acmeEmail,
		"--certificatesresolvers.letsencrypt.acme.storage=/letsencrypt/acme.json",
		// IP-address certificates (panel HTTPS https://<ip>/): Let's
		// Encrypt only issues them under the shortlived profile (~160h,
		// auto-renewed by Traefik). Separate storage so the short-lived
		// cert never mixes with classic domain certificates.
		"--certificatesresolvers.letsencrypt-ip.acme.httpchallenge=true",
		"--certificatesresolvers.letsencrypt-ip.acme.httpchallenge.entrypoint=http",
		"--certificatesresolvers.letsencrypt-ip.acme.email="+acmeEmail,
		"--certificatesresolvers.letsencrypt-ip.acme.storage=/letsencrypt/acme-ip.json",
		"--certificatesresolvers.letsencrypt-ip.acme.profile=shortlived",
		// lego puts the IP in the CSR Common Name by default; Let's
		// Encrypt rejects that (badCSR) — SAN-only CSR required.
		"--certificatesresolvers.letsencrypt-ip.acme.disablecommonname=true",
		"--api.dashboard=false",
	)
	if dir := os.Getenv("DOCKFIN_ACME_DIRECTORY"); dir != "" {
		// Staging/testing override for both resolvers.
		args = append(args,
			"--certificatesresolvers.letsencrypt.acme.caserver="+dir,
			"--certificatesresolvers.letsencrypt-ip.acme.caserver="+dir,
		)
	}
	if accessLog {
		args = append(args,
			"--accesslog=true",
			"--accesslog.filepath=/traefik/access.log",
			"--accesslog.format=json",
			"--accesslog.bufferingsize=100",
		)
	}
	_, errOut, err := sshx.RunArgs(client, args...)
	if err != nil {
		return fmt.Errorf("start traefik: %v %s", err, errOut)
	}
	if st := ProxyStatus(client); st != "running" {
		return fmt.Errorf("traefik container is %s after start (check: docker logs %s)", st, TraefikContainer)
	}
	return nil
}

const accessLogHost = "/data/dockfin/proxy/traefik/access.log"

func trafficAnalyticsEnabled(client *ssh.Client) bool {
	out, _, err := sshx.RunArgs(client, "sed", "-n", "s/^ENABLED=//p", "/data/dockfin/sentinel/traffic.env")
	return err == nil && strings.TrimSpace(out) == "1"
}

func prepareAccessLog(client *ssh.Client) error {
	canonical, kind, err := storagemount.Inspect(client, accessLogHost)
	if err != nil {
		return err
	}
	if err := storagemount.AcceptCanonical(accessLogHost, canonical); err != nil {
		return fmt.Errorf("%s: %w", accessLogHost, err)
	}
	switch kind {
	case "file":
		return nil
	case "missing":
		if _, errOut, err := sshx.RunArgs(client, "mkdir", "-p", "/data/dockfin/proxy/traefik"); err != nil {
			return fmt.Errorf("mkdir proxy dir: %v %s", err, errOut)
		}
		if _, errOut, err := sshx.RunArgs(client, "touch", accessLogHost); err != nil {
			return fmt.Errorf("create access log: %v %s", err, errOut)
		}
		return nil
	default:
		return fmt.Errorf("%s is not a file", accessLogHost)
	}
}

func StopProxy(client *ssh.Client) error {
	_, errOut, err := sshx.RunArgs(client, "docker", "rm", "-f", TraefikContainer)
	if err != nil && !strings.Contains(errOut, "No such container") {
		return fmt.Errorf("stop proxy: %v %s", err, errOut)
	}
	return nil
}

func ProxyStatus(client *ssh.Client) string {
	out, _, err := sshx.RunArgs(client, "docker", "inspect", "-f", "{{.State.Status}}", TraefikContainer)
	if err != nil {
		return "exited"
	}
	s := strings.TrimSpace(out)
	if s == "" {
		return "unknown"
	}
	return s
}

// TraefikLabels builds docker labels for an HTTP service.
func TraefikLabels(appName, fqdn, port string) []string {
	return TraefikLabelsHTTPS(appName, fqdn, port, false)
}

// TraefikLabelsHTTPS builds Traefik labels.
// Custom domains (WantAutoHTTPS) always get TLS + Let's Encrypt. forceHTTPS
// controls the HTTP→HTTPS bounce only. Magic sslip/nip hosts stay HTTP-only.
func TraefikLabelsHTTPS(appName, fqdn, port string, forceHTTPS bool) []string {
	router := sanitize(appName)
	if router == "" || !validProxyPort(port) {
		return nil
	}
	rule := TraefikHostRule(HostsFromDomainList(fqdn))
	if rule == "" {
		if h := HostFromDomainEntry(fqdn); safeTraefikHost(h) {
			rule = fmt.Sprintf("Host(`%s`)", h)
		} else {
			return nil
		}
	}
	labels := []string{
		"traefik.enable=true",
		fmt.Sprintf("traefik.http.services.%s.loadbalancer.server.port=%s", router, port),
	}
	if WantAutoHTTPS(fqdn) {
		labels = append(labels,
			fmt.Sprintf("traefik.http.routers.%s.rule=%s", router, rule),
			fmt.Sprintf("traefik.http.routers.%s.entrypoints=https", router),
			fmt.Sprintf("traefik.http.routers.%s.tls=true", router),
			fmt.Sprintf("traefik.http.routers.%s.tls.certresolver=letsencrypt", router),
			fmt.Sprintf("traefik.http.routers.%s.service=%s", router, router),
			fmt.Sprintf("traefik.http.routers.%s-http.service=%s", router, router),
			fmt.Sprintf("traefik.http.routers.%s-http.rule=%s", router, rule),
			fmt.Sprintf("traefik.http.routers.%s-http.entrypoints=http", router),
		)
		if forceHTTPS {
			labels = append(labels,
				fmt.Sprintf("traefik.http.routers.%s-http.middlewares=%s-redirect", router, router),
				fmt.Sprintf("traefik.http.middlewares.%s-redirect.redirectscheme.scheme=https", router),
				fmt.Sprintf("traefik.http.middlewares.%s-redirect.redirectscheme.permanent=true", router),
			)
		}
	} else {
		labels = append(labels,
			fmt.Sprintf("traefik.http.routers.%s.rule=%s", router, rule),
			fmt.Sprintf("traefik.http.routers.%s.entrypoints=http", router),
			fmt.Sprintf("traefik.http.routers.%s.service=%s", router, router),
		)
	}
	return labels
}

// TraefikBasicAuthLabels adds a basicauth middleware and attaches it to the primary router.
// users is user:hash (bcrypt); `$` in the hash must already be escaped for Docker labels if needed.
func TraefikBasicAuthLabels(appName, users string) []string {
	router := sanitize(appName)
	if users == "" || router == "" || strings.ContainsAny(users, " \t\r\n") {
		return nil
	}
	for _, entry := range strings.Split(users, ",") {
		user, hash, ok := strings.Cut(entry, ":")
		if !ok || user == "" || hash == "" {
			return nil
		}
	}
	mw := router + "-basicauth"
	return []string{
		fmt.Sprintf("traefik.http.middlewares.%s.basicauth.users=%s", mw, users),
		fmt.Sprintf("traefik.http.routers.%s.middlewares=%s", router, mw),
	}
}

// TraefikWWWRedirectLabels builds Coolify-style redirectregex middleware for www ↔ non-www.
// mode must be "www" (bare → www) or "non-www" (www → bare). permanent selects 301 vs 302.
// Callers should skip magic domains.
func TraefikWWWRedirectLabels(appName, mode string, permanent bool) []string {
	router := sanitize(appName)
	mode = strings.ToLower(strings.TrimSpace(mode))
	if router == "" || (mode != "www" && mode != "non-www") {
		return nil
	}
	var mw, regex, replacement string
	if mode == "www" {
		mw = router + "-to-www"
		regex = `^(http|https)://(?:www\.)?(.+)`
		replacement = `${1}://www.${2}`
	} else {
		mw = router + "-to-non-www"
		regex = `^(http|https)://www\.(.+)`
		replacement = `${1}://${2}`
	}
	flag := "false"
	if permanent {
		flag = "true"
	}
	return []string{
		fmt.Sprintf("traefik.http.middlewares.%s.redirectregex.regex=%s", mw, regex),
		fmt.Sprintf("traefik.http.middlewares.%s.redirectregex.replacement=%s", mw, replacement),
		fmt.Sprintf("traefik.http.middlewares.%s.redirectregex.permanent=%s", mw, flag),
		fmt.Sprintf("traefik.http.routers.%s.middlewares=%s", router, mw),
	}
}

// ParseCustomLabels splits newline or comma-separated key=value label lines.
// Labels that define proxy routing are dropped: a custom label must not be
// able to claim another tenant's hostname, replace the generated router's
// middlewares (removing basic auth), or redefine a middleware another app
// relies on. Non-routing labels (including traefik.enable) pass through.
func ParseCustomLabels(raw string) []string {
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		for _, part := range strings.Split(line, ",") {
			part = strings.TrimSpace(part)
			if part == "" || !strings.Contains(part, "=") {
				continue
			}
			if isReservedProxyLabel(part) {
				continue
			}
			out = append(out, part)
		}
	}
	return out
}

func sanitize(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	// "!!!" must not become a router named "---".
	return strings.Trim(b.String(), "-")
}

// validProxyPort is a TCP port a proxy can actually route to.
func validProxyPort(port string) bool {
	port = strings.TrimSpace(port)
	if port == "" || len(port) > 5 {
		return false
	}
	n := 0
	for _, c := range port {
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + int(c-'0')
	}
	return n >= 1 && n <= 65535
}

func validDockerNetworkName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for i, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '.' || r == '-'
		if !ok || (i == 0 && r != '_' && !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

// validImageRef rejects values docker would parse as flags (--privileged,
// -v=/:/host) or that contain shell/YAML metacharacters.
func validImageRef(image string) bool {
	if image == "" || len(image) > 256 || strings.HasPrefix(image, "-") {
		return false
	}
	for _, r := range image {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == '-' || r == '/' || r == ':' || r == '@'
		if !ok {
			return false
		}
	}
	return !strings.Contains(image, "..") && !strings.Contains(image, "//")
}

func validACMEEmail(email string) bool {
	if email == "" || len(email) > 254 || strings.ContainsAny(email, " \t\r\n'\"<>#") {
		return false
	}
	at := strings.LastIndex(email, "@")
	return at > 0 && strings.Contains(email[at:], ".")
}

func isReservedProxyLabel(label string) bool {
	key, _, _ := strings.Cut(label, "=")
	key = strings.ToLower(strings.TrimSpace(key))
	switch {
	// caddy, caddy.*, and the indexed caddy_0 / caddy_0.reverse_proxy
	// site groups caddy-docker-proxy also honours.
	case key == "caddy" || strings.HasPrefix(key, "caddy.") || strings.HasPrefix(key, "caddy_"):
		return true
	// Ownership labels other subsystems trust for scoping (logs,
	// terminal, prune, compose project lookup): a tenant label must
	// not be able to claim another resource's identity.
	case strings.HasPrefix(key, "dockfin."), strings.HasPrefix(key, "com.docker.compose."),
		strings.HasPrefix(key, "coolify."):
		return true
	case key == "traefik.docker.network":
		return true
	case strings.HasPrefix(key, "traefik.http.routers."):
		return true
	case strings.HasPrefix(key, "traefik.http.services."):
		return true
	case strings.HasPrefix(key, "traefik.http.middlewares."):
		return true
	case strings.HasPrefix(key, "traefik.tcp."), strings.HasPrefix(key, "traefik.udp."):
		return true
	}
	return false
}
