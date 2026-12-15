package httpapi

import (
	"net"
	"net/http"
	"strconv"
	"strings"
)

func validLinkHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" || len(host) > 255 || strings.ContainsAny(host, " \t\n\r/@\\") {
		return false
	}
	name := host
	if h, port, err := net.SplitHostPort(host); err == nil {
		name = h
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return false
		}
	} else if strings.Count(host, ":") > 0 && net.ParseIP(strings.Trim(host, "[]")) == nil {
		return false
	}
	if net.ParseIP(strings.Trim(name, "[]")) != nil {
		return true
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for i, c := range label {
			ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-'
			if !ok || (c == '-' && (i == 0 || i == len(label)-1)) {
				return false
			}
		}
	}
	return true
}

// publicBaseURL is the absolute origin used in webhook/deploy links (Coolify-style).
// Prefer Settings → Domain (instance public_url), then DOCKFIN_PUBLIC_URL, then the request host.
func (a *API) publicBaseURL(r *http.Request) string {
	if a != nil && a.Store != nil {
		if st, err := a.Store.GetInstanceSettings(r.Context()); err == nil {
			if u := strings.TrimSpace(st.PublicURL); u != "" {
				return strings.TrimRight(u, "/")
			}
		}
	}
	if a != nil && a.Cfg != nil {
		if u := strings.TrimSpace(a.Cfg.PublicURL); u != "" {
			return strings.TrimRight(u, "/")
		}
	}
	scheme := "http"
	if r != nil && r.TLS != nil {
		scheme = "https"
	} else if r != nil && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		// Link generation only (not cookie security). Prefer Settings/PublicURL above.
		scheme = "https"
	}
	host := ""
	if r != nil {
		host = r.Header.Get("X-Forwarded-Host")
		if host == "" {
			host = r.Host
		}
	}
	// Host-header injection must not poison generated invite/deploy
	// links: only a bare hostname[:port] is accepted.
	if !validLinkHost(host) {
		return "http://127.0.0.1:8000"
	}
	return scheme + "://" + host
}
