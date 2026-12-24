package services

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/dockfin/dockfin/internal/proxy"
	"gopkg.in/yaml.v3"
)

type PrepareOpts struct {
	ServiceID string
	// Network is the shared destination/proxy (ingress) network. Only the
	// proxy-facing service joins it; every other tenant's exposed
	// containers live there too, so nothing internal may join it.
	Network string
	// InternalNetwork is the per-environment internal network
	// (proxy.EnvironmentNetworkName). ALL stack services join it so
	// same-environment apps/databases can reach this stack's internal
	// containers while other environments/tenants cannot. It must be
	// created on the host before compose up (external network).
	InternalNetwork string
	BaseURL         string            // e.g. http://app.example.com — used for SERVICE_URL_*
	FQDN            string            // hostname for Traefik labels (derived from BaseURL if empty)
	RouterName      string            // Traefik router name (defaults to ServiceID or "svc")
	Port            string            // container port for Traefik (default: from SERVICE_URL_*_PORT or "80")
	ExistingEnv     map[string]string // reuse passwords/users when re-preparing
	// KeepPublishedPorts leaves host port mappings intact. Default false: Dockfin
	// strips published ports so Traefik owns 80/443 and stacks avoid port conflicts.
	KeepPublishedPorts bool
	// ExtraLabels are key=value Traefik/custom labels merged onto the primary web service.
	ExtraLabels []string
	// BasicAuthUsers is Traefik basicauth users= value (user:hash); empty disables.
	BasicAuthUsers string
	// Redirect is both|www|non-www (Coolify Direction). Magic domains should stay "both".
	Redirect string
	// RedirectPermanent makes the www redirect a 301. False keeps the 302.
	RedirectPermanent bool
	// NoIndex adds an X-Robots-Tag: noindex response header on the public router.
	NoIndex bool
	// ProxyService is the compose service that receives Traefik labels.
	// Empty keeps the default web-service pick.
	ProxyService string
	// GPUEnabled injects NVIDIA device reservations on the primary service (compose).
	GPUEnabled bool
	GPUCount   int
	// RestartPolicy sets compose `restart:` on services (unless-stopped, always, on-failure, no).
	RestartPolicy string
	// StopGracePeriodSec sets compose `stop_grace_period` (seconds); 0 leaves default.
	StopGracePeriodSec int
	// Swarm deploy block on the primary service (destination kind swarm).
	SwarmReplicas             int
	SwarmPlacementConstraints []string
	SwarmWorkersOnly          bool
	// SkipHTTPSRedirect keeps Let's Encrypt TLS but does not bounce HTTP→HTTPS.
	SkipHTTPSRedirect bool
	// Routes is the per-unit public routing list. When set, each route gets
	// its own router/service on its unit (own hosts/port/redirect/noindex/
	// force-https), only routed units join the shared proxy network, and
	// SERVICE_URL_*/FQDN_* resolve per unit. Empty keeps the legacy single
	// route synthesized from FQDN/BaseURL/Port/Redirect/NoIndex.
	Routes []UnitRoute
	// ProxyType is traefik (default) | caddy | none. Caddy emits
	// caddy-docker-proxy site labels per unit instead of Traefik labels;
	// none emits no routing labels.
	ProxyType string
}

var reMagicKey = regexp.MustCompile(`SERVICE_(?:PASSWORD|USER|FQDN|URL|BASE64|HEX)_[A-Z0-9_]+`)

// PrepareCompose normalizes Coolify-style compose templates so Docker Compose accepts them:
// - declares missing named volumes
// - expands SERVICE_* magic variables into concrete values
// - optionally attaches services to an external network
// - strips published host ports (Traefik owns 80/443; container ports stay in expose)
// - injects Traefik labels on the primary web service
func PrepareCompose(raw string, opts PrepareOpts) (string, map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil, fmt.Errorf("empty compose")
	}
	// Bound parser work: a multi-MB compose (or alias-expansion bomb
	// built from one) must not OOM the panel during prepare. The
	// load-compose path already caps files at 1 MiB; allow headroom
	// for pasted stacks.
	if len(raw) > 2<<20 {
		return "", nil, fmt.Errorf("compose file is too large (max 2 MiB)")
	}

	// Auto SSL for custom domains: force https BaseURL so SERVICE_URL_* and Traefik
	// Let's Encrypt labels stay aligned (magic domains stay http).
	domainHint := strings.TrimSpace(opts.FQDN)
	if domainHint == "" {
		domainHint = strings.TrimSpace(opts.BaseURL)
	}
	if proxy.WantAutoHTTPS(domainHint) {
		opts.BaseURL = proxy.AutoPublicURL(domainHint)
		if strings.TrimSpace(opts.FQDN) == "" {
			opts.FQDN = proxy.PrimaryHost(domainHint)
		}
	}

	var doc map[string]any
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		return "", nil, fmt.Errorf("parse compose: %w", err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	// yaml.v3 decodes a mapping with any non-string key (labels: {true: x})
	// as map[any]any, which every map[string]any assertion below would miss
	// and silently drop. Normalize the whole tree to string keys first.
	normalized, err := normalizeYAMLValue(doc)
	if err != nil {
		return "", nil, fmt.Errorf("parse compose: %w", err)
	}
	doc, _ = normalized.(map[string]any)
	if err := validateComposeDoc(doc); err != nil {
		return "", nil, err
	}
	opts.Port = DetectProxyPort(raw, opts.Port)
	// Per-unit routes: fill legacy fields from the primary route so magic
	// env, GPU/swarm target and logs agree with the routed primary unit.
	if routes := resolveUnitRoutes(doc, opts); len(routes) > 0 {
		for _, r := range routes {
			if r.primary {
				if strings.TrimSpace(opts.ProxyService) == "" {
					opts.ProxyService = r.Unit
				}
				if h := proxy.HostFromDomainEntry(opts.BaseURL); h == "" || h == "127.0.0.1" || h == "localhost" {
					opts.BaseURL = r.baseURL
				}
				if strings.TrimSpace(opts.FQDN) == "" {
					opts.FQDN = r.fqdn
				}
			}
		}
	}
	if err := sanitizeComposeDoc(doc, opts); err != nil {
		return "", nil, err
	}

	env := collectAndGenerateMagic(doc, opts)
	// Expand magic before volume/network bookkeeping so a mount or network
	// named $SERVICE_USER_APP-data is declared under its final name.
	expandMagicInDoc(doc, env)
	ensureNamedVolumes(doc)
	if opts.Network != "" || opts.InternalNetwork != "" {
		ensureStackNetworks(doc, opts)
	}
	persistMagicSecrets(doc, env, CoolifyEnvForUI(raw, env))
	injectCompatEnv(doc, env)
	injectProxyLabels(doc, opts)
	injectGPU(doc, opts)
	injectRestartAndStopGrace(doc, opts)
	injectSwarmDeploy(doc, opts)
	if !opts.KeepPublishedPorts {
		stripPublishedPorts(doc)
	}

	out, err := yaml.Marshal(doc)
	if err != nil {
		return "", nil, err
	}
	return string(out), env, nil
}

// normalizeYAMLValue converts map[any]any (produced by yaml.v3 when any key
// is not a string) into map[string]any recursively. Keys that collide after
// stringification (true: and "true":) are an error, like duplicate keys.
func normalizeYAMLValue(v any) (any, error) {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			nv, err := normalizeYAMLValue(val)
			if err != nil {
				return nil, err
			}
			out[k] = nv
		}
		return out, nil
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			ks := fmt.Sprint(k)
			if k == nil {
				ks = "null"
			}
			if _, dup := out[ks]; dup {
				return nil, fmt.Errorf("duplicate mapping key %q", ks)
			}
			nv, err := normalizeYAMLValue(val)
			if err != nil {
				return nil, err
			}
			out[ks] = nv
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			nv, err := normalizeYAMLValue(item)
			if err != nil {
				return nil, err
			}
			out[i] = nv
		}
		return out, nil
	default:
		return v, nil
	}
}

func validateComposeDoc(doc map[string]any) error {
	rawServices, ok := doc["services"]
	if !ok {
		return fmt.Errorf("compose has no services")
	}
	services, ok := rawServices.(map[string]any)
	if !ok || len(services) == 0 {
		return fmt.Errorf("compose has no services")
	}
	for name, svcAny := range services {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("compose service with empty name")
		}
		if svcAny == nil {
			services[name] = map[string]any{}
			continue
		}
		if _, ok := svcAny.(map[string]any); !ok {
			return fmt.Errorf("compose service %q is not a mapping", name)
		}
	}
	return nil
}

// resolveTargetService is the one service that gets Traefik labels, the
// shared proxy network, GPU and swarm settings: the caller's ProxyService
// when it names a real service, else the default web-service pick. Keeping
// every injection on the same pick matters — labels on one service and the
// proxy network on another leaves the labeled container unreachable.
func resolveTargetService(services map[string]any, proxyService string) string {
	if name := strings.TrimSpace(proxyService); name != "" {
		if _, ok := services[name]; ok {
			return name
		}
	}
	return pickProxyService(services)
}

// sanitizeComposeDoc removes compose features that escape Dockfin's
// per-stack isolation on a shared host, without touching the privileged /
// cap_add / host-mount settings shipped templates legitimately need:
//
//   - top-level name: overrides the compose project name, so volumes and
//     networks would be shared with (or collide with) another stack.
//   - container_name: is a host-global name; a second tenant deploying the
//     same template (10 shipped templates hardcode one) collides, and a
//     crafted name can squat another stack's container name. Service DNS
//     names keep working without it.
//   - include: / extends with a file pull in compose that never went
//     through this prepare step (labels, ports, networks unstripped).
//   - external/name on volumes, configs and secrets mounts another
//     stack's volume or secret by its host-global name.
//   - external networks (or a network named like the managed proxy
//     network / "default") join a network Dockfin did not attach the
//     service to, defeating the proxy-service-only network rule.
//   - user traefik.* labels can claim another tenant's hostname on the
//     shared Traefik (routers/services/middlewares, enable, docker
//     network). Only tcp/udp router entrypoints survive, on the proxy
//     service, which is all the shipped mosquitto template uses.
//
// composeFileRefs flattens an env_file/label_file value (string, list of
// strings, or list of {path: ...} mappings) to its file paths.
func composeFileRefs(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, item := range t {
			switch e := item.(type) {
			case string:
				out = append(out, e)
			case map[string]any:
				if p, _ := e["path"].(string); p != "" {
					out = append(out, p)
				}
			}
		}
		return out
	case map[string]any:
		if p, _ := t["path"].(string); p != "" {
			return []string{p}
		}
	}
	return nil
}

