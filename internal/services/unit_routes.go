package services

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/dockfin/dockfin/internal/proxy"
	"github.com/dockfin/dockfin/internal/store"
	"gopkg.in/yaml.v3"
)

// UnitRoute is one public routing target inside a compose stack: the hosts
// in Hosts are served by compose unit Unit on container Port. A stack may
// carry several routes (web + api + admin, ...); each becomes its own
// Traefik router/service (or Caddy site) on that unit, and only routed
// units join the shared proxy network.
type UnitRoute struct {
	Unit  string   // compose service name; "" = legacy primary pick
	Hosts []string // domain entries, scheme optional, comma lists allowed
	Port  string   // container port; "" = infer from the unit, else 80
	// Redirect is both|www|non-www for this route's hosts.
	Redirect          string
	RedirectPermanent bool
	NoIndex           bool
	// ForceHTTPS bounces HTTP to HTTPS when the route has TLS (custom
	// hosts). Magic hosts never get TLS, so it is a no-op there.
	ForceHTTPS bool
}

// resolvedRoute is a UnitRoute normalized against a concrete compose doc.
type resolvedRoute struct {
	UnitRoute
	hosts   []string // bare hostnames, deduped, first route wins a host
	entries []string // original entries matching hosts (scheme kept)
	port    string
	router  string
	primary bool
	baseURL string
	fqdn    string // primary host of this route
}

func (r resolvedRoute) useHTTPS() bool {
	return proxy.WantAutoHTTPS(strings.Join(r.hosts, ","))
}

