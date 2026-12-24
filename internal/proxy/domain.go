package proxy

import (
	"fmt"
	"net"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

var nonHost = regexp.MustCompile(`[^a-z0-9-]+`)

// MagicDomainBase returns the free DNS base for a server IP.
// provider is "sslip.io" (default) or "nip.io".
// Loopback / unspecified IPs are rejected — browsers would hit the client machine.
func MagicDomainBase(ip, provider string) string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider != "nip.io" {
		provider = "sslip.io"
	}
	if IsUnusableMagicIP(ip) {
		return ""
	}
	hostIP := normalizeIPForMagic(ip)
	if hostIP == "" {
		return ""
	}
	return hostIP + "." + provider
}

// IsUnusableMagicIP reports IPs that must not be used in sslip.io / nip.io domains.
func IsUnusableMagicIP(ip string) bool {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return true
	}
	parsed := net.ParseIP(strings.Trim(ip, "[]"))
	if parsed == nil {
		return true
	}
	return parsed.IsLoopback() || parsed.IsUnspecified() || parsed.IsLinkLocalUnicast() ||
		parsed.IsLinkLocalMulticast() || parsed.IsMulticast()
}

// PreferMagicIP picks a publicly reachable IP for free domains.
// Prefer explicit publicIP; fall back to SSH IP when it is not loopback.
// IPv6 is returned in sslip/nip dashed form (e.g. 2001-db8--1) — do not use
// this value for DNS A-record comparison; use PreferPublicIPv4 instead.
func PreferMagicIP(sshIP, publicIP string) string {
	for _, candidate := range []string{publicIP, sshIP} {
		// Check usability on the raw IP — normalizeIPForMagic turns IPv6 into
		// dashed sslip form which net.ParseIP would reject.
		if IsUnusableMagicIP(candidate) {
			continue
		}
		if n := normalizeIPForMagic(candidate); n != "" {
			return n
		}
	}
	return ""
}

// PreferPublicIPv4 returns a dotted IPv4 suitable for DNS A-record checks.
// Prefers publicIP, then sshIP. Skips loopback/unspecified and any IPv6
// (A lookups cannot match IPv6 or sslip dashed forms).
func PreferPublicIPv4(sshIP, publicIP string) string {
	for _, candidate := range []string{publicIP, sshIP} {
		candidate = strings.TrimSpace(candidate)
		if IsUnusableMagicIP(candidate) {
			continue
		}
		parsed := net.ParseIP(strings.Trim(candidate, "[]"))
		if parsed == nil {
			continue
		}
		if v4 := parsed.To4(); v4 != nil {
			return v4.String()
		}
	}
	return ""
}

// DNSRecordName is the provider "Name" field for an A record (Coolify-style).
// Apex → "@"; subdomain labels before the registrable pair → e.g. "app", "a.b".
// Multi-part public suffixes (co.uk, com.au) are not special-cased.
func DNSRecordName(host string) string {
	host = HostFromDomainEntry(host)
	parts := strings.Split(host, ".")
	var labels []string
	for _, p := range parts {
		if p != "" {
			labels = append(labels, p)
		}
	}
	if len(labels) <= 2 {
		return "@"
	}
	return strings.Join(labels[:len(labels)-2], ".")
}

// FQDNUsesUnusableMagicIP is true when fqdn embeds loopback (e.g. *.127.0.0.1.sslip.io).
func FQDNUsesUnusableMagicIP(fqdn string) bool {
	fqdn = strings.ToLower(strings.TrimSpace(fqdn))
	fqdn = strings.TrimPrefix(strings.TrimPrefix(fqdn, "https://"), "http://")
	if i := strings.IndexByte(fqdn, '/'); i >= 0 {
		fqdn = fqdn[:i]
	}
	if embeddedLoopback(fqdn) ||
		strings.Contains(fqdn, ".127.0.0.1.") ||
		strings.Contains(fqdn, ".0.0.0.0.") ||
		strings.Contains(fqdn, ".localhost.") ||
		strings.Contains(fqdn, ".--1.") || // IPv6 ::1 → --1 in sslip/nip form
		strings.Contains(fqdn, ".0-0-0-0.") {
		return true
	}
	if strings.HasSuffix(fqdn, ".127.0.0.1") || fqdn == "127.0.0.1" ||
		strings.HasSuffix(fqdn, ".0.0.0.0") || fqdn == "0.0.0.0" ||
		fqdn == "localhost" {
		return true
	}
	return false
}

