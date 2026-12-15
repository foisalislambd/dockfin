package notify

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/netsafe"
)

// URLPolicy controls whether outbound notification URLs may target private networks.
type URLPolicy struct {
	AllowLocalhost bool
	AllowedHosts   []string // hostnames, IPs, or CIDRs
}

func ParseAllowedHosts(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == ' '
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (p URLPolicy) ValidateHTTPURL(raw string) error {
	if strings.ContainsAny(raw, " \t\r\n\\") {
		return fmt.Errorf("invalid url")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid url")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("url scheme must be http or https")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" || strings.Contains(host, "%") {
		// % is an IPv6 zone id or an encoded character, never a fetch host.
		return fmt.Errorf("invalid url host")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("invalid url port")
		}
	}
	if isBlockedMetadataHost(host) {
		return fmt.Errorf("url host is not allowed")
	}
	// Literal addresses in any inet_aton form are classified directly.
	// Resolving them through DNS instead would let a wildcard resolver
	// answer a public address for a name another resolver reads as loopback.
	if ip := netsafe.ParseIPLoose(host); ip != nil {
		return p.checkIP(ip, host)
	}
	if netsafe.LooksLikeIP(host) {
		return fmt.Errorf("invalid url host")
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return fmt.Errorf("url host could not be resolved")
	}
	if len(ips) == 0 {
		return fmt.Errorf("url host could not be resolved")
	}
	for _, ip := range ips {
		if err := p.checkIP(ip, host); err != nil {
			return err
		}
	}
	return nil
}

func (p URLPolicy) checkIP(ip net.IP, host string) error {
	// Metadata, link-local, unspecified, multicast, and reserved space stay
	// blocked even for an allowlisted hostname: a name the operator allowed
	// for a private service must not be rebindable to the metadata endpoint.
	if netsafe.AlwaysBlockedIP(ip) {
		return fmt.Errorf("url host is not allowed")
	}
	if ip.IsLoopback() {
		if p.AllowLocalhost || p.hostAllowed(host) || p.ipAllowed(ip) {
			return nil
		}
		return fmt.Errorf("localhost destinations are blocked")
	}
	// IsPrivate misses CGNAT, so ask netsafe whether this needs an allowlist.
	if netsafe.CheckIP(ip, false) != nil {
		if p.hostAllowed(host) || p.ipAllowed(ip) {
			return nil
		}
		return fmt.Errorf("private network destinations are blocked")
	}
	return nil
}

func normalizeAllowedHost(s string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
}

func (p URLPolicy) hostAllowed(host string) bool {
	host = normalizeAllowedHost(host)
	for _, a := range p.AllowedHosts {
		if a = normalizeAllowedHost(a); a != "" && a == host {
			return true
		}
	}
	return false
}

func (p URLPolicy) ipAllowed(ip net.IP) bool {
	for _, a := range p.AllowedHosts {
		a = strings.TrimSpace(a)
		if strings.Contains(a, "/") {
			_, network, err := net.ParseCIDR(a)
			if err == nil && network.Contains(ip) {
				return true
			}
			continue
		}
		if allow := netsafe.ParseIPLoose(a); allow != nil && allow.Equal(ip) {
			return true
		}
	}
	return false
}

func isBlockedMetadataHost(host string) bool {
	return netsafe.BlockedMetadataHost(host)
}

// Client is an HTTP client that refuses private, loopback, and metadata addresses at dial time.
func Client(policy URLPolicy) *http.Client {
	return safeHTTPClient(policy)
}

func safeHTTPClient(policy URLPolicy) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport := &http.Transport{
		// No proxy: with ProxyFromEnvironment the dial check below would
		// only see the proxy's address while the proxy resolved (and could
		// reach) a private target, silently voiding the policy.
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if isBlockedMetadataHost(host) {
				return nil, fmt.Errorf("url host is not allowed")
			}
			// Resolve once and dial the checked address, so a second
			// lookup cannot rebind the name to a private address.
			if ip := netsafe.ParseIPLoose(host); ip != nil {
				if err := policy.checkIP(ip, host); err != nil {
					return nil, err
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			}
			if netsafe.LooksLikeIP(host) {
				return nil, fmt.Errorf("invalid url host")
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			var last error
			for _, ipa := range ips {
				if err := policy.checkIP(ipa.IP, host); err != nil {
					last = err
					continue
				}
				c, err := dialer.DialContext(ctx, network, net.JoinHostPort(ipa.IP.String(), port))
				if err == nil {
					return c, nil
				}
				last = err
			}
			if last == nil {
				last = fmt.Errorf("no allowed addresses for %s", host)
			}
			return nil, last
		},
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  10 * time.Second,
		MaxResponseHeaderBytes: 1 << 20,
	}
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			prev := via[len(via)-1]
			// A redirect to another host (or an https downgrade) must not
			// carry credentials meant for the first endpoint. Go only
			// strips a few known headers, and keeps them for subdomains;
			// custom webhook/token headers would otherwise leak.
			if !strings.EqualFold(req.URL.Host, prev.URL.Host) ||
				(prev.URL.Scheme == "https" && req.URL.Scheme != "https") {
				for name := range req.Header {
					switch http.CanonicalHeaderKey(name) {
					case "Accept", "User-Agent", "Content-Type":
					default:
						req.Header.Del(name)
					}
				}
				req.URL.User = nil
			}
			return nil
		},
	}
}