// resolveUnitRoutes normalizes opts.Routes against doc. With no Routes it
// synthesizes the legacy single route from FQDN/BaseURL so existing
// callers keep byte-identical router naming and behaviour. Routes naming
// a unit that does not exist are dropped rather than aliased onto the
// primary unit — silently serving api.example.com from web is the bug
// per-unit routing exists to fix.
func resolveUnitRoutes(doc map[string]any, opts PrepareOpts) []resolvedRoute {
	services, _ := doc["services"].(map[string]any)
	if len(services) == 0 {
		return nil
	}
	target := resolveTargetService(services, opts.ProxyService)

	raw := opts.Routes
	if len(raw) == 0 {
		fqdn := strings.TrimSpace(opts.FQDN)
		if fqdn == "" {
			base := strings.TrimRight(opts.BaseURL, "/")
			fqdn = strings.TrimPrefix(strings.TrimPrefix(base, "https://"), "http://")
			fqdn = strings.Split(fqdn, "/")[0]
		}
		if p := proxy.PrimaryHost(fqdn); p == "" || p == "127.0.0.1" || p == "localhost" {
			return nil
		}
		raw = []UnitRoute{{
			Unit: target, Hosts: []string{fqdn}, Port: opts.Port,
			Redirect: opts.Redirect, RedirectPermanent: opts.RedirectPermanent,
			NoIndex: opts.NoIndex, ForceHTTPS: !opts.SkipHTTPSRedirect,
		}}
	}

	// Split mixed magic/custom host lists: one router carrying both
	// classes disables Let's Encrypt for the custom hosts
	// (WantAutoHTTPS is all-or-nothing per router).
	var split []UnitRoute
	for _, r := range raw {
		var magic, custom []string
		for _, h := range r.Hosts {
			for _, entry := range proxy.SplitDomainEntries(h) {
				if proxy.IsMagicDomainHost(proxy.HostFromDomainEntry(entry)) {
					magic = append(magic, entry)
				} else {
					custom = append(custom, entry)
				}
			}
		}
		if len(magic) == 0 || len(custom) == 0 {
			split = append(split, r)
			continue
		}
		rCustom := r
		rCustom.Hosts = custom
		rMagic := r
		rMagic.Hosts = magic
		split = append(split, rCustom, rMagic)
	}
	raw = split

	seenHost := map[string]bool{}
	var out []resolvedRoute
	for _, r := range raw {
		unit := strings.TrimSpace(r.Unit)
		if unit == "" {
			unit = target
		}
		if _, ok := services[unit]; !ok {
			continue
		}
		var hosts, entries []string
		for _, h := range r.Hosts {
			for _, entry := range proxy.SplitDomainEntries(h) {
				host := proxy.HostFromDomainEntry(entry)
				if host == "" || host == "127.0.0.1" || host == "localhost" || seenHost[host] {
					continue
				}
				seenHost[host] = true
				hosts = append(hosts, host)
				entries = append(entries, entry)
			}
		}
		if len(hosts) == 0 {
			continue
		}
		port := strings.TrimSpace(r.Port)
		if !validPort(port) {
			port = ""
		}
		redir := strings.ToLower(strings.TrimSpace(r.Redirect))
		if redir != "www" && redir != "non-www" {
			redir = "both"
		}
		// Merge into an earlier route with identical unit+settings so one
		// unit does not get two routers for the same target.
		// An empty port means "infer from the unit": a domain saved
		// without a port and the same unit saved with its inferred
		// port are the same route and must merge into one router.
		effPort := port
		if effPort == "" {
			effPort = inferUnitPort(services, unit)
		}
		merged := false
		for i := range out {
			o := &out[i]
			oEff := o.Port
			if oEff == "" {
				oEff = inferUnitPort(services, o.Unit)
			}
			if o.Unit == unit && oEff == effPort && o.Redirect == redir &&
				o.RedirectPermanent == r.RedirectPermanent && o.NoIndex == r.NoIndex &&
				o.ForceHTTPS == r.ForceHTTPS &&
				proxy.WantAutoHTTPS(strings.Join(o.hosts, ",")) == proxy.WantAutoHTTPS(strings.Join(hosts, ",")) {
				if o.Port == "" {
					o.Port = port
				}
				o.hosts = append(o.hosts, hosts...)
				o.entries = append(o.entries, entries...)
				merged = true
				break
			}
		}
		if merged {
			continue
		}
		out = append(out, resolvedRoute{
			UnitRoute: UnitRoute{
				Unit: unit, Hosts: hosts, Port: port, Redirect: redir,
				RedirectPermanent: r.RedirectPermanent, NoIndex: r.NoIndex,
				ForceHTTPS: r.ForceHTTPS,
			},
			hosts: hosts, entries: entries,
		})
	}
	if len(out) == 0 {
		return nil
	}

	// Primary = route serving the caller's primary host, else the first.
	primary := 0
	hint := proxy.PrimaryHost(opts.FQDN)
	if hint == "" {
		hint = proxy.HostFromDomainEntry(opts.BaseURL)
	}
	if hint != "" {
		for i := range out {
			for _, h := range out[i].hosts {
				if h == hint {
					primary = i
				}
			}
		}
	}

	base := strings.TrimSpace(opts.RouterName)
	if base == "" {
		base = strings.TrimSpace(opts.ServiceID)
	}
	if base == "" {
		base = "svc"
	}
	base = sanitizeRouter(base)
	used := map[string]bool{}
	for i := range out {
		r := &out[i]
		r.primary = i == primary
		r.fqdn = r.hosts[0]
		r.baseURL = proxy.AutoPublicURL(strings.Join(r.entries, ","))
		r.port = r.Port
		if r.port == "" {
			if r.primary && validPort(strings.TrimSpace(opts.Port)) {
				r.port = strings.TrimSpace(opts.Port)
			} else if p := inferUnitPort(services, r.Unit); p != "" {
				r.port = p
			} else if r.primary {
				r.port = DetectProxyPort("", opts.Port)
			} else {
				r.port = "80"
			}
		}
		if r.primary || len(out) == 1 {
			r.router = base
		} else {
			r.router = sanitizeRouter(base + "-" + r.Unit)
			if r.Port != "" {
				// Same unit routed twice (different ports/settings):
				// the port keeps router names distinct and readable.
				for _, o := range out[:i] {
					if o.Unit == r.Unit {
						r.router = sanitizeRouter(base + "-" + r.Unit + "-" + r.port)
						break
					}
				}
			}
		}
		for n := 2; used[r.router]; n++ {
			r.router = sanitizeRouter(fmt.Sprintf("%s-%s-%d", base, r.Unit, n))
		}
		used[r.router] = true
	}
	return out
}

// inferUnitPort finds a unit's likely HTTP port from its own expose/ports.
func inferUnitPort(services map[string]any, unit string) string {
	svc, _ := services[unit].(map[string]any)
	if svc == nil {
		return ""
	}
	for _, t := range stringListFromAny(svc["expose"]) {
		if i := strings.IndexByte(t, '/'); i >= 0 {
			t = t[:i]
		}
		if validPort(t) {
			return t
		}
	}
	for _, t := range portMappingTargets(svc["ports"]) {
		if i := strings.IndexByte(t, '/'); i >= 0 {
			t = t[:i]
		}
		if validPort(t) {
			return t
		}
	}
	return ""
}

