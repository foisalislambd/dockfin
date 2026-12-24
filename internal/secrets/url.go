package secrets

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/netsafe"
)

// ValidateBaseURL checks a user-supplied Infisical or Vault address.
// Link-local and cloud-metadata targets are rejected. Private and loopback
// addresses stay allowed so a self-hosted manager on the operator's network
// works, but plain http is only allowed to those non-public addresses:
// a bearer token or Vault token must never cross the public internet in
// cleartext.
func ValidateBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("base URL must be an absolute http(s) URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("base URL must use http or https")
	}
	if u.User != nil {
		return "", fmt.Errorf("base URL must not include credentials")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("base URL port is invalid")
		}
	}
	host := strings.ToLower(u.Hostname())
	for strings.HasSuffix(host, ".") {
		host = strings.TrimSuffix(host, ".")
	}
	if host == "" || strings.ContainsAny(host, " \t\r\n/\\") || strings.Contains(host, "..") {
		return "", fmt.Errorf("base URL host is invalid")
	}
	if blockedHostname(host) {
		return "", fmt.Errorf("base URL must not point at a metadata or link-local host")
	}

	var ips []net.IP
	if ip := netsafe.ParseIPLoose(host); ip != nil {
		ips = []net.IP{ip}
	} else if looksLikeNumericIP(host) {
		// inet_aton-style forms (2852039166, 0xa9fea9fe, 169.254.43518)
		// are interpreted as IP addresses by some resolvers even though
		// net.ParseIP rejects them. Refuse them outright instead of
		// handing them to DNS.
		return "", fmt.Errorf("base URL host is invalid")
	} else if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		ips = []net.IP{net.ParseIP("127.0.0.1")}
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		resolved, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil || len(resolved) == 0 {
			return "", fmt.Errorf("base URL host could not be resolved")
		}
		for _, ip := range resolved {
			ips = append(ips, ip.IP)
		}
	}
	for _, ip := range ips {
		if blockedIP(ip) {
			return "", fmt.Errorf("base URL must not point at a link-local or metadata address")
		}
		if scheme == "http" && !isNonPublicIP(ip) {
			return "", fmt.Errorf("base URL must use https for a public address")
		}
	}
	if ip := netsafe.ParseIPLoose(host); ip != nil {
		// Canonicalize IP literals (e.g. 010.0.0.1) so the address that
		// was validated is the address that gets dialed; some resolvers
		// read leading zeros as octal.
		if port := u.Port(); port != "" {
			u.Host = net.JoinHostPort(ip.String(), port)
		} else if strings.Contains(host, ":") {
			u.Host = "[" + ip.String() + "]"
		} else {
			u.Host = ip.String()
		}
	}
	u.Scheme = scheme
	u.Fragment = ""
	u.RawQuery = ""
	u.Path = strings.TrimRight(u.Path, "/")
	return strings.TrimRight(u.String(), "/"), nil
}

func blockedHostname(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	switch host {
	case "metadata.google.internal", "metadata.google.com", "metadata.goog",
		"metadata.internal", "metadata":
		return true
	default:
		return false
	}
}

// metadataIPs are cloud metadata endpoints that are not link-local, so
// IsLinkLocalUnicast alone does not cover them: Alibaba Cloud
// (100.100.100.200, in CGNAT space) and the AWS IMDS IPv6 address
// (fd00:ec2::254, in ULA space).
var metadataIPs = []net.IP{
	net.ParseIP("100.100.100.200"),
	net.ParseIP("fd00:ec2::254"),
}

func blockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	// NAT64-embedded metadata/private-special addresses (64:ff9b::a9fe:a9fe)
	// are invisible to the checks below; netsafe unwraps them.
	if netsafe.AlwaysBlockedIP(ip) {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return true
	}
	// 169.254.0.0/16 is link-local (cloud metadata). IsLinkLocalUnicast covers it for IPv4.
	for _, m := range metadataIPs {
		if ip.Equal(m) {
			return true
		}
	}
	return false
}

// isNonPublicIP reports whether ip is loopback, RFC1918/ULA private, or
// CGNAT (100.64.0.0/10, e.g. a Tailscale address). Plain http and the
// self-hosted secret-manager allowance apply only to such addresses.
func isNonPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		return v4[0] == 100 && v4[1]&0xc0 == 0x40
	}
	return false
}

// looksLikeNumericIP reports whether every dot-separated label of host is
// a decimal or 0x-hex number, the shapes inet_aton accepts as an address.
func looksLikeNumericIP(host string) bool {
	if strings.Contains(host, ":") {
		return false // IPv6 literal; net.ParseIP already judged it
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" {
			return false
		}
		digits := label
		if strings.HasPrefix(strings.ToLower(label), "0x") {
			digits = label[2:]
			if digits == "" {
				return false
			}
			for _, r := range digits {
				if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
					return false
				}
			}
			continue
		}
		for _, r := range digits {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}