// embeddedLoopback reports an sslip/nip hostname embedding any 127.0.0.0/8
// address (app.127.0.0.2.sslip.io resolves to loopback just like .127.0.0.1.).
func embeddedLoopback(fqdn string) bool {
	parts := strings.Split(fqdn, ".")
	for i := 0; i+3 < len(parts); i++ {
		if parts[i] != "127" {
			continue
		}
		ok := true
		for _, octet := range parts[i+1 : i+4] {
			if octet == "" || len(octet) > 3 {
				ok = false
				break
			}
			for _, c := range octet {
				if c < '0' || c > '9' {
					ok = false
				}
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// WildcardHost extracts the hostname from a wildcard domain setting.
// Accepts "example.com", "http://example.com", "*.example.com".
func WildcardHost(wildcard string) string {
	w := strings.TrimSpace(wildcard)
	w = strings.TrimPrefix(w, "https://")
	w = strings.TrimPrefix(w, "http://")
	w = strings.TrimSuffix(w, "/")
	w = strings.TrimPrefix(w, "*.")
	if i := strings.IndexByte(w, '/'); i >= 0 {
		w = w[:i]
	}
	if i := strings.IndexByte(w, ':'); i >= 0 {
		w = w[:i] // strip :port — a wildcard base is a hostname, not host:port
	}
	w = strings.ToLower(w)
	if !validHostname(w) {
		return ""
	}
	return w
}

// GenerateFQDN builds a Coolify-style free hostname.
// Prefer server wildcard_domain; otherwise {ip}.sslip.io / nip.io.
// Example: myapp-a1b2c3d4.1.2.3.4.sslip.io
func GenerateFQDN(resourceName string, resourceID uuid.UUID, serverIP, wildcardDomain, magicProvider string) string {
	slug := sanitizeSlug(resourceName)
	short := strings.ReplaceAll(resourceID.String(), "-", "")
	if len(short) > 8 {
		short = short[:8]
	}
	prefix := slug
	if prefix != "" {
		prefix = prefix + "-" + short
	} else {
		prefix = short
	}

	if host := WildcardHost(wildcardDomain); host != "" {
		return prefix + "." + host
	}
	base := MagicDomainBase(serverIP, magicProvider)
	if base == "" {
		return ""
	}
	return prefix + "." + base
}

// IsMagicDomainHost reports sslip.io / nip.io free-DNS hostnames (Coolify magic domains).
func IsMagicDomainHost(host string) bool {
	host = HostFromDomainEntry(host)
	return strings.HasSuffix(host, ".sslip.io") || host == "sslip.io" ||
		strings.HasSuffix(host, ".nip.io") || host == "nip.io"
}

// SplitDomainEntries splits a Coolify-style domains field (comma-separated).
func SplitDomainEntries(domains string) []string {
	var out []string
	for _, part := range strings.Split(domains, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		out = append(out, part)
	}
	return out
}

// HostFromDomainEntry extracts the bare hostname from one Coolify domain entry.
// Accepts "example.com", "https://example.com", "https://example.com:8080/path".
func HostFromDomainEntry(entry string) string {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return ""
	}
	lower := strings.ToLower(entry)
	switch {
	case strings.HasPrefix(lower, "https://"):
		entry = entry[len("https://"):]
	case strings.HasPrefix(lower, "http://"):
		entry = entry[len("http://"):]
	}
	if i := strings.IndexByte(entry, '/'); i >= 0 {
		entry = entry[:i]
	}
	if i := strings.IndexByte(entry, ':'); i >= 0 {
		// Strip :port (not IPv6 — Coolify domain entries are hostnames).
		entry = entry[:i]
	}
	return strings.ToLower(strings.TrimSpace(entry))
}

// HostsFromDomainList returns unique bare hostnames from a domains field.
func HostsFromDomainList(domains string) []string {
	seen := map[string]bool{}
	var out []string
	for _, entry := range SplitDomainEntries(domains) {
		h := HostFromDomainEntry(entry)
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}

// PrimaryHost is the first hostname in a domains list (Coolify primary FQDN).
func PrimaryHost(domains string) string {
	hosts := HostsFromDomainList(domains)
	if len(hosts) == 0 {
		return ""
	}
	return hosts[0]
}

// PrimaryPublicURL returns the browser URL for the first domain entry.
func PrimaryPublicURL(domains string) string {
	entries := SplitDomainEntries(domains)
	if len(entries) == 0 {
		return PublicURL("")
	}
	return PublicURL(entries[0])
}

// TraefikHostRule builds Host(`a`) or Host(`a`) || Host(`b`) for multi-domain.
// A wildcard host (*.example.com) becomes HostRegexp: Traefik's Host()
// matcher is exact, so Host(`*.example.com`) would never match a real
// subdomain while Caddy's wildcard site does — the claim system treats
// the wildcard as covering subdomains at any depth, so the rule does too.
func TraefikHostRule(hosts []string) string {
	var parts []string
	for _, h := range hosts {
		h = HostFromDomainEntry(h)
		if !safeTraefikHost(h) {
			continue
		}
		if strings.HasPrefix(h, "*.") {
			suffix := strings.ReplaceAll(h[2:], ".", `\.`)
			parts = append(parts, fmt.Sprintf("HostRegexp(`^.+\\.%s$`)", suffix))
			continue
		}
		parts = append(parts, fmt.Sprintf("Host(`%s`)", h))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " || ")
}

// NormalizeDomainEntry ensures a single domain entry has an explicit scheme.
// Bare custom hosts become https://…; magic/localhost become http://….
// Entries that already include http:// or https:// are left intact (path/port kept).
// Bare host:port and host/path are preserved (e.g. example.com:8080 → https://example.com:8080).
func NormalizeDomainEntry(entry string) string {
	entry = strings.TrimSpace(entry)
	if entry == "" || strings.ContainsAny(entry, " \t\r\n\"'`<>") {
		return ""
	}
	host := HostFromDomainEntry(entry)
	if !validHostname(strings.TrimPrefix(host, "*.")) {
		return ""
	}
	lower := strings.ToLower(entry)
	scheme := "https"
	rest := strings.TrimRight(entry, "/")
	switch {
	case strings.HasPrefix(lower, "https://"):
		rest = strings.TrimRight(entry[len("https://"):], "/")
	case strings.HasPrefix(lower, "http://"):
		scheme = "http"
		rest = strings.TrimRight(entry[len("http://"):], "/")
	case host == "localhost" || host == "127.0.0.1" || IsMagicDomainHost(host):
		scheme = "http"
	}
	if !strings.HasPrefix(strings.ToLower(rest), host) || !validHostSuffix(rest[len(host):]) {
		return ""
	}
	return scheme + "://" + host + rest[len(host):]
}

func safeTraefikHost(host string) bool {
	if host == "" || strings.ContainsAny(host, " \t\r\n\"'`$;|&<>\\") {
		return false
	}
	host = strings.TrimPrefix(host, "*.")
	return validHostname(host)
}

func validHostname(host string) bool {
	if host == "" || len(host) > 253 || strings.Contains(host, "..") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			switch {
			case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			case c == '-' && i > 0 && i < len(label)-1:
			default:
				return false
			}
		}
	}
	return true
}

func validHostSuffix(s string) bool {
	if s == "" {
		return true
	}
	if strings.Contains(s, "..") {
		return false
	}
	if s[0] == ':' {
		i := 1
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == 1 || i-1 > 5 {
			return false
		}
		port := 0
		for _, c := range s[1:i] {
			port = port*10 + int(c-'0')
		}
		if port < 1 || port > 65535 {
			return false
		}
		s = s[i:]
		if s == "" {
			return true
		}
	}
	if s[0] != '/' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	// Backslash, braces, $ and friends have no place in a stored domain path;
	// they are how a path breaks out of proxy config or a redirect template.
	if strings.ContainsAny(s, "\\{}$`^|") {
		return false
	}
	return true
}

// NormalizeDomains applies NormalizeDomainEntry to a comma-separated domains field.
func NormalizeDomains(domains string) string {
	entries := SplitDomainEntries(domains)
	if len(entries) == 0 {
		return ""
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if n := NormalizeDomainEntry(e); n != "" {
			out = append(out, n)
		}
	}
	return strings.Join(out, ",")
}

// WantAutoHTTPS is true when domains should get Traefik TLS + Let's Encrypt
// (user custom hosts). Magic free domains (sslip.io / nip.io) and localhost never
// get auto SSL — Let's Encrypt rate-limits those public suffixes.
//
// All listed hosts must be custom: a mixed list (custom + sslip/nip) returns
// false so Traefik does not request LE certs for magic public suffixes on the
// same router. Replace the magic domain with your custom host instead of mixing.
func WantAutoHTTPS(domains string) bool {
	hosts := HostsFromDomainList(domains)
	if len(hosts) == 0 {
		return false
	}
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSuffix(h, "."))
		if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") ||
			strings.HasPrefix(h, "*.") {
			return false
		}
		// IP literals, single-label and private-use suffixes cannot get
		// a classic Let's Encrypt certificate; asking Traefik for one
		// only produces a permanently failing resolver (and, with
		// force-HTTPS redirect, an unreachable site).
		if net.ParseIP(h) != nil || !strings.Contains(h, ".") {
			return false
		}
		for _, suffix := range []string{".local", ".internal", ".intranet", ".home", ".lan", ".corp", ".invalid", ".test", ".example"} {
			if strings.HasSuffix(h, suffix) {
				return false
			}
		}
		if IsMagicDomainHost(h) {
			return false
		}
	}
	return true
}