// stackRelativePath reports whether p stays inside the stack directory:
// not absolute, no drive/UNC prefix, and no parent-directory segment.
func stackRelativePath(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") || strings.HasPrefix(p, "~") {
		return false
	}
	if len(p) >= 2 && p[1] == ':' {
		return false
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return false
		}
	}
	return true
}

func sanitizeComposeDoc(doc map[string]any, opts PrepareOpts) error {
	delete(doc, "name")
	if _, ok := doc["include"]; ok {
		return fmt.Errorf("compose include is not supported")
	}
	services, _ := doc["services"].(map[string]any)
	target := resolveTargetService(services, opts.ProxyService)
	routed := routedUnits(doc, opts)
	for name, svcAny := range services {
		svc, ok := svcAny.(map[string]any)
		if !ok {
			continue
		}
		delete(svc, "container_name")
		// network_mode: container:<name> / ns:<path> joins another
		// container's network namespace by host-global name — a tenant
		// could sit inside a victim app/database/panel container's
		// network. host and service:<same-stack> stay (shipped templates
		// legitimately use them; service: only names this project).
		if mode, _ := svc["network_mode"].(string); mode != "" {
			m := strings.ToLower(strings.TrimSpace(mode))
			if strings.HasPrefix(m, "container:") || strings.HasPrefix(m, "ns:") {
				return fmt.Errorf("compose service %q network_mode %q is not supported", name, mode)
			}
		}
		if ext, ok := svc["extends"].(map[string]any); ok {
			if _, hasFile := ext["file"]; hasFile {
				return fmt.Errorf("compose service %q extends a file, which is not supported", name)
			}
		}
		if err := sanitizeServicePaths(name, svc); err != nil {
			return err
		}
		// env_file / label_file are read by compose on the deploy host:
		// an absolute or parent-escaping path reads host files (another
		// tenant's .env, /data/dockfin/.env) into this container. Relative
		// paths inside the stack directory stay allowed.
		for _, key := range []string{"env_file", "label_file"} {
			for _, f := range composeFileRefs(svc[key]) {
				if !stackRelativePath(f) {
					return fmt.Errorf("compose service %q %s %q must be a relative path inside the stack directory", name, key, f)
				}
			}
		}
		// volumes_from / links / external_links can reference containers
		// by host-global name: volumes_from: [container:victim] mounts
		// another tenant's volumes, external_links joins their container.
		// Same-stack service references stay allowed (espocrm, forgejo).
		if _, ok := svc["external_links"]; ok {
			return fmt.Errorf("compose service %q external_links is not supported", name)
		}
		for _, key := range []string{"volumes_from", "links"} {
			for _, ref := range composeFileRefs(svc[key]) {
				refName := strings.SplitN(ref, ":", 2)[0]
				if _, ok := services[refName]; !ok {
					return fmt.Errorf("compose service %q %s %q must reference a service in the same stack", name, key, ref)
				}
			}
		}
		stripTraefikLabels(svc, name == target || routed[name], labelScope(opts))
		services[name] = svc
	}
	for _, section := range []string{"volumes", "configs", "secrets"} {
		entries, _ := doc[section].(map[string]any)
		for key, entryAny := range entries {
			entry, ok := entryAny.(map[string]any)
			if !ok {
				continue
			}
			delete(entry, "external")
			delete(entry, "name")
			// Ownership labels on top-level objects are host-global:
			// a tenant volume/network labelled dockfin.* or
			// com.docker.compose.* spoofs another resource's identity
			// for prune/backup scoping.
			if labels, ok := entry["labels"].(map[string]any); ok {
				for k := range labels {
					lk := strings.ToLower(strings.TrimSpace(k))
					if strings.HasPrefix(lk, "dockfin.") || strings.HasPrefix(lk, "com.docker.compose.") || strings.HasPrefix(lk, "coolify.") {
						delete(labels, k)
					}
				}
				entry["labels"] = labels
			}
			if section == "volumes" {
				// driver_opts bind escape: a named volume with the
				// local driver and type=none/o=bind/device=/etc is a
				// host bind mount that bypasses every volume-source
				// guard. NFS/CIFS driver_opts (addr=...) stay allowed.
				if err := checkVolumeDriverOpts(key, entry); err != nil {
					return err
				}
			}
			if section != "volumes" {
				// configs/secrets file: mounts a host file into the
				// container; environment: copies a host env var.
				// Either reads control-plane/other-tenant material
				// (e.g. /data/dockfin/.env) without privileged mode.
				if f, _ := entry["file"].(string); f != "" && !safeComposeRelPath(f) {
					return fmt.Errorf("compose %s %q file %q must stay inside the stack directory", section, key, f)
				}
				if _, ok := entry["environment"]; ok {
					return fmt.Errorf("compose %s %q environment source is not supported", section, key)
				}
			}
			entries[key] = entry
		}
	}
	networks, _ := doc["networks"].(map[string]any)
	for key, entryAny := range networks {
		entry, ok := entryAny.(map[string]any)
		if !ok {
			continue
		}
		_, external := entry["external"]
		delete(entry, "external")
		if labels, ok := entry["labels"].(map[string]any); ok {
			for k := range labels {
				lk := strings.ToLower(strings.TrimSpace(k))
				if strings.HasPrefix(lk, "dockfin.") || strings.HasPrefix(lk, "com.docker.compose.") || strings.HasPrefix(lk, "coolify.") {
					delete(labels, k)
				}
			}
			entry["labels"] = labels
		}
		// driver_opts can pin the bridge name / host interface
		// (com.docker.network.bridge.name=docker0) and claim host
		// networking identity; tenant stacks do not need it.
		delete(entry, "driver_opts")
		delete(entry, "ipam")
		// A fixed network name is kept when it is stack-local intent
		// (appwrite's "runtimes", which its executor looks up by name),
		// but never when it aliases a Dockfin-managed network: the
		// shared proxy/ingress network, any per-environment internal
		// network (dockfin-env-<uuid> — fixing that name would join
		// another tenant's environment), a compose stack project
		// network, the project default network, or an external network.
		if name, _ := entry["name"].(string); external || key == "default" ||
			name == "default" || proxy.IsManagedNetworkName(name) ||
			proxy.IsManagedNetworkName(key) ||
			(opts.Network != "" && name == opts.Network) ||
			(opts.InternalNetwork != "" && name == opts.InternalNetwork) {
			delete(entry, "name")
		}
		networks[key] = entry
	}
	return nil
}

// checkVolumeDriverOpts rejects local-driver bind volumes: with
// type=none, o=bind and device=<host path> a "named" volume mounts an
// arbitrary host directory, escaping the stack without privileged mode
// or an explicit bind mount (which preview/trusted guards inspect).
func checkVolumeDriverOpts(key string, entry map[string]any) error {
	opts, ok := entry["driver_opts"].(map[string]any)
	if !ok {
		return nil
	}
	get := func(k string) string {
		v, _ := opts[k].(string)
		return strings.ToLower(strings.TrimSpace(v))
	}
	device, _ := opts["device"].(string)
	device = strings.TrimSpace(device)
	bindish := get("type") == "none" || strings.Contains(get("o"), "bind")
	if bindish && device != "" {
		return fmt.Errorf("compose volume %q driver_opts bind device %q is not supported", key, device)
	}
	if strings.HasPrefix(device, "/") || strings.HasPrefix(device, "~") || strings.Contains(device, "..") {
		if get("type") == "" || get("type") == "none" || get("type") == "bind" {
			return fmt.Errorf("compose volume %q driver_opts device %q must not be a host path", key, device)
		}
	}
	return nil
}

