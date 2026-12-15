package netsafe

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// ValidateHTTPURL accepts an absolute http(s) URL.
// Link-local and cloud-metadata addresses are always rejected.
// Private and loopback addresses are rejected unless allowPrivate is set,
// which is how a self-hosted registry or MinIO on the operator network is reached.
//
// This is a syntactic check on the literal host. A hostname that resolves to a
// private address is only refused by a dial-time policy such as notify.Client;
// callers that fetch the URL with a plain client must use such a client.
func ValidateHTTPURL(raw string, allowPrivate bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if strings.ContainsAny(raw, " \t\r\n\\") {
		return "", fmt.Errorf("invalid url")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("invalid url")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("url scheme must be http or https")
	}
	if u.User != nil {
		return "", fmt.Errorf("url must not include credentials")
	}
	host := strings.ToLower(u.Hostname())
	for strings.HasSuffix(host, ".") {
		host = strings.TrimSuffix(host, ".")
	}
	if host == "" || strings.Contains(host, "..") || strings.ContainsAny(host, " \t\r\n/\\%") {
		// A % in the host is an IPv6 zone id (fe80::1%eth0) or an encoded
		// character; neither belongs in a fetch URL.
		return "", fmt.Errorf("invalid url host")
	}
	if blockedMetadataHost(host) {
		return "", fmt.Errorf("url host is not allowed")
	}
	if ip := ParseIPLoose(host); ip != nil {
		if err := CheckIP(ip, allowPrivate); err != nil {
			return "", err
		}
	} else if LooksLikeIP(host) {
		// Numeric forms a resolver might read as an address (overflow,
		// five dotted parts, 999.1.1.1) must not fall through as a hostname.
		return "", fmt.Errorf("invalid url host")
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("invalid url port")
		}
	}
	u.Scheme = scheme
	u.Fragment = ""
	u.Host = host
	if port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return strings.TrimRight(u.String(), "/"), nil
}

// metadataIPs are cloud metadata endpoints that are not link-local, so the
// link-local rule alone does not cover them.
var metadataIPs = []net.IP{
	net.ParseIP("169.254.169.254"), // EC2 / GCP / Azure IMDS
	net.ParseIP("169.254.170.2"),   // ECS task metadata
	net.ParseIP("100.100.100.200"), // Alibaba Cloud metadata (CGNAT range)
	net.ParseIP("fd00:ec2::254"),   // EC2 IMDS over IPv6 (ULA range)
}

// IsMetadataIP reports whether ip is a known cloud metadata address, including
// an IPv4 metadata address embedded in a NAT64 prefix.
func IsMetadataIP(ip net.IP) bool {
	if embedded := embeddedIPv4(ip); embedded != nil {
		ip = embedded
	}
	for _, m := range metadataIPs {
		if m.Equal(ip) {
			return true
		}
	}
	return false
}

// embeddedIPv4 returns the IPv4 address carried by a NAT64 well-known or
// local-use prefix (64:ff9b::/96, 64:ff9b:1::/48), or nil.
func embeddedIPv4(ip net.IP) net.IP {
	if ip == nil || ip.To4() != nil {
		return nil
	}
	b := ip.To16()
	if b == nil {
		return nil
	}
	wellKnown := b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b &&
		b[4] == 0 && b[5] == 0 && b[6] == 0 && b[7] == 0 && b[8] == 0 && b[9] == 0 && b[10] == 0 && b[11] == 0
	localUse := b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && b[4] == 0x00 && b[5] == 0x01
	if wellKnown || localUse {
		return net.IPv4(b[12], b[13], b[14], b[15])
	}
	return nil
}

// specialRanges are non-routable ranges Go's IsPrivate does not cover:
// CGNAT, benchmarking, documentation, and reserved space.
var specialRanges = func() []*net.IPNet {
	var out []*net.IPNet
	for _, cidr := range []string{
		"100.64.0.0/10",   // CGNAT (RFC 6598); IsPrivate is false for this in Go
		"192.0.0.0/24",    // IETF special registry
		"192.0.2.0/24",    // TEST-NET-1
		"198.51.100.0/24", // TEST-NET-2
		"203.0.113.0/24",  // TEST-NET-3
		"198.18.0.0/15",   // benchmarking
		"240.0.0.0/4",     // reserved, includes 255.255.255.255
		"2001:db8::/32",   // IPv6 documentation
		"100::/64",        // IPv6 discard-only
	} {
		_, n, err := net.ParseCIDR(cidr)
		if err == nil {
			out = append(out, n)
		}
	}
	return out
}()