// AutoPublicURL returns the browser base URL with automatic HTTPS for custom
// domains (Let's Encrypt via Traefik). Magic domains stay http://.
// Port and path from the first entry are preserved (example.com:8080/app).
func AutoPublicURL(domains string) string {
	entries := SplitDomainEntries(domains)
	if len(entries) == 0 {
		return PublicURL("")
	}
	first := entries[0]
	if !WantAutoHTTPS(domains) {
		return PublicURL(first)
	}
	raw := first
	lower := strings.ToLower(raw)
	rest := raw
	switch {
	case strings.HasPrefix(lower, "https://"):
		rest = raw[len("https://"):]
	case strings.HasPrefix(lower, "http://"):
		rest = raw[len("http://"):]
	}
	return "https://" + strings.TrimRight(rest, "/")
}

// PublicURL returns a browser URL for an FQDN — Coolify-compatible.
// Magic domains (sslip.io / nip.io) and localhost stay http:// (Coolify sslip() is always http;
// https+sslip is discouraged because Let's Encrypt rate-limits those public domains).
// Custom hostnames default to https://.
// Comma-separated lists use the first entry only.
func PublicURL(fqdn string) string {
	fqdn = strings.TrimSpace(fqdn)
	if fqdn == "" {
		return "http://127.0.0.1"
	}
	if i := strings.IndexByte(fqdn, ','); i >= 0 {
		fqdn = strings.TrimSpace(fqdn[:i])
	}
	lower := strings.ToLower(fqdn)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		// Normalize scheme casing; keep path/port as typed after scheme.
		rest := fqdn
		scheme := "http"
		if strings.HasPrefix(lower, "https://") {
			scheme = "https"
			rest = fqdn[len("https://"):]
		} else {
			rest = fqdn[len("http://"):]
		}
		return scheme + "://" + strings.TrimRight(rest, "/")
	}
	host := fqdn
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	hostLower := strings.ToLower(host)
	if hostLower == "127.0.0.1" || hostLower == "localhost" ||
		strings.HasPrefix(hostLower, "127.0.0.1:") || strings.HasPrefix(hostLower, "localhost:") ||
		IsMagicDomainHost(hostLower) {
		return "http://" + fqdn
	}
	return "https://" + fqdn
}