// safeComposeRelPath reports whether a compose file reference stays
// inside the stack directory: relative, no .. segment, no ~, and no
// $ interpolation (which would expand from the host compose process
// environment / env file at deploy time).
func safeComposeRelPath(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || strings.HasPrefix(v, "/") || strings.HasPrefix(v, "~") ||
		strings.ContainsAny(v, "$\n\r\x00") {
		return false
	}
	for _, seg := range strings.Split(v, "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}

var reservedNetworkAliases = map[string]bool{
	"dockfin": true, "dockfin-proxy": true, "dockfin-maintenance": true,
	"dockfin-updater": true, "dockfin-postgres": true, "traefik": true,
	"caddy": true, "localhost": true,
	// Panel-stack service names on the shared/default networks: a
	// tenant aliasing one of these impersonates the control plane's
	// database/cache/updater for anything resolving the name.
	"postgres": true, "redis": true, "sentinel": true,
	"dockfin-redis": true, "dockfin-sentinel": true, "dockfin-db": true,
	"dockfin-cloudflared": true, "dockfin-buildkit": true,
}

// sanitizeServicePaths rejects compose features that read host files or
// claim managed network identities without needing privileged mode:
// env_file/label_file/build contexts and config files outside the stack
// directory, build ssh (host agent), and per-network aliases/IP/MAC
// claims on the shared/environment networks.
func sanitizeServicePaths(name string, svc map[string]any) error {
	if _, ok := svc["label_file"]; ok {
		// Labels from a file never pass stripTraefikLabels.
		return fmt.Errorf("compose service %q label_file is not supported", name)
	}
	switch ef := svc["env_file"].(type) {
	case string:
		if !safeComposeRelPath(ef) {
			return fmt.Errorf("compose service %q env_file %q must stay inside the stack directory", name, ef)
		}
	case []any:
		for _, item := range ef {
			path := ""
			switch it := item.(type) {
			case string:
				path = it
			case map[string]any:
				path, _ = it["path"].(string)
			}
			if path == "" || !safeComposeRelPath(path) {
				return fmt.Errorf("compose service %q env_file %q must stay inside the stack directory", name, path)
			}
		}
	}
	if buildStr, ok := svc["build"].(string); ok {
		// Short form `build: <context>` is a context path/URL exactly
		// like build.context; it must not bypass the stack check
		// (build: /etc, build: ../other-tenant, build: git@...).
		v := strings.TrimSpace(buildStr)
		if v != "" && ((!safeComposeRelPath(v) &&
			!strings.HasPrefix(v, "https://") && !strings.HasPrefix(v, "git://")) ||
			strings.Contains(v, "@") || strings.HasPrefix(v, "ssh://")) {
			// git@host:path / ssh:// contexts would build with the
			// host's SSH identity; https/git remote contexts stay.
			return fmt.Errorf("compose service %q build context %q must stay inside the stack directory", name, v)
		}
	}
	if build, ok := svc["build"].(map[string]any); ok {
		for _, field := range []string{"context", "dockerfile"} {
			if v, _ := build[field].(string); v != "" && (!safeComposeRelPath(v) ||
				(field == "context" && (strings.Contains(v, "@") || strings.HasPrefix(v, "ssh://")))) {
				// A remote git context is a URL, not a host path;
				// ssh forms would use the host's SSH identity.
				if field == "context" && (strings.HasPrefix(v, "https://") || strings.HasPrefix(v, "git://")) && !strings.Contains(v, "@") {
					continue
				}
				return fmt.Errorf("compose service %q build %s %q must stay inside the stack directory", name, field, v)
			}
		}
		if _, ok := build["ssh"]; ok {
			return fmt.Errorf("compose service %q build ssh is not supported", name)
		}
		if netMode, _ := build["network"].(string); netMode != "" {
			m := strings.ToLower(strings.TrimSpace(netMode))
			if m != "default" && m != "none" && !strings.HasPrefix(m, "service:") {
				return fmt.Errorf("compose service %q build network %q is not supported", name, netMode)
			}
		}
		switch ac := build["additional_contexts"].(type) {
		case map[string]any:
			for k, v := range ac {
				if vs, _ := v.(string); vs != "" && !safeComposeRelPath(vs) &&
					!strings.HasPrefix(vs, "docker-image://") {
					return fmt.Errorf("compose service %q build additional_contexts %q must stay inside the stack directory", name, k)
				}
			}
		case []any:
			// List form: ["name=path", ...] — same host-path risk.
			for _, item := range ac {
				vs, _ := item.(string)
				if _, path, ok := strings.Cut(vs, "="); ok {
					vs = path
				}
				vs = strings.TrimSpace(vs)
				if vs != "" && !safeComposeRelPath(vs) &&
					!strings.HasPrefix(vs, "docker-image://") {
					return fmt.Errorf("compose service %q build additional_contexts %q must stay inside the stack directory", name, vs)
				}
			}
		}
		if secrets, ok := build["secrets"].([]any); ok {
			for _, item := range secrets {
				if m, ok := item.(map[string]any); ok {
					if f, _ := m["file"].(string); f != "" && !safeComposeRelPath(f) {
						return fmt.Errorf("compose service %q build secret file %q must stay inside the stack directory", name, f)
					}
					if _, ok := m["env"]; ok {
						return fmt.Errorf("compose service %q build secret env source is not supported", name)
					}
				}
			}
		}
	}
	if nets, ok := svc["networks"].(map[string]any); ok {
		for netName, cfgAny := range nets {
			cfg, ok := cfgAny.(map[string]any)
			if !ok {
				continue
			}
			// Fixed IP/MAC on a shared network can claim the proxy's
			// or panel's address; aliases can claim their DNS names.
			delete(cfg, "ipv4_address")
			delete(cfg, "ipv6_address")
			delete(cfg, "mac_address")
			if aliases, ok := cfg["aliases"].([]any); ok {
				kept := aliases[:0]
				for _, a := range aliases {
					if as, ok := a.(string); ok && reservedNetworkAliases[strings.ToLower(strings.TrimSpace(as))] {
						continue
					}
					kept = append(kept, a)
				}
				cfg["aliases"] = kept
			}
			nets[netName] = cfg
		}
		svc["networks"] = nets
	}
	delete(svc, "mac_address")
	if hosts, ok := svc["extra_hosts"].([]any); ok {
		kept := hosts[:0]
		for _, h := range hosts {
			if hs, ok := h.(string); ok {
				host, _, _ := strings.Cut(hs, ":")
				if reservedNetworkAliases[strings.ToLower(strings.TrimSpace(host))] {
					continue
				}
			}
			kept = append(kept, h)
		}
		svc["extra_hosts"] = kept
	}
	return nil
}

var reTraefikEntrypointsLabel = regexp.MustCompile(`^traefik\.(tcp|udp)\.routers\.[^.]+\.entrypoints$`)

// labelScope is the per-resource prefix Traefik object names must
// carry: router/middleware names are global in Traefik, so an
// unscoped name (mosquitto's "mqtt") collides across tenants and
// lets one tenant rewrite another's router.
func labelScope(opts PrepareOpts) string {
	base := strings.TrimSpace(opts.RouterName)
	if base == "" {
		base = strings.TrimSpace(opts.ServiceID)
	}
	return sanitizeRouter(base)
}

// scopeEntrypointsKey rewrites traefik.tcp.routers.<name>.entrypoints
// to carry the resource scope: traefik.tcp.routers.<scope>-<name>.entrypoints.
func scopeEntrypointsKey(key, scope string) string {
	parts := strings.Split(key, ".")
	if len(parts) != 5 || scope == "" {
		return key
	}
	name := parts[3]
	if name == scope || strings.HasPrefix(name, scope+"-") {
		return key
	}
	parts[3] = scope + "-" + name
	return strings.Join(parts, ".")
}

// stripTraefikLabels drops user-supplied traefik.* labels from a service
// (and its swarm deploy.labels). On the proxy service, tcp/udp router
// entrypoints labels are preserved for templates like mosquitto, with
// the router name scoped to this resource.
func stripTraefikLabels(svc map[string]any, isTarget bool, scope string) {
	keep := func(key string) bool {
		k := strings.ToLower(strings.TrimSpace(key))
		// Caddy site labels (incl. indexed caddy_0 groups) claim
		// hostnames on a Caddy proxy exactly like traefik routers do;
		// dockfin./compose ownership labels claim another resource's
		// identity for logs/terminal/prune scoping.
		if k == "caddy" || strings.HasPrefix(k, "caddy.") || strings.HasPrefix(k, "caddy_") ||
			strings.HasPrefix(k, "dockfin.") || strings.HasPrefix(k, "com.docker.compose.") ||
			strings.HasPrefix(k, "coolify.") {
			return false
		}
		if !strings.HasPrefix(k, "traefik.") {
			return true
		}
		return isTarget && reTraefikEntrypointsLabel.MatchString(k)
	}
	rewrite := func(key string) string {
		k := strings.ToLower(strings.TrimSpace(key))
		if reTraefikEntrypointsLabel.MatchString(k) {
			return scopeEntrypointsKey(k, scope)
		}
		return key
	}
	filter := func(labels any) any {
		switch cur := labels.(type) {
		case map[string]any:
			out := map[string]any{}
			for k, v := range cur {
				if keep(k) {
					out[rewrite(k)] = v
				}
			}
			return out
		case []any:
			out := make([]any, 0, len(cur))
			for _, item := range cur {
				s, ok := item.(string)
				if ok {
					key := s
					val := ""
					if i := strings.IndexByte(s, '='); i > 0 {
						key = s[:i]
						val = s[i:]
					}
					if !keep(strings.TrimSpace(key)) {
						continue
					}
					item = rewrite(strings.TrimSpace(key)) + val
				}
				out = append(out, item)
			}
			return out
		default:
			return labels
		}
	}
	if labels, ok := svc["labels"]; ok {
		svc["labels"] = filter(labels)
	}
	if deploy, ok := svc["deploy"].(map[string]any); ok {
		if labels, ok := deploy["labels"]; ok {
			deploy["labels"] = filter(labels)
			svc["deploy"] = deploy
		}
	}
}

func collectAndGenerateMagic(doc map[string]any, opts PrepareOpts) map[string]string {
	// Scan the parsed document, not the raw text: a magic key mentioned
	// only in a comment must not generate a secret and persist it into
	// every service's environment.
	keys := map[string]struct{}{}
	var scan func(v any)
	scan = func(v any) {
		switch t := v.(type) {
		case string:
			for _, m := range reMagicKey.FindAllString(t, -1) {
				keys[m] = struct{}{}
			}
		case map[string]any:
			for k, val := range t {
				scan(k)
				scan(val)
			}
		case []any:
			for _, item := range t {
				scan(item)
			}
		}
	}
	scan(doc)

	baseURL := strings.TrimRight(opts.BaseURL, "/")
	if baseURL == "" {
		baseURL = "http://127.0.0.1"
	}
	fqdn := proxy.HostFromDomainEntry(baseURL)
	if fqdn == "" {
		fqdn = "127.0.0.1"
	}

	// Per-unit routes: each SERVICE_URL_*/FQDN_* key resolves to its own
	// unit's public URL/host instead of the single stack BaseURL.
	routes := resolveUnitRoutes(doc, opts)
	declaredIn := map[string][]string{}
	if len(routes) > 1 {
		if svcs, _ := doc["services"].(map[string]any); svcs != nil {
			for unit, svcAny := range svcs {
				found := map[string]bool{}
				var scanUnit func(v any)
				scanUnit = func(v any) {
					switch t := v.(type) {
					case string:
						for _, m := range reMagicKey.FindAllString(t, -1) {
							found[m] = true
						}
					case map[string]any:
						for k, val := range t {
							scanUnit(k)
							scanUnit(val)
						}
					case []any:
						for _, item := range t {
							scanUnit(item)
						}
					}
				}
				scanUnit(svcAny)
				for k := range found {
					declaredIn[k] = append(declaredIn[k], unit)
				}
			}
		}
	}
	domainValue := func(key string) (string, string) {
		if r := magicRouteForKey(key, routes, declaredIn); r != nil {
			return r.baseURL, r.fqdn
		}
		return baseURL, fqdn
	}

	env := map[string]string{}
	reuse := opts.ExistingEnv
	if reuse == nil {
		reuse = map[string]string{}
	}

	for key := range keys {
		// Domain keys always follow this prepare's BaseURL — never sticky-reuse
		// stale SERVICE_URL_*/FQDN_* from ExistingEnv (Domains / preferURL set BaseURL).
		isDomainKey := strings.HasPrefix(key, "SERVICE_URL_") || strings.HasPrefix(key, "SERVICE_FQDN_")
		if !isDomainKey {
			if v := strings.TrimSpace(reuse[key]); v != "" {
				env[key] = v
				continue
			}
		}
		switch {
		case strings.HasPrefix(key, "SERVICE_PASSWORD_"):
			env[key] = randomAlnum(passwordMagicLength(key))
		case strings.HasPrefix(key, "SERVICE_USER_"):
			suffix := strings.ToLower(strings.TrimPrefix(key, "SERVICE_USER_"))
			suffix = strings.ReplaceAll(suffix, "_", "")
			if len(suffix) > 12 {
				suffix = suffix[:12]
			}
			if suffix == "" {
				suffix = "user"
			}
			env[key] = suffix
		case strings.HasPrefix(key, "SERVICE_URL_"):
			env[key], _ = domainValue(key)
		case strings.HasPrefix(key, "SERVICE_FQDN_"):
			_, env[key] = domainValue(key)
		case strings.HasPrefix(key, "SERVICE_BASE64_"):
			// SERVICE_BASE64_64_X must really be 64 characters; templates
			// use it for app keys that validate secret length.
			n := magicLength(key, "SERVICE_BASE64_", 24)
			raw := randomBytes((n*6 + 7) / 8)
			env[key] = base64.RawStdEncoding.EncodeToString(raw)[:n]
		case strings.HasPrefix(key, "SERVICE_HEX_"):
			// SERVICE_HEX_64_X is 64 hex chars (32 bytes), _32_ is 32.
			n := magicLength(key, "SERVICE_HEX_", 32)
			env[key] = hex.EncodeToString(randomBytes((n + 1) / 2))[:n]
		}
	}

	// Coolify: SERVICE_URL_APP_3000 also implies SERVICE_URL_APP / SERVICE_FQDN_APP(_3000).
	for key := range keys {
		if !strings.HasPrefix(key, "SERVICE_URL_") && !strings.HasPrefix(key, "SERVICE_FQDN_") {
			continue
		}
		name, port, hasPort := parseServiceURLNamePort(key)
		if name == "" {
			continue
		}
		u, h := domainValue(key)
		ensureMagicPair(env, name, "", u, h)
		if hasPort {
			ensureMagicPair(env, name, port, u, h)
		}
	}

	// Distinct per-unit pairs, so ${SERVICE_URL_API} / ${SERVICE_FQDN_WEB}
	// expand to that unit's own host even when the template never declared
	// them. Declared keys above already carry the same values.
	for _, r := range routes {
		suffix := unitMagicSuffix(r.Unit)
		if suffix == "" {
			continue
		}
		// Set-if-absent: declared keys already resolved through
		// domainValue, and two units whose names collapse to one
		// suffix (api-server vs api_server) or one unit routed on the
		// same port to two hosts must not silently overwrite each
		// other's URL — first route wins deterministically.
		ensureMagicPair(env, suffix, "", r.baseURL, r.fqdn)
		if r.port != "" {
			ensureMagicPair(env, suffix, r.port, r.baseURL, r.fqdn)
		}
	}

	// Coolify uses http:// for sslip magic domains. n8n's template defaults
	// N8N_PROTOCOL to https which breaks secure cookies on HTTP — align protocol.
	if strings.HasPrefix(strings.ToLower(baseURL), "http://") {
		env["N8N_PROTOCOL"] = "http"
		env["N8N_SECURE_COOKIE"] = "false"
	}
	return env
}

func ensureMagicPair(env map[string]string, name, port, baseURL, fqdn string) {
	suffix := name
	if port != "" {
		suffix = name + "_" + port
	}
	urlKey := "SERVICE_URL_" + suffix
	fqKey := "SERVICE_FQDN_" + suffix
	if _, ok := env[urlKey]; !ok {
		env[urlKey] = baseURL
	}
	if _, ok := env[fqKey]; !ok {
		env[fqKey] = fqdn
	}
}

// parseServiceURLNamePort mirrors Coolify parseServiceEnvironmentVariable.
// SERVICE_URL_APP_3000 → name=APP, port=3000; SERVICE_URL_MY_APP → name=MY_APP.
func parseServiceURLNamePort(key string) (name, port string, hasPort bool) {
	var rest string
	switch {
	case strings.HasPrefix(key, "SERVICE_URL_"):
		rest = strings.TrimPrefix(key, "SERVICE_URL_")
	case strings.HasPrefix(key, "SERVICE_FQDN_"):
		rest = strings.TrimPrefix(key, "SERVICE_FQDN_")
	default:
		return "", "", false
	}
	if rest == "" {
		return "", "", false
	}
	i := strings.LastIndexByte(rest, '_')
	if i > 0 {
		last := rest[i+1:]
		if isAllDigits(last) {
			return rest[:i], last, true
		}
	}
	return rest, "", false
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// DetectProxyPort returns the container port for Traefik.
// Order: explicit opts → Coolify `# port:` metadata → SERVICE_URL_*_PORT suffix →
// published/expose targets in compose → "80".
// validPort reports whether s is a usable TCP/UDP port number. A port
// string ends up in a Traefik label, so anything else must not pass through.
func validPort(s string) bool {
	if !isAllDigits(s) {
		return false
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}

func DetectProxyPort(raw, explicit string) string {
	if p := strings.TrimSpace(explicit); validPort(p) {
		return p
	}
	if m := regexp.MustCompile(`(?m)^#\s*port:\s*(\d+)\s*$`).FindStringSubmatch(raw); len(m) == 2 && validPort(m[1]) {
		return m[1]
	}
	// Legacy Coolify keys with port suffix (SERVICE_URL_N8N_5678).
	re := regexp.MustCompile(`SERVICE_(?:URL|FQDN)_[A-Z0-9_]+`)
	for _, key := range re.FindAllString(raw, -1) {
		if _, port, hasPort := parseServiceURLNamePort(key); hasPort && validPort(port) {
			return port
		}
	}
	if p := InferContainerPortFromCompose(raw); p != "" {
		return p
	}
	return "80"
}

// InferContainerPortFromCompose finds a likely HTTP container port from ports:/expose
// on the Traefik-facing service (or the first service). Used so GitHub compose apps
// work without the user setting Ports Exposes by hand.
func InferContainerPortFromCompose(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		return ""
	}
	services, _ := doc["services"].(map[string]any)
	if len(services) == 0 {
		return ""
	}
	name := pickProxyService(services)
	svc, _ := services[name].(map[string]any)
	if svc == nil {
		return ""
	}
	// Prefer explicit expose, then ports: container targets.
	for _, t := range stringListFromAny(svc["expose"]) {
		if i := strings.IndexByte(t, '/'); i >= 0 {
			t = t[:i]
		}
		if validPort(t) {
			return t
		}
	}
	targets := portMappingTargets(svc["ports"])
	for _, t := range targets {
		if i := strings.IndexByte(t, '/'); i >= 0 {
			t = t[:i]
		}
		if validPort(t) {
			return t
		}
	}
	return ""
}

// DetectProxyPortForGitCompose resolves the Traefik container port for Git compose apps.
// Non-empty portsExposes is an explicit override; otherwise compose metadata / ports: win.
func DetectProxyPortForGitCompose(raw, portsExposes string) string {
	if p := strings.TrimSpace(portsExposes); p != "" {
		parts := strings.FieldsFunc(p, func(r rune) bool {
			return r == ',' || r == ' ' || r == ';'
		})
		if len(parts) > 0 {
			p := strings.TrimSpace(parts[0])
			if i := strings.IndexByte(p, '/'); i >= 0 {
				p = p[:i]
			}
			if validPort(p) {
				return p
			}
		}
	}
	return DetectProxyPort(raw, "")
}

// CoolifyEnvForUI returns the Coolify-style env set shown in Environment Variables:
// passwords/users/hex/base64 referenced in the template, plus SERVICE_URL/FQDN pairs
// for each domain key declared in compose environment (WordPress → SERVICE_URL_WORDPRESS
// + SERVICE_FQDN_WORDPRESS). Keys that only appear inside ${...} substitutions are
// companions for baking and are not listed in the UI.
func CoolifyEnvForUI(raw string, env map[string]string) map[string]string {
	declared := map[string]struct{}{}
	for _, m := range reMagicKey.FindAllString(raw, -1) {
		declared[m] = struct{}{}
	}
	envDeclared := domainKeysDeclaredInEnvironment(raw)
	out := map[string]string{}
	for key := range declared {
		switch {
		case strings.HasPrefix(key, "SERVICE_PASSWORD_"),
			strings.HasPrefix(key, "SERVICE_USER_"),
			strings.HasPrefix(key, "SERVICE_BASE64_"),
			strings.HasPrefix(key, "SERVICE_HEX_"):
			if v := strings.TrimSpace(env[key]); v != "" {
				out[key] = v
			}
		case strings.HasPrefix(key, "SERVICE_URL_"), strings.HasPrefix(key, "SERVICE_FQDN_"):
			if len(envDeclared) > 0 {
				if _, ok := envDeclared[key]; !ok {
					continue
				}
			}
			name, port, hasPort := parseServiceURLNamePort(key)
			if name == "" {
				continue
			}
			suffix := name
			if hasPort {
				suffix = name + "_" + port
			}
			uk := "SERVICE_URL_" + suffix
			fk := "SERVICE_FQDN_" + suffix
			if v := strings.TrimSpace(env[uk]); v != "" {
				out[uk] = v
			}
			if v := strings.TrimSpace(env[fk]); v != "" {
				out[fk] = v
			}
		}
	}
	return out
}

// domainKeysDeclaredInEnvironment finds SERVICE_URL_/FQDN_ keys listed under
// environment: (bare or KEY=...), not merely referenced via ${SERVICE_URL_*}.
func domainKeysDeclaredInEnvironment(raw string) map[string]struct{} {
	out := map[string]struct{}{}
	// List style: - SERVICE_URL_APP / - SERVICE_URL_APP=...
	reList := regexp.MustCompile(`(?m)^\s*-\s*(SERVICE_(?:URL|FQDN)_[A-Z0-9_]+)\b`)
	for _, m := range reList.FindAllStringSubmatch(raw, -1) {
		out[m[1]] = struct{}{}
	}
	// Map style: SERVICE_URL_APP: ...
	reMap := regexp.MustCompile(`(?m)^\s*(SERVICE_(?:URL|FQDN)_[A-Z0-9_]+)\s*:`)
	for _, m := range reMap.FindAllStringSubmatch(raw, -1) {
		out[m[1]] = struct{}{}
	}
	return out
}

// composeEscape makes a literal value safe to embed in prepared compose:
// Docker Compose interpolates $VAR in the file, and $$ is a literal dollar.
// Without this, a reused magic secret containing $ would be re-expanded
// from the host/.env environment at deploy time.
func composeEscape(v string) string {
	return strings.ReplaceAll(v, "$", "$$")
}

// ExtractMagicEnv pulls already-expanded SERVICE_* values from prepared compose YAML text.
func ExtractMagicEnv(compose string) map[string]string {
	out := map[string]string{}
	re := regexp.MustCompile(`(?m)(SERVICE_(?:PASSWORD|USER|BASE64|HEX|URL|FQDN)_[A-Z0-9_]+)=([^\s"']+)`)
	for _, m := range re.FindAllStringSubmatch(compose, -1) {
		if len(m) == 3 {
			out[m[1]] = strings.ReplaceAll(m[2], "$$", "$")
		}
	}
	reQ := regexp.MustCompile(`(?m)(SERVICE_(?:PASSWORD|USER|BASE64|HEX|URL|FQDN)_[A-Z0-9_]+)="([^"]*)"`)
	for _, m := range reQ.FindAllStringSubmatch(compose, -1) {
		if len(m) == 3 {
			out[m[1]] = strings.ReplaceAll(m[2], "$$", "$")
		}
	}
	return out
}

func expandMagicInDoc(doc map[string]any, env map[string]string) {
	services, _ := doc["services"].(map[string]any)
	if services == nil {
		return
	}
	for name, svcAny := range services {
		svc, ok := svcAny.(map[string]any)
		if !ok {
			continue
		}
		if envAny, ok := svc["environment"]; ok {
			svc["environment"] = expandEnvironment(envAny, env)
		}
		walkSubstitute(svc, env)
		services[name] = svc
	}
	doc["services"] = services

	// Coolify also substitutes magic vars inside top-level compose configs.
	// The same applies to volume/network/secret definitions and their keys,
	// so a definition named $SERVICE_USER_APP-data matches its mount.
	for _, section := range []string{"configs", "secrets", "volumes", "networks"} {
		entries, ok := doc[section].(map[string]any)
		if !ok {
			continue
		}
		out := make(map[string]any, len(entries))
		for name, entryAny := range entries {
			if entry, ok := entryAny.(map[string]any); ok {
				walkSubstitute(entry, env)
				entryAny = entry
			} else if s, ok := entryAny.(string); ok {
				entryAny = substituteMagic(s, env)
			}
			out[substituteMagic(name, env)] = entryAny
		}
		doc[section] = out
	}
}

// persistMagicSecrets keeps Coolify SERVICE_* values (passwords + URL/FQDN pairs)
// in compose env so redeploys can reuse them via ExtractMagicEnv.
// secrets should be CoolifyEnvForUI(...) — not every in-memory companion key.
func persistMagicSecrets(doc map[string]any, env map[string]string, secrets map[string]string) {
	if len(secrets) == 0 {
		// Fallback: passwords only (legacy callers / empty UI set).
		secrets = map[string]string{}
		for k, v := range env {
			if strings.HasPrefix(k, "SERVICE_PASSWORD_") ||
				strings.HasPrefix(k, "SERVICE_USER_") ||
				strings.HasPrefix(k, "SERVICE_BASE64_") ||
				strings.HasPrefix(k, "SERVICE_HEX_") {
				secrets[k] = v
			}
		}
	}
	if len(secrets) == 0 {
		return
	}
	services, _ := doc["services"].(map[string]any)
	if services == nil {
		return
	}
	for name, svcAny := range services {
		svc, ok := svcAny.(map[string]any)
		if !ok {
			continue
		}
		svc["environment"] = mergeSecretEnv(svc["environment"], secrets)
		services[name] = svc
	}
	doc["services"] = services
}

func mergeSecretEnv(envAny any, secrets map[string]string) any {
	keys := make([]string, 0, len(secrets))
	for k := range secrets {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	switch list := envAny.(type) {
	case []any:
		have := map[string]bool{}
		out := make([]any, 0, len(list)+len(keys))
		for _, item := range list {
			s, ok := item.(string)
			if ok {
				name := s
				if i := strings.IndexByte(s, '='); i > 0 {
					name = s[:i]
				}
				if _, isSecret := secrets[name]; isSecret {
					have[name] = true
					out = append(out, name+"="+composeEscape(secrets[name]))
					continue
				}
			}
			out = append(out, item)
		}
		for _, k := range keys {
			if !have[k] {
				out = append(out, k+"="+composeEscape(secrets[k]))
			}
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, v := range list {
			out[k] = v
		}
		for _, k := range keys {
			out[k] = composeEscape(secrets[k])
		}
		return out
	case nil:
		out := make([]any, 0, len(keys))
		for _, k := range keys {
			out = append(out, k+"="+composeEscape(secrets[k]))
		}
		return out
	default:
		return envAny
	}
}

func expandEnvironment(envAny any, magic map[string]string) any {
	switch list := envAny.(type) {
	case []any:
		out := make([]any, 0, len(list))
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				out = append(out, item)
				continue
			}
			s = strings.TrimSpace(s)
			// Bare Coolify magic: "- SERVICE_URL_WORDPRESS"
			if reMagicKey.MatchString(s) && !strings.Contains(s, "=") && !strings.Contains(s, "$") {
				if v, ok := magic[s]; ok {
					out = append(out, s+"="+composeEscape(v))
					continue
				}
			}
			out = append(out, substituteMagic(s, magic))
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, v := range list {
			if vs, ok := v.(string); ok {
				if reMagicKey.MatchString(vs) && !strings.Contains(vs, "$") && !strings.Contains(vs, "=") {
					if mv, ok := magic[vs]; ok {
						out[k] = composeEscape(mv)
						continue
					}
				}
				out[k] = substituteMagic(vs, magic)
			} else {
				out[k] = v
			}
		}
		return out
	default:
		return envAny
	}
}

func walkSubstitute(m map[string]any, magic map[string]string) {
	for k, v := range m {
		if k == "environment" {
			continue
		}
		switch t := v.(type) {
		case string:
			m[k] = substituteMagic(t, magic)
		case []any:
			for i, item := range t {
				if s, ok := item.(string); ok {
					t[i] = substituteMagic(s, magic)
				} else if nested, ok := item.(map[string]any); ok {
					walkSubstitute(nested, magic)
				}
			}
		case map[string]any:
			walkSubstitute(t, magic)
		}
	}
}

// substituteMagic expands $SERVICE_* / ${SERVICE_*} references. It must
// understand Compose interpolation syntax, because shipped templates use
// ${SERVICE_USER_POSTGRES:-pguser} (a plain regex left ":-pguser}" behind)
// and $$SERVICE_USER_MYSQL (escaped dollar for the container shell, which
// must stay literal). Non-magic references are left for Compose/.env.
func substituteMagic(s string, magic map[string]string) string {
	if !strings.Contains(s, "$") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != '$' {
			b.WriteByte(s[i])
			i++
			continue
		}
		// $$ is a literal dollar in Compose; copy it untouched so the
		// container still sees $SERVICE_... for its own shell.
		if i+1 < len(s) && s[i+1] == '$' {
			b.WriteString("$$")
			i += 2
			continue
		}
		if i+1 < len(s) && s[i+1] == '{' {
			content, end, ok := extractBalancedBraceContent(s, i+1)
			if !ok {
				b.WriteByte(s[i])
				i++
				continue
			}
			name, op, def, hasOp := splitComposeVarOperator(strings.TrimSpace(content))
			name = strings.TrimSpace(name)
			v, isMagic := magic[name]
			if !isMagic || !reMagicKey.MatchString(name) || reMagicKey.FindString(name) != name {
				// Non-magic variable: leave it for Compose/.env, but still
				// expand magic references nested in its default/alternate
				// (${PASSWORD:-$SERVICE_PASSWORD_X}), which Compose would
				// otherwise resolve from the shell env, not the magic env.
				if hasOp {
					b.WriteString("${" + name + op + substituteMagic(def, magic) + "}")
				} else {
					b.WriteString(s[i:end])
				}
				i = end
				continue
			}
			switch {
			case !hasOp:
				b.WriteString(composeEscape(v))
			case op == ":+" || op == "+":
				// Magic values are always set and non-empty, so the
				// alternate is used. It may itself contain references.
				b.WriteString(substituteMagic(def, magic))
			default:
				// :- - :? ? := = : the generated value wins.
				b.WriteString(composeEscape(v))
			}
			i = end
			continue
		}
		if i+1 < len(s) && isEnvIdentStart(s[i+1]) {
			j := i + 1
			for j < len(s) && isEnvIdentByte(s[j]) {
				j++
			}
			name := s[i+1 : j]
			if v, ok := magic[name]; ok && reMagicKey.FindString(name) == name {
				b.WriteString(composeEscape(v))
			} else {
				b.WriteString(s[i:j])
			}
			i = j
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// injectCompatEnv writes HTTP-compat keys into services that already reference them
// (e.g. n8n), and resolves ${N8N_PROTOCOL:-https}-style Coolify template defaults.
func injectCompatEnv(doc map[string]any, env map[string]string) {
	compat := map[string]string{}
	for _, k := range []string{"N8N_PROTOCOL", "N8N_SECURE_COOKIE"} {
		if v := strings.TrimSpace(env[k]); v != "" {
			compat[k] = v
		}
	}
	if len(compat) == 0 {
		return
	}
	services, _ := doc["services"].(map[string]any)
	if services == nil {
		return
	}
	for name, svcAny := range services {
		svc, ok := svcAny.(map[string]any)
		if !ok {
			continue
		}
		if !envMentionsKeys(svc["environment"], []string{"N8N_PROTOCOL", "N8N_EDITOR_BASE_URL", "N8N_HOST", "WEBHOOK_URL"}) {
			continue
		}
		svc["environment"] = mergeCompatEnv(svc["environment"], compat)
		services[name] = svc
	}
	doc["services"] = services
}

func envMentionsKeys(envAny any, keys []string) bool {
	has := map[string]bool{}
	switch list := envAny.(type) {
	case []any:
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				continue
			}
			name := s
			if i := strings.IndexByte(s, '='); i > 0 {
				name = s[:i]
			}
			has[name] = true
			for _, k := range keys {
				if strings.Contains(s, k) {
					has[k] = true
				}
			}
		}
	case map[string]any:
		for k := range list {
			has[k] = true
		}
	}
	for _, k := range keys {
		if has[k] {
			return true
		}
	}
	return false
}

func mergeCompatEnv(envAny any, compat map[string]string) any {
	reDefault := regexp.MustCompile(`\$\{([A-Z0-9_]+):-[^}]*\}`)
	applyLine := func(s string) string {
		s = strings.TrimSpace(s)
		if i := strings.IndexByte(s, '='); i > 0 {
			key := s[:i]
			if v, ok := compat[key]; ok {
				return key + "=" + v
			}
		}
		// N8N_PROTOCOL=${N8N_PROTOCOL:-https}
		if i := strings.IndexByte(s, '='); i > 0 {
			key, val := s[:i], s[i+1:]
			if _, ok := compat[key]; ok {
				if m := reDefault.FindStringSubmatch(val); len(m) == 2 {
					if v, ok := compat[m[1]]; ok {
						return key + "=" + v
					}
				}
			}
		}
		return reDefault.ReplaceAllStringFunc(s, func(m string) string {
			sub := reDefault.FindStringSubmatch(m)
			if len(sub) == 2 {
				if v, ok := compat[sub[1]]; ok {
					return v
				}
			}
			return m
		})
	}

	keys := make([]string, 0, len(compat))
	for k := range compat {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	switch list := envAny.(type) {
	case []any:
		have := map[string]bool{}
		out := make([]any, 0, len(list)+len(keys))
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				out = append(out, item)
				continue
			}
			s = applyLine(s)
			out = append(out, s)
			if i := strings.IndexByte(s, '='); i > 0 {
				have[s[:i]] = true
			}
		}
		for _, k := range keys {
			if !have[k] {
				out = append(out, k+"="+compat[k])
			}
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, v := range list {
			if vs, ok := v.(string); ok {
				out[k] = applyLine(k + "=" + vs)[len(k)+1:]
			} else {
				out[k] = v
			}
		}
		for _, k := range keys {
			out[k] = compat[k]
		}
		return out
	case nil:
		out := make([]any, 0, len(keys))
		for _, k := range keys {
			out = append(out, k+"="+compat[k])
		}
		return out
	default:
		return envAny
	}
}

func ensureNamedVolumes(doc map[string]any) {
	services, _ := doc["services"].(map[string]any)
	if services == nil {
		return
	}
	needed := map[string]struct{}{}
	for _, svcAny := range services {
		svc, ok := svcAny.(map[string]any)
		if !ok {
			continue
		}
		vols, ok := svc["volumes"]
		if !ok {
			continue
		}
		list, ok := vols.([]any)
		if !ok {
			continue
		}
		for _, item := range list {
			name := namedVolumeFromMount(item)
			if name != "" {
				needed[name] = struct{}{}
			}
		}
	}
	if len(needed) == 0 {
		return
	}

	volSection, _ := doc["volumes"].(map[string]any)
	if volSection == nil {
		volSection = map[string]any{}
	}
	for name := range needed {
		if _, exists := volSection[name]; !exists {
			volSection[name] = nil
		}
	}
	doc["volumes"] = volSection
}

func namedVolumeFromMount(item any) string {
	switch v := item.(type) {
	case string:
		parts := strings.SplitN(v, ":", 3)
		if len(parts) < 2 {
			return ""
		}
		src := parts[0]
		if src == "" || strings.HasPrefix(src, ".") || strings.HasPrefix(src, "/") || strings.HasPrefix(src, "~") {
			return ""
		}
		if strings.ContainsAny(src, "/\\$") {
			return ""
		}
		return src
	case map[string]any:
		typ, _ := v["type"].(string)
		if typ != "" && typ != "volume" {
			return ""
		}
		src, _ := v["source"].(string)
		if src == "" || strings.HasPrefix(src, ".") || strings.HasPrefix(src, "/") || strings.HasPrefix(src, "~") {
			return ""
		}
		if strings.ContainsAny(src, "/\\$") {
			return ""
		}
		return src
	}
	return ""
}

// ensureStackNetworks wires the two Dockfin-managed networks into a stack:
//
//   - internalNetwork (per-environment): EVERY service joins, so
//     same-environment apps/databases can reach this stack's internal
//     containers and vice versa, while other environments cannot.
//   - network (shared destination/proxy ingress): ONLY the Traefik-facing
//     service joins. Other tenants' exposed containers live there, so an
//     internal service (database, cache, worker) on it would be reachable
//     cross-tenant.
//
// All services also stay on the Compose project default network so short
// names like "postgresql" resolve inside the stack only — not to another
// project's DB on the shared dockfin network (which caused Planka 404s).
// Any other Dockfin-managed network a tenant referenced by name (another
// environment's dockfin-env-<uuid>, a stack project network, ...) is
// stripped from every service: joining it would defeat isolation.
func ensureStackNetworks(doc map[string]any, opts PrepareOpts) {
	network, internalNetwork, proxyService := opts.Network, opts.InternalNetwork, opts.ProxyService
	if network == "" && internalNetwork == "" {
		return
	}
	services, _ := doc["services"].(map[string]any)
	if services == nil {
		return
	}

	proxySvc := resolveTargetService(services, proxyService)
	// Only routed units join the shared proxy network; with no routes the
	// legacy single proxy pick joins (pre-per-unit behaviour).
	routed := routedUnits(doc, opts)
	joinsShared := func(name string) bool {
		if len(routed) == 0 {
			return name == proxySvc
		}
		return routed[name]
	}
	allowed := func(n string) bool {
		return n == "default" || n == network || n == internalNetwork ||
			!proxy.IsManagedNetworkName(n)
	}

	for name, svcAny := range services {
		svc, ok := svcAny.(map[string]any)
		if !ok {
			continue
		}
		if _, has := svc["network_mode"]; has {
			continue
		}
		// Map form carries aliases / ipv4_address / interface_name;
		// flattening it to a list silently dropped them.
		if nets, ok := svc["networks"].(map[string]any); ok {
			for n := range nets {
				if !allowed(n) {
					delete(nets, n)
				}
			}
			if _, has := nets["default"]; !has {
				nets["default"] = nil
			}
			if internalNetwork != "" {
				if _, has := nets[internalNetwork]; !has {
					nets[internalNetwork] = nil
				}
			}
			if network != "" {
				if joinsShared(name) {
					if _, has := nets[network]; !has {
						nets[network] = nil
					}
				} else {
					delete(nets, network)
				}
			}
			svc["networks"] = nets
			services[name] = svc
			continue
		}
		nets := normalizeNetworkList(svc["networks"])
		kept := nets[:0]
		for _, n := range nets {
			if ns, ok := n.(string); ok && !allowed(ns) {
				continue
			}
			kept = append(kept, n)
		}
		nets = kept
		// Always keep the project-local default network for inter-service DNS.
		nets = ensureNetworkName(nets, "default")
		if internalNetwork != "" {
			nets = ensureNetworkName(nets, internalNetwork)
		}
		if network != "" {
			if joinsShared(name) {
				nets = ensureNetworkName(nets, network)
			} else {
				nets = removeNetworkName(nets, network)
			}
		}
		svc["networks"] = nets
		services[name] = svc
	}
	doc["services"] = services

	netSection, _ := doc["networks"].(map[string]any)
	if netSection == nil {
		netSection = map[string]any{}
	}
	if _, ok := netSection["default"]; !ok {
		netSection["default"] = map[string]any{}
	}
	if network != "" {
		netSection[network] = map[string]any{"external": true}
	}
	if internalNetwork != "" {
		netSection[internalNetwork] = map[string]any{"external": true}
	}
	doc["networks"] = netSection
}

func normalizeNetworkList(v any) []any {
	switch t := v.(type) {
	case []any:
		return append([]any{}, t...)
	case map[string]any:
		out := make([]any, 0, len(t))
		for name := range t {
			out = append(out, name)
		}
		return out
	default:
		return nil
	}
}

func ensureNetworkName(nets []any, name string) []any {
	for _, n := range nets {
		if ns, ok := n.(string); ok && ns == name {
			return nets
		}
	}
	return append(nets, name)
}

func removeNetworkName(nets []any, name string) []any {
	out := make([]any, 0, len(nets))
	for _, n := range nets {
		if ns, ok := n.(string); ok && ns == name {
			continue
		}
		out = append(out, n)
	}
	return out
}

// stripPublishedPorts removes host port publications (HOST:CONTAINER) so Traefik
// can bind 80/443 without conflicts. Container ports are preserved under expose.
func stripPublishedPorts(doc map[string]any) {
	services, _ := doc["services"].(map[string]any)
	if services == nil {
		return
	}
	for name, svcAny := range services {
		svc, ok := svcAny.(map[string]any)
		if !ok {
			continue
		}
		ports := svc["ports"]
		if ports == nil {
			continue
		}
		targets := portMappingTargets(ports)
		if len(targets) == 0 {
			delete(svc, "ports")
			services[name] = svc
			continue
		}
		expose := stringListFromAny(svc["expose"])
		for _, t := range targets {
			expose = appendUniqueString(expose, t)
		}
		if len(expose) > 0 {
			out := make([]any, len(expose))
			for i, s := range expose {
				out[i] = s
			}
			svc["expose"] = out
		}
		delete(svc, "ports")
		services[name] = svc
	}
	doc["services"] = services
}

func portMappingTargets(ports any) []string {
	var out []string
	switch p := ports.(type) {
	case []any:
		for _, item := range p {
			if t := portMappingTarget(item); t != "" {
				out = appendUniqueString(out, t)
			}
		}
	case map[string]any:
		if t := portMappingTarget(p); t != "" {
			out = append(out, t)
		}
	case string:
		if t := portMappingTarget(p); t != "" {
			out = append(out, t)
		}
	case int:
		if t := portMappingTarget(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func portMappingTarget(item any) string {
	switch v := item.(type) {
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return ""
		}
		// Keep a non-TCP protocol suffix for expose (53/udp is not 53/tcp);
		// /tcp is the default and is dropped.
		proto := ""
		if i := strings.IndexByte(s, '/'); i >= 0 {
			if p := strings.ToLower(strings.TrimSpace(s[i+1:])); p == "udp" || p == "sctp" {
				proto = "/" + p
			}
			s = s[:i]
		}
		parts := strings.Split(s, ":")
		return strings.TrimSpace(parts[len(parts)-1]) + proto
	case int:
		if v > 0 {
			return fmt.Sprintf("%d", v)
		}
	case int64:
		if v > 0 {
			return fmt.Sprintf("%d", v)
		}
	case float64:
		if v > 0 {
			return fmt.Sprintf("%d", int(v))
		}
	case map[string]any:
		if t, ok := v["target"]; ok {
			target := portMappingTarget(t)
			if target != "" && !strings.Contains(target, "/") {
				if p, _ := v["protocol"].(string); p != "" {
					if p = strings.ToLower(strings.TrimSpace(p)); p == "udp" || p == "sctp" {
						target += "/" + p
					}
				}
			}
			return target
		}
	}
	return ""
}

func stringListFromAny(v any) []string {
	switch t := v.(type) {
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			s := strings.TrimSpace(fmt.Sprint(item))
			if s != "" && s != "<nil>" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return append([]string{}, t...)
	default:
		return nil
	}
}

func appendUniqueString(list []string, s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return list
	}
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

// injectProxyLabels emits one router+service per unit route on that unit
// (Traefik by default, Caddy site labels for ProxyType caddy, nothing for
// none). The primary route keeps the legacy router name; other routes get
// <base>-<unit> so existing single-domain stacks are unchanged.
func injectProxyLabels(doc map[string]any, opts PrepareOpts) {
	if strings.EqualFold(strings.TrimSpace(opts.ProxyType), "none") {
		return
	}
	services, _ := doc["services"].(map[string]any)
	if len(services) == 0 {
		return
	}
	routes := resolveUnitRoutes(doc, opts)
	for _, r := range routes {
		svc, ok := services[r.Unit].(map[string]any)
		if !ok {
			continue
		}
		var labels map[string]string
		if strings.EqualFold(strings.TrimSpace(opts.ProxyType), "caddy") {
			labels = caddyRouteLabels(r, opts)
		} else {
			labels = traefikRouteLabels(r, opts, svc)
		}
		if len(labels) == 0 {
			continue
		}
		mergeLabels(svc, labels)
		services[r.Unit] = svc
	}
	doc["services"] = services
}

func traefikRouteLabels(r resolvedRoute, opts PrepareOpts, svc map[string]any) map[string]string {
	router := r.router
	rule := proxy.TraefikHostRule(r.hosts)
	if rule == "" {
		return nil
	}
	labels := map[string]string{
		"traefik.enable": "true",
		fmt.Sprintf("traefik.http.services.%s.loadbalancer.server.port", router): r.port,
	}
	// Legacy single-route stacks also took TLS from an https BaseURL.
	useHTTPS := r.useHTTPS() || (r.primary && len(opts.Routes) == 0 && proxy.WantAutoHTTPS(opts.BaseURL))
	// Explicit router->service link: Traefik only auto-links a router
	// when the container defines exactly one service. Two domains on
	// the same unit define two services and every router 404s with
	// "cannot be linked automatically with multiple Services".
	labels[fmt.Sprintf("traefik.http.routers.%s.service", router)] = router
	if useHTTPS {
		labels[fmt.Sprintf("traefik.http.routers.%s-http.service", router)] = router
		labels[fmt.Sprintf("traefik.http.routers.%s.rule", router)] = rule
		labels[fmt.Sprintf("traefik.http.routers.%s.entrypoints", router)] = "https"
		labels[fmt.Sprintf("traefik.http.routers.%s.tls", router)] = "true"
		labels[fmt.Sprintf("traefik.http.routers.%s.tls.certresolver", router)] = "letsencrypt"
		labels[fmt.Sprintf("traefik.http.routers.%s-http.rule", router)] = rule
		labels[fmt.Sprintf("traefik.http.routers.%s-http.entrypoints", router)] = "http"
		if r.ForceHTTPS {
			labels[fmt.Sprintf("traefik.http.routers.%s-http.middlewares", router)] = router + "-redirect"
			labels[fmt.Sprintf("traefik.http.middlewares.%s-redirect.redirectscheme.scheme", router)] = "https"
			labels[fmt.Sprintf("traefik.http.middlewares.%s-redirect.redirectscheme.permanent", router)] = "true"
		}
	} else {
		labels[fmt.Sprintf("traefik.http.routers.%s.rule", router)] = rule
		labels[fmt.Sprintf("traefik.http.routers.%s.entrypoints", router)] = "http"
	}
	// A network_mode service is not attached to the proxy network;
	// pointing Traefik at it would make the router unroutable. Prefer the
	// shared ingress network; when the stack is environment-only (no
	// shared network), point Traefik at the environment network — the
	// proxy joins it via EnsureProxyJoinedResourceNetworks.
	labelNetwork := opts.Network
	if labelNetwork == "" {
		labelNetwork = opts.InternalNetwork
	}
	if labelNetwork != "" {
		if _, hasMode := svc["network_mode"]; !hasMode {
			labels["traefik.docker.network"] = labelNetwork
		}
	}
	addMW := func(mw string) {
		key := fmt.Sprintf("traefik.http.routers.%s.middlewares", router)
		if existing := labels[key]; existing != "" && !strings.Contains(existing, mw) {
			labels[key] = existing + "," + mw
		} else if labels[key] == "" {
			labels[key] = mw
		}
	}
	// Basic auth is resource-wide: every routed unit is protected, not
	// just the primary.
	if users := strings.TrimSpace(opts.BasicAuthUsers); users != "" {
		mw := router + "-basicauth"
		labels[fmt.Sprintf("traefik.http.middlewares.%s.basicauth.users", mw)] = users
		addMW(mw)
	}
	if (r.Redirect == "www" || r.Redirect == "non-www") && !proxy.IsMagicDomainHost(r.fqdn) {
		var mw, regex, replacement string
		if r.Redirect == "www" {
			mw = router + "-to-www"
			regex = `^(http|https)://(?:www\.)?(.+)`
			replacement = `${1}://www.${2}`
		} else {
			mw = router + "-to-non-www"
			regex = `^(http|https)://www\.(.+)`
			replacement = `${1}://${2}`
		}
		labels[fmt.Sprintf("traefik.http.middlewares.%s.redirectregex.regex", mw)] = regex
		labels[fmt.Sprintf("traefik.http.middlewares.%s.redirectregex.replacement", mw)] = replacement
		perm := "false"
		if r.RedirectPermanent {
			perm = "true"
		}
		labels[fmt.Sprintf("traefik.http.middlewares.%s.redirectregex.permanent", mw)] = perm
		addMW(mw)
	}
	if r.NoIndex {
		mw := router + "-noindex"
		labels[fmt.Sprintf("traefik.http.middlewares.%s.headers.customresponseheaders.X-Robots-Tag", mw)] = "noindex, nofollow"
		addMW(mw)
	}
	// Custom labels stay on the primary route only: duplicating a
	// middleware definition across containers can conflict in Traefik.
	if r.primary {
		for _, raw := range opts.ExtraLabels {
			raw = strings.TrimSpace(raw)
			if raw == "" || !strings.Contains(raw, "=") {
				continue
			}
			i := strings.IndexByte(raw, '=')
			k := strings.TrimSpace(raw[:i])
			v := strings.TrimSpace(raw[i+1:])
			if k != "" && extraLabelAllowed(k, router) {
				labels[k] = v
			}
		}
	}
	return labels
}

func caddyRouteLabels(r resolvedRoute, opts PrepareOpts) map[string]string {
	// Custom hosts get bare site addresses (Caddy auto-HTTPS + its own
	// http->https redirect); magic hosts stay http-only. ForceHTTPS=false
	// therefore still gets TLS on Caddy, unlike Traefik's no-redirect.
	pairs := proxy.CaddyLabels(r.Unit, strings.Join(r.hosts, ","), r.port, r.useHTTPS())
	if len(pairs) == 0 {
		return nil
	}
	labels := map[string]string{}
	for _, pair := range pairs {
		if i := strings.IndexByte(pair, '='); i > 0 {
			labels[pair[:i]] = pair[i+1:]
		}
	}
	// Directives must land in the same label group(s) as the site
	// labels: with multiple hosts CaddyLabels emits indexed groups
	// (caddy_0, caddy_1, ...) and a bare caddy.basicauth would be
	// orphaned — the route would serve without authentication.
	addDirective := func(directive string, all bool) {
		for _, pair := range proxy.CaddyDirectiveLabels(pairs, directive, all) {
			if i := strings.IndexByte(pair, '='); i > 0 {
				labels[pair[:i]] = pair[i+1:]
			}
		}
	}
	if users := strings.TrimSpace(opts.BasicAuthUsers); users != "" {
		// Traefik htpasswd form user:hash -> Caddy form "user hash".
		if i := strings.IndexByte(users, ':'); i > 0 {
			addDirective("basicauth="+users[:i]+" "+users[i+1:], true)
		}
	}
	if (r.Redirect == "www" || r.Redirect == "non-www") && !proxy.IsMagicDomainHost(r.fqdn) {
		for _, pair := range proxy.CaddyWWWRedirectLabels(r.Unit, r.fqdn, r.Redirect, r.RedirectPermanent) {
			if i := strings.IndexByte(pair, '='); i > 0 {
				// Strip the bare "caddy." prefix and re-home the
				// redirect on the primary site group.
				addDirective(strings.TrimPrefix(pair[:i], "caddy.")+"="+pair[i+1:], false)
			}
		}
	}
	if r.NoIndex {
		addDirective("header.X-Robots-Tag=noindex", true)
	}
	if r.primary {
		for _, raw := range opts.ExtraLabels {
			raw = strings.TrimSpace(raw)
			if raw == "" || !strings.Contains(raw, "=") {
				continue
			}
			i := strings.IndexByte(raw, '=')
			k := strings.TrimSpace(raw[:i])
			v := strings.TrimSpace(raw[i+1:])
			if k != "" && extraLabelAllowed(k, r.router) {
				labels[k] = v
			}
		}
	}
	return labels
}

// injectGPU adds NVIDIA GPU access on the primary web service when GPUEnabled.
// Sets both Compose Spec `gpus:` (plain `docker compose up`) and Swarm-style
// deploy.resources.reservations.devices (Coolify-compatible / swarm).
func injectGPU(doc map[string]any, opts PrepareOpts) {
	if !opts.GPUEnabled {
		return
	}
	services, _ := doc["services"].(map[string]any)
	if services == nil || len(services) == 0 {
		return
	}
	target := resolveTargetService(services, opts.ProxyService)
	if target == "" {
		return
	}
	svc, ok := services[target].(map[string]any)
	if !ok {
		return
	}
	count := opts.GPUCount
	if count <= 0 {
		count = 1
	}
	// Non-swarm compose shortcut.
	if opts.GPUCount <= 0 {
		svc["gpus"] = "all"
	} else {
		svc["gpus"] = count
	}
	device := map[string]any{
		"driver":       "nvidia",
		"capabilities": []any{"gpu"},
		"count":        count,
	}
	if opts.GPUCount <= 0 {
		device["count"] = "all"
	}
	deploy, _ := svc["deploy"].(map[string]any)
	if deploy == nil {
		deploy = map[string]any{}
	}
	resources, _ := deploy["resources"].(map[string]any)
	if resources == nil {
		resources = map[string]any{}
	}
	reservations, _ := resources["reservations"].(map[string]any)
	if reservations == nil {
		reservations = map[string]any{}
	}
	devices, _ := reservations["devices"].([]any)
	devices = append(devices, device)
	reservations["devices"] = devices
	resources["reservations"] = reservations
	deploy["resources"] = resources
	svc["deploy"] = deploy
	services[target] = svc
	doc["services"] = services
}

// injectRestartAndStopGrace applies restart policy and stop_grace_period to all services.
func injectRestartAndStopGrace(doc map[string]any, opts PrepareOpts) {
	policy := strings.TrimSpace(opts.RestartPolicy)
	grace := opts.StopGracePeriodSec
	if policy == "" && grace <= 0 {
		return
	}
	services, _ := doc["services"].(map[string]any)
	if services == nil {
		return
	}
	for name, raw := range services {
		svc, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if policy != "" {
			svc["restart"] = policy
		}
		if grace > 0 {
			svc["stop_grace_period"] = fmt.Sprintf("%ds", grace)
		}
		services[name] = svc
	}
	doc["services"] = services
}

// injectSwarmDeploy adds deploy.replicas and placement constraints on the primary service for swarm stacks.
func injectSwarmDeploy(doc map[string]any, opts PrepareOpts) {
	if opts.SwarmReplicas <= 0 && len(opts.SwarmPlacementConstraints) == 0 && !opts.SwarmWorkersOnly {
		return
	}
	services, _ := doc["services"].(map[string]any)
	if services == nil || len(services) == 0 {
		return
	}
	target := resolveTargetService(services, opts.ProxyService)
	if target == "" {
		return
	}
	svc, ok := services[target].(map[string]any)
	if !ok {
		return
	}
	deploy, _ := svc["deploy"].(map[string]any)
	if deploy == nil {
		deploy = map[string]any{}
	}
	if opts.SwarmReplicas > 0 {
		deploy["replicas"] = opts.SwarmReplicas
	}
	var constraints []any
	for _, c := range opts.SwarmPlacementConstraints {
		c = strings.TrimSpace(c)
		if c != "" {
			constraints = append(constraints, c)
		}
	}
	if opts.SwarmWorkersOnly {
		constraints = append(constraints, "node.role == worker")
	}
	if len(constraints) > 0 {
		placement, _ := deploy["placement"].(map[string]any)
		if placement == nil {
			placement = map[string]any{}
		}
		placement["constraints"] = constraints
		deploy["placement"] = placement
	}
	svc["deploy"] = deploy
	services[target] = svc
	doc["services"] = services
}

func pickProxyService(services map[string]any) string {
	// Prefer exact name matches, then prefix matches. Avoid short substrings like "web"→"webhook".
	preferred := []string{"wordpress", "ghost", "n8n", "umami", "frontend", "nginx", "caddy", "apache", "app", "web"}
	names := make([]string, 0, len(services))
	for name := range services {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, p := range preferred {
		for _, name := range names {
			if strings.EqualFold(name, p) {
				return name
			}
		}
	}
	for _, p := range preferred {
		if len(p) < 4 {
			continue
		}
		for _, name := range names {
			lower := strings.ToLower(name)
			if strings.HasPrefix(lower, p+"-") || strings.HasSuffix(lower, "-"+p) {
				return name
			}
		}
	}
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// extraLabelAllowed filters caller-supplied custom labels. They may add
// plain labels and define http middlewares, but may not define routers or
// services (that claims hostnames on the shared Traefik), toggle
// traefik.enable / docker.network, or redefine Dockfin's own generated
// middlewares (redirect, basicauth, www, noindex) for this router.
func extraLabelAllowed(key, router string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "caddy" || strings.HasPrefix(k, "caddy.") || strings.HasPrefix(k, "caddy_") ||
		strings.HasPrefix(k, "dockfin.") || strings.HasPrefix(k, "com.docker.compose.") ||
		strings.HasPrefix(k, "coolify.") {
		return false
	}
	if !strings.HasPrefix(k, "traefik.") {
		return true
	}
	key = k
	if strings.HasPrefix(key, "traefik.http.middlewares.") {
		rest := strings.TrimPrefix(key, "traefik.http.middlewares.")
		name := rest
		if i := strings.IndexByte(rest, '.'); i >= 0 {
			name = rest[:i]
		}
		// Middleware names are global in Traefik: only this resource's
		// own scoped names may be defined, never another tenant's
		// (defining a victim's -basicauth name could replace their
		// auth middleware), and never the generated ones.
		if router == "" || !strings.HasPrefix(name, router+"-") {
			return false
		}
		for _, suffix := range []string{"-redirect", "-basicauth", "-to-www", "-to-non-www", "-noindex", "-gzip", "-stripprefix"} {
			if name == router+suffix {
				return false
			}
		}
		return true
	}
	if reTraefikEntrypointsLabel.MatchString(key) {
		name := strings.Split(key, ".")[3]
		return router != "" && strings.HasPrefix(name, router+"-")
	}
	return false
}

func mergeLabels(svc map[string]any, add map[string]string) {
	existing := map[string]string{}
	switch cur := svc["labels"].(type) {
	case map[string]any:
		for k, v := range cur {
			if v == nil {
				existing[k] = ""
			} else {
				existing[k] = fmt.Sprint(v)
			}
		}
	case []any:
		for _, item := range cur {
			s, ok := item.(string)
			if !ok {
				continue
			}
			if i := strings.IndexByte(s, '='); i > 0 {
				existing[s[:i]] = s[i+1:]
			}
		}
	}
	for k, v := range add {
		existing[k] = v
	}
	out := map[string]any{}
	for k, v := range existing {
		out[k] = v
	}
	svc["labels"] = out
}

func sanitizeRouter(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "svc"
	}
	if len(out) > 48 {
		// Keep a hash of the full name so two long names sharing a
		// 48-char prefix do not collide on one Traefik router.
		sum := sha256.Sum256([]byte(s))
		out = strings.Trim(out[:39], "-_") + "-" + hex.EncodeToString(sum[:4])
	}
	return out
}

func FormatEnvFile(env map[string]string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		if !envFileKey(k) {
			continue
		}
		v := env[k]
		// Compose expands $VAR inside .env values. $$ is a literal dollar.
		v = strings.ReplaceAll(v, "$", "$$")
		if strings.ContainsAny(v, "\n\r") {
			v = strings.ReplaceAll(v, `\`, `\\`)
			v = strings.ReplaceAll(v, `"`, `\"`)
			v = strings.ReplaceAll(v, "\n", `\n`)
			v = strings.ReplaceAll(v, "\r", `\r`)
			b.WriteString(k)
			b.WriteString(`="`)
			b.WriteString(v)
			b.WriteString("\"\n")
			continue
		}
		if strings.ContainsAny(v, " \t#\"'\\") {
			b.WriteString(k)
			b.WriteByte('=')
			b.WriteByte('"')
			quoted := strings.ReplaceAll(v, `\`, `\\`)
			quoted = strings.ReplaceAll(quoted, `"`, `\"`)
			b.WriteString(quoted)
			b.WriteByte('"')
			b.WriteByte('\n')
		} else {
			b.WriteString(k)
			b.WriteByte('=')
			b.WriteString(v)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func passwordMagicLength(key string) int {
	return magicLength(key, "SERVICE_PASSWORD_", 24)
}

// magicLength reads the Coolify length segment: SERVICE_PASSWORD_64_X is
// 64 chars, SERVICE_HEX_32_X is 32. A numeric segment outside 16..128 is
// treated as part of the name (SERVICE_PASSWORD_1_APP is not a 1-char
// password) and the default length is used.
func magicLength(key, prefix string, def int) int {
	rest := strings.TrimPrefix(key, prefix)
	seg := rest
	if i := strings.IndexByte(rest, '_'); i >= 0 {
		seg = rest[:i]
	}
	if n, err := strconv.Atoi(seg); err == nil && n >= 16 && n <= 128 {
		return n
	}
	return def
}

// randomBytes fails closed: a known fallback secret must never be deployed.
func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand unavailable: %v", err))
	}
	return b
}

func randomAlnum(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	// Rejection sampling: 256 % 62 != 0, so plain modulo would bias the
	// first 8 alphabet characters.
	const limit = 256 - 256%len(alphabet)
	out := make([]byte, 0, n)
	for len(out) < n {
		for _, b := range randomBytes(n - len(out)) {
			if int(b) < limit {
				out = append(out, alphabet[int(b)%len(alphabet)])
			}
		}
	}
	return string(out)
}

// CheckPreviewComposeSafety rejects host-escaping compose features for
// public (fork) PR previews. Trusted compose authors may use
// privileged/cap_add/host mounts (shipped templates need them), but a
// fork preview is untrusted code: those features are host root.
func CheckPreviewComposeSafety(raw string) error {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		return fmt.Errorf("parse compose: %w", err)
	}
	// Top-level driver_opts: a local-driver bind volume (or a network
	// bridge-name claim) is a host escape even with clean services.
	for _, section := range []string{"volumes", "networks", "configs", "secrets"} {
		entries, _ := doc[section].(map[string]any)
		for key, entryAny := range entries {
			entry, ok := entryAny.(map[string]any)
			if !ok {
				continue
			}
			if _, ok := entry["driver_opts"]; ok {
				return fmt.Errorf("compose %s %q uses driver_opts, which is disabled for public PR previews", section, key)
			}
		}
	}
	services, _ := doc["services"].(map[string]any)
	for name, svcAny := range services {
		svc, ok := svcAny.(map[string]any)
		if !ok {
			continue
		}
		reject := func(what string) error {
			return fmt.Errorf("compose service %q uses %s, which is disabled for public PR previews", name, what)
		}
		if v, ok := svc["privileged"].(bool); ok && v {
			return reject("privileged mode")
		}
		for _, key := range []string{"cap_add", "devices", "device_cgroup_rules", "security_opt", "sysctls", "volumes_from", "external_links", "cgroup", "cgroup_parent", "runtime", "gpus"} {
			if _, ok := svc[key]; ok {
				return reject(key)
			}
		}
		for _, key := range []string{"network_mode", "pid", "ipc", "uts", "userns_mode"} {
			if v, ok := svc[key].(string); ok {
				m := strings.ToLower(strings.TrimSpace(v))
				if m == "host" || strings.HasPrefix(m, "container:") || strings.HasPrefix(m, "ns:") {
					return reject(key + ": " + v)
				}
			}
		}
		// Host bind mounts: absolute or parent-escaping volume sources,
		// and the docker socket in any form.
		volRefs := composeFileRefs(svc["volumes"])
		if vols, ok := svc["volumes"].([]any); ok {
			for _, item := range vols {
				if m, ok := item.(map[string]any); ok {
					if src, _ := m["source"].(string); src != "" {
						volRefs = append(volRefs, src)
					}
				}
			}
		}
		for _, vol := range volRefs {
			src := vol
			if i := strings.Index(vol, ":"); i >= 0 {
				src = vol[:i]
			}
			src = strings.TrimSpace(src)
			if strings.Contains(src, "docker.sock") || strings.HasPrefix(src, "/") ||
				strings.HasPrefix(src, "~") || src == ".." || strings.HasPrefix(src, "../") {
				return reject("host bind mount " + src)
			}
		}
		// GPU/device reservations under deploy.resources are the
		// swarm spelling of gpus/devices.
		if deploy, ok := svc["deploy"].(map[string]any); ok {
			if res, ok := deploy["resources"].(map[string]any); ok {
				if _, ok := res["reservations"]; ok {
					if rsv, ok := res["reservations"].(map[string]any); ok {
						if _, ok := rsv["devices"]; ok {
							return reject("deploy.resources.reservations.devices")
						}
					}
				}
			}
		}
		if buildStr, ok := svc["build"].(string); ok {
			v := strings.TrimSpace(buildStr)
			if v != "" && !safeComposeRelPath(v) &&
				!strings.HasPrefix(v, "https://") && !strings.HasPrefix(v, "git://") {
				return reject("build context outside the stack")
			}
		}
		if build, ok := svc["build"].(map[string]any); ok {
			if _, ok := build["ssh"]; ok {
				return reject("build ssh")
			}
			if v, ok := build["network"].(string); ok && strings.EqualFold(strings.TrimSpace(v), "host") {
				return reject("build network: host")
			}
		}
	}
	return nil
}