func inSpecialRange(ip net.IP) bool {
	for _, n := range specialRanges {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func isCGNAT(ip net.IP) bool {
	v4 := ip.To4()
	return v4 != nil && v4[0] == 100 && v4[1]&0xc0 == 0x40
}

// CheckIP classifies one resolved or literal address. Metadata, link-local,
// unspecified, multicast, and reserved/documentation addresses are always
// refused. Loopback, private, and CGNAT addresses need allowPrivate.
func CheckIP(ip net.IP, allowPrivate bool) error {
	if ip == nil || IsMetadataIP(ip) {
		return fmt.Errorf("url host is not allowed")
	}
	if embedded := embeddedIPv4(ip); embedded != nil {
		// A NAT64 address is only as safe as the IPv4 address it carries.
		return CheckIP(embedded, allowPrivate)
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return fmt.Errorf("url host is not allowed")
	}
	if ip.IsLoopback() || ip.IsPrivate() {
		if allowPrivate {
			return nil
		}
		return fmt.Errorf("private network destinations are blocked")
	}
	if inSpecialRange(ip) {
		// CGNAT space can hold an operator network, like RFC1918; the rest
		// of the special ranges are never a real fetch target.
		if allowPrivate && isCGNAT(ip) {
			return nil
		}
		return fmt.Errorf("url host is not allowed")
	}
	return nil
}

// AlwaysBlockedIP reports addresses no allowlist should override: metadata,
// link-local, unspecified, multicast, and reserved/documentation space.
// Loopback/private/CGNAT are left to the caller's allowlist policy.
func AlwaysBlockedIP(ip net.IP) bool {
	if ip == nil || IsMetadataIP(ip) {
		return true
	}
	if embedded := embeddedIPv4(ip); embedded != nil {
		return AlwaysBlockedIP(embedded)
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}
	return inSpecialRange(ip) && !isCGNAT(ip)
}

// ParseIPLoose parses a host that is an IP address in any form inet_aton (and
// therefore curl, git, and the system resolver) accepts: dotted IPv4 with
// leading zeros, fewer than four parts (127.1, 169.254.43518), a single
// 32-bit number (2130706433), and hex or octal parts (0x7f000001,
// 0177.0.0.1, 0251.0376.0251.0376). net.ParseIP rejects all of those, so a
// metadata or loopback address written that way would otherwise pass a
// literal-host check and still be dialed by a non-Go resolver.
//
// A leading-zero part containing 8 or 9 is not valid octal; it is read as
// decimal so 0169.254.169.254 is still recognised as the metadata address.
func ParseIPLoose(host string) net.IP {
	host = strings.TrimSpace(strings.Trim(strings.ToLower(host), "[]"))
	if ip := net.ParseIP(host); ip != nil {
		return ip
	}
	if strings.Contains(host, ":") {
		return nil // IPv6 that net.ParseIP rejected (incl. zone ids)
	}
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return nil
	}
	vals := make([]uint64, len(parts))
	for i, part := range parts {
		v, ok := parseIPPart(part)
		if !ok {
			return nil
		}
		vals[i] = v
	}
	// inet_aton widths: all but the last part are one byte; the last part
	// fills the remaining bytes.
	for _, v := range vals[:len(vals)-1] {
		if v > 0xff {
			return nil
		}
	}
	lastBits := uint(8 * (5 - len(vals)))
	if vals[len(vals)-1] >= 1<<lastBits {
		return nil
	}
	var addr uint32
	for i, v := range vals[:len(vals)-1] {
		addr |= uint32(v) << (24 - 8*uint(i))
	}
	addr |= uint32(vals[len(vals)-1])
	return net.IPv4(byte(addr>>24), byte(addr>>16), byte(addr>>8), byte(addr))
}

func parseIPPart(part string) (uint64, bool) {
	if part == "" || len(part) > 11 {
		return 0, false
	}
	if strings.HasPrefix(part, "0x") {
		if len(part) == 2 {
			return 0, false
		}
		v, err := strconv.ParseUint(part[2:], 16, 32)
		return v, err == nil
	}
	for _, r := range part {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	if len(part) > 1 && part[0] == '0' && !strings.ContainsAny(part, "89") {
		v, err := strconv.ParseUint(part, 8, 32)
		return v, err == nil
	}
	v, err := strconv.ParseUint(part, 10, 32)
	return v, err == nil
}

// LooksLikeIP reports whether a host is written as a numeric address form
// (decimal, hex, or octal parts) even if it is out of range, so callers can
// reject it instead of treating it as a DNS name.
func LooksLikeIP(host string) bool {
	host = strings.TrimSpace(strings.Trim(strings.ToLower(host), "[]"))
	if host == "" || strings.Contains(host, ":") {
		return false
	}
	for _, part := range strings.Split(host, ".") {
		if part == "" {
			return false
		}
		if strings.HasPrefix(part, "0x") {
			if len(part) == 2 {
				return false
			}
			for _, r := range part[2:] {
				if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
					return false
				}
			}
			continue
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

func blockedMetadataHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if strings.Contains(host, "169.254.169.254") {
		return true
	}
	switch host {
	case "169.254.169.254", "metadata", "metadata.google.internal", "metadata.google.com", "metadata.goog", "metadata.internal", "instance-data":
		return true
	default:
		return false
	}
}

// BlockedMetadataHost reports known cloud metadata hostnames, ignoring case
// and a trailing root dot (metadata.google.internal. resolves the same).
func BlockedMetadataHost(host string) bool {
	return blockedMetadataHost(host)
}