// SslipHTTPSWarning is true when a domain list uses https with sslip (Coolify warning.sslipdomain).
func SslipHTTPSWarning(domains string) bool {
	for _, part := range strings.Split(domains, ",") {
		part = strings.ToLower(strings.TrimSpace(part))
		if part == "" {
			continue
		}
		if strings.Contains(part, "https") && strings.Contains(part, "sslip") {
			return true
		}
		// Bare host stored as FQDN but linked as https
		if IsMagicDomainHost(part) && strings.HasPrefix(PublicURL(part), "https://") {
			return true
		}
	}
	return false
}

func normalizeIPForMagic(ip string) string {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return ""
	}
	// Strip brackets from IPv6 literals
	ip = strings.TrimPrefix(ip, "[")
	ip = strings.TrimSuffix(ip, "]")
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return ""
	}
	if v4 := parsed.To4(); v4 != nil {
		return v4.String()
	}
	// sslip/nip use dashes for IPv6
	return strings.ReplaceAll(parsed.String(), ":", "-")
}

func sanitizeSlug(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = nonHost.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	if len(s) > 32 {
		s = s[:32]
		s = strings.Trim(s, "-")
	}
	return s
}

// TraefikComposeLabels returns a map suitable for compose `labels:` on a service.
func TraefikComposeLabels(routerName, fqdn, port, dockerNetwork string) map[string]string {
	router := sanitize(routerName)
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
	out := map[string]string{
		"traefik.enable": "true",
		fmt.Sprintf("traefik.http.routers.%s.rule", router):                      rule,
		fmt.Sprintf("traefik.http.routers.%s.entrypoints", router):               "http",
		fmt.Sprintf("traefik.http.routers.%s.service", router):                   router,
		fmt.Sprintf("traefik.http.services.%s.loadbalancer.server.port", router): port,
	}
	if dockerNetwork != "" && validDockerNetworkName(dockerNetwork) {
		out["traefik.docker.network"] = dockerNetwork
	}
	return out
}