// routedUnits is the set of units that receive proxy labels / join the
// shared proxy network. Empty when nothing is routed (legacy: the single
// proxy pick still joins, matching pre-per-unit behaviour).
func routedUnits(doc map[string]any, opts PrepareOpts) map[string]bool {
	routes := resolveUnitRoutes(doc, opts)
	if len(routes) == 0 {
		return nil
	}
	set := make(map[string]bool, len(routes))
	for _, r := range routes {
		set[r.Unit] = true
	}
	return set
}

// AppendUncoveredHosts adds hosts from an aggregate FQDN list that no route
// covers (e.g. added via the plain Domains field / MCP add_domain) to the
// primary route, so they keep routing instead of silently dropping. A host
// of the other class (magic vs custom) is not appended: mixing classes on
// one router disables Let's Encrypt for the custom hosts.
func AppendUncoveredHosts(routes []UnitRoute, fqdn string) []UnitRoute {
	if len(routes) == 0 || strings.TrimSpace(fqdn) == "" {
		return routes
	}
	covered := map[string]bool{}
	for _, r := range routes {
		for _, h := range r.Hosts {
			for _, e := range proxy.SplitDomainEntries(h) {
				covered[proxy.HostFromDomainEntry(e)] = true
			}
		}
	}
	primary := 0
	if hint := proxy.PrimaryHost(fqdn); hint != "" {
		for i, r := range routes {
			for _, h := range r.Hosts {
				for _, e := range proxy.SplitDomainEntries(h) {
					if proxy.HostFromDomainEntry(e) == hint {
						primary = i
					}
				}
			}
		}
	}
	if len(routes[primary].Hosts) == 0 {
		return routes
	}
	primaryMagic := proxy.IsMagicDomainHost(proxy.HostFromDomainEntry(routes[primary].Hosts[0]))
	out := append([]UnitRoute(nil), routes...)
	out[primary].Hosts = append([]string(nil), routes[primary].Hosts...)
	for _, e := range proxy.SplitDomainEntries(fqdn) {
		host := proxy.HostFromDomainEntry(e)
		if host == "" || covered[host] {
			continue
		}
		if proxy.IsMagicDomainHost(host) != primaryMagic {
			continue
		}
		covered[host] = true
		out[primary].Hosts = append(out[primary].Hosts, e)
	}
	return out
}

// ServiceDomainRoutes groups published service-domain rows into routes.
// Rows sharing unit+port+redirect+noindex+force-https share one router;
// every published row is used, not just the primary.
func ServiceDomainRoutes(published []store.ServiceDomain) []UnitRoute {
	var out []UnitRoute
	for _, d := range published {
		if strings.TrimSpace(d.Host) == "" {
			continue
		}
		port := ""
		if d.InternalPort != nil && *d.InternalPort > 0 {
			port = strconv.Itoa(*d.InternalPort)
		}
		r := UnitRoute{
			Unit: strings.TrimSpace(d.UnitName), Hosts: []string{d.Host}, Port: port,
			Redirect: d.Redirect, RedirectPermanent: d.RedirectPermanent,
			NoIndex: d.NoIndex, ForceHTTPS: d.ForceHTTPS,
		}
		merged := false
		for i := range out {
			o := &out[i]
			if o.Unit == r.Unit && o.Port == r.Port && o.Redirect == r.Redirect &&
				o.RedirectPermanent == r.RedirectPermanent && o.NoIndex == r.NoIndex &&
				o.ForceHTTPS == r.ForceHTTPS {
				o.Hosts = append(o.Hosts, d.Host)
				merged = true
				break
			}
		}
		if !merged {
			out = append(out, r)
		}
	}
	return out
}

// ComposeDomainEntry is one unit's entry in an application's
// docker_compose_domains JSON map. Old rows are {"domain": "..."} (or a
// bare string); port/redirect/noindex/force_https are optional additions.
type ComposeDomainEntry struct {
	Domain            string `json:"domain"`
	Port              *int   `json:"port,omitempty"`
	Redirect          string `json:"redirect,omitempty"`
	RedirectPermanent *bool  `json:"redirect_permanent,omitempty"`
	NoIndex           bool   `json:"noindex,omitempty"`
	ForceHTTPS        *bool  `json:"force_https,omitempty"`
}

func (e *ComposeDomainEntry) UnmarshalJSON(data []byte) error {
	data = []byte(strings.TrimSpace(string(data)))
	if len(data) > 0 && data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*e = ComposeDomainEntry{Domain: s}
		return nil
	}
	type alias ComposeDomainEntry
	var raw struct {
		alias
		Port json.RawMessage `json:"port"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*e = ComposeDomainEntry(raw.alias)
	e.Port = nil
	if len(raw.Port) > 0 && string(raw.Port) != "null" {
		var n int
		if err := json.Unmarshal(raw.Port, &n); err == nil {
			e.Port = &n
		} else {
			var s string
			if err := json.Unmarshal(raw.Port, &s); err != nil {
				return fmt.Errorf("invalid port in docker_compose_domains")
			}
			s = strings.TrimSpace(s)
			if s != "" {
				v, err := strconv.Atoi(s)
				if err != nil {
					return fmt.Errorf("invalid port in docker_compose_domains")
				}
				e.Port = &v
			}
		}
	}
	return nil
}

// ParseComposeDomainsJSON parses the stored docker_compose_domains map,
// tolerating legacy {"domain": ...} and bare-string values.
func ParseComposeDomainsJSON(raw []byte) map[string]ComposeDomainEntry {
	out := map[string]ComposeDomainEntry{}
	if len(raw) == 0 || string(raw) == "null" {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

// ComposeDomainRoutes builds routes from an app's per-unit domain map,
// sorted by unit for determinism. App-level redirect/force-https are the
// defaults; per-entry fields override them.
func ComposeDomainRoutes(domains map[string]ComposeDomainEntry, redirect string, redirectPermanent, forceHTTPS bool) []UnitRoute {
	units := make([]string, 0, len(domains))
	for u := range domains {
		units = append(units, u)
	}
	sort.Strings(units)
	var out []UnitRoute
	for _, u := range units {
		e := domains[u]
		if strings.TrimSpace(e.Domain) == "" {
			continue
		}
		r := UnitRoute{
			Unit: u, Hosts: []string{e.Domain},
			Redirect: redirect, RedirectPermanent: redirectPermanent,
			NoIndex: e.NoIndex, ForceHTTPS: forceHTTPS,
		}
		if e.Port != nil && *e.Port > 0 {
			r.Port = strconv.Itoa(*e.Port)
		}
		if strings.TrimSpace(e.Redirect) != "" {
			r.Redirect = e.Redirect
		}
		if e.RedirectPermanent != nil {
			r.RedirectPermanent = *e.RedirectPermanent
		}
		if e.ForceHTTPS != nil {
			r.ForceHTTPS = *e.ForceHTTPS
		}
		out = append(out, r)
	}
	return out
}

// magicRouteForKey picks the route a SERVICE_URL_*/FQDN_* key belongs to:
// declared in exactly one routed unit > unit-name match > unique
// port-suffix match > primary route. declaredIn maps key -> units whose
// compose subtree mentions it.
func magicRouteForKey(key string, routes []resolvedRoute, declaredIn map[string][]string) *resolvedRoute {
	if len(routes) == 0 {
		return nil
	}
	primary := &routes[0]
	for i := range routes {
		if routes[i].primary {
			primary = &routes[i]
		}
	}
	if units := declaredIn[key]; len(units) == 1 {
		for i := range routes {
			if routes[i].Unit == units[0] {
				return &routes[i]
			}
		}
	}
	name, port, hasPort := parseServiceURLNamePort(key)
	if name != "" {
		norm := normalizeMagicName(name)
		var matches []*resolvedRoute
		for i := range routes {
			if normalizeMagicName(routes[i].Unit) == norm {
				matches = append(matches, &routes[i])
			}
		}
		if len(matches) > 0 {
			if hasPort {
				for _, m := range matches {
					if m.port == port {
						return m
					}
				}
			}
			return matches[0]
		}
		if hasPort {
			var byPort []*resolvedRoute
			for i := range routes {
				if routes[i].port == port {
					byPort = append(byPort, &routes[i])
				}
			}
			if len(byPort) == 1 {
				return byPort[0]
			}
		}
	}
	return primary
}

// MagicDomainValueForKey resolves a SERVICE_URL_*/FQDN_* key against
// routes without a compose doc (env rewrite on domain edit): unit-name /
// port-suffix match, else the primary route. ok=false when no routes.
func MagicDomainValueForKey(key string, routes []UnitRoute) (baseURL, fqdn string, ok bool) {
	if len(routes) == 0 {
		return "", "", false
	}
	resolved := make([]resolvedRoute, 0, len(routes))
	for i, r := range routes {
		hosts := proxy.HostsFromDomainList(strings.Join(r.Hosts, ","))
		if len(hosts) == 0 {
			continue
		}
		port := strings.TrimSpace(r.Port)
		if !validPort(port) {
			port = ""
		}
		resolved = append(resolved, resolvedRoute{
			UnitRoute: r, hosts: hosts, entries: r.Hosts, port: port,
			primary: i == 0, fqdn: hosts[0],
			baseURL: proxy.AutoPublicURL(strings.Join(r.Hosts, ",")),
		})
	}
	if len(resolved) == 0 {
		return "", "", false
	}
	r := magicRouteForKey(key, resolved, nil)
	return r.baseURL, r.fqdn, true
}

func normalizeMagicName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// unitMagicSuffix is the SERVICE_URL_<SUFFIX> name for a unit:
// "api-server" -> "API_SERVER".
func unitMagicSuffix(unit string) string {
	var b strings.Builder
	lastUnderscore := true
	for _, r := range strings.ToUpper(unit) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastUnderscore = false
		} else if !lastUnderscore {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	return strings.Trim(b.String(), "_")
}

// ComposeHasUnitRoutes reports whether stored prepared compose already
// carries per-unit routing for routes under proxyType. Used to force a
// re-prepare of stacks prepared before per-unit routing (or before a
// proxy-type switch) instead of deploying the stale single router.
func ComposeHasUnitRoutes(prepared string, routes []UnitRoute, proxyType string) bool {
	if len(routes) == 0 {
		return true
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(prepared), &doc); err != nil {
		return false
	}
	normalized, err := normalizeYAMLValue(doc)
	if err != nil {
		return false
	}
	doc, _ = normalized.(map[string]any)
	services, _ := doc["services"].(map[string]any)
	if len(services) == 0 {
		return false
	}
	// Resolve against the prepared doc; unknown units are dropped there,
	// which would hide a missing route, so check host coverage first.
	wantHosts := map[string]string{} // host -> unit
	for _, r := range routes {
		for _, h := range r.Hosts {
			for _, e := range proxy.SplitDomainEntries(h) {
				wantHosts[proxy.HostFromDomainEntry(e)] = r.Unit
			}
		}
	}
	resolved := resolveUnitRoutes(doc, PrepareOpts{Routes: routes})
	covered := map[string]bool{}
	for _, r := range resolved {
		for _, h := range r.hosts {
			covered[h] = true
		}
	}
	for h := range wantHosts {
		if h != "" && !covered[h] {
			return false
		}
	}
	caddy := strings.EqualFold(strings.TrimSpace(proxyType), "caddy")
	for _, r := range resolved {
		svc, _ := services[r.Unit].(map[string]any)
		labels := labelMap(svc)
		if caddy {
			found := false
			for k, v := range labels {
				if k == "caddy" || (strings.HasPrefix(k, "caddy_") && !strings.Contains(k, ".")) {
					for _, h := range r.hosts {
						if strings.Contains(v, h) {
							found = true
						}
					}
				}
			}
			if !found {
				return false
			}
			continue
		}
		found := false
		for k, v := range labels {
			if strings.HasPrefix(k, "traefik.http.routers.") && strings.HasSuffix(k, ".rule") {
				all := true
				for _, h := range r.hosts {
					if strings.HasPrefix(h, "*.") {
						// Wildcard routes are HostRegexp, not Host.
						if !strings.Contains(v, "HostRegexp(") || !strings.Contains(v, strings.ReplaceAll(h[2:], ".", `\.`)) {
							all = false
						}
						continue
					}
					if !strings.Contains(v, "Host(`"+h+"`)") {
						all = false
					}
				}
				if all {
					found = true
				}
			}
		}
		if !found {
			return false
		}
		if r.Port != "" {
			portOK := false
			for k, v := range labels {
				if strings.HasPrefix(k, "traefik.http.services.") &&
					strings.HasSuffix(k, ".loadbalancer.server.port") && v == r.Port {
					portOK = true
				}
			}
			if !portOK {
				return false
			}
		}
	}
	return true
}

func labelMap(svc map[string]any) map[string]string {
	out := map[string]string{}
	if svc == nil {
		return out
	}
	switch cur := svc["labels"].(type) {
	case map[string]any:
		for k, v := range cur {
			out[k] = fmt.Sprint(v)
		}
	case []any:
		for _, item := range cur {
			if s, ok := item.(string); ok {
				if i := strings.IndexByte(s, '='); i > 0 {
					out[s[:i]] = s[i+1:]
				}
			}
		}
	}
	return out
}
