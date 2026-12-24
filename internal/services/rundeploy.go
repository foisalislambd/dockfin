package services

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/proxy"
	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

// DeployParams drives a one-click / custom compose service deploy on a remote host.
type DeployParams struct {
	Store    *store.Store
	Client   *ssh.Client
	TeamID   uuid.UUID
	Service  *store.Service
	Server   *store.Server
	ServerID uuid.UUID
	Dest     *store.Destination
	Force    bool
	Emit     func(stage, line string)
}

// claimServiceHost atomically claims host for the service (preserving
// its existing FQDN hosts) unless another resource or the panel itself
// owns it. Deploy-time domain adoption (magic SERVICE_URL_* env,
// generated magic FQDN) must go through this: writing svc.FQDN
// directly would let a tenant route another tenant's domain — or the
// panel host — to their service, bypassing the handler-side claim.
func claimServiceHost(ctx context.Context, p DeployParams, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" || p.Store == nil || p.Service == nil {
		return false
	}
	if st, err := p.Store.GetInstanceSettings(ctx); err == nil && st != nil {
		panelHosts := []string{strings.ToLower(strings.TrimSpace(st.PublicIPv4))}
		if u, err := url.Parse(strings.TrimSpace(st.PublicURL)); err == nil {
			panelHosts = append(panelHosts, strings.ToLower(u.Hostname()))
		}
		for _, ph := range panelHosts {
			if ph == "" {
				continue
			}
			if ph == host {
				return false
			}
			// A wildcard claim covering the panel host (*.example.com
			// vs panel.example.com) races the panel route the same way.
			if strings.HasPrefix(host, "*.") && strings.HasSuffix(ph, host[1:]) && ph != host[2:] {
				return false
			}
			if strings.HasPrefix(ph, "*.") && strings.HasSuffix(host, ph[1:]) && host != ph[2:] {
				return false
			}
		}
	}
	hosts := []string{host}
	for _, entry := range proxy.SplitDomainEntries(p.Service.FQDN) {
		if h := strings.ToLower(proxy.HostFromDomainEntry(entry)); h != "" && h != host {
			hosts = append(hosts, h)
		}
	}
	return p.Store.ClaimDomains(ctx, p.TeamID, "service", p.Service.ID, hosts) == nil
}

// RunDeploy prepares compose (if needed) and runs docker compose up on the remote host.
func RunDeploy(ctx context.Context, p DeployParams) error {
	emit := p.Emit
	if emit == nil {
		emit = func(string, string) {}
	}
	svc := p.Service
	id := svc.ID
	teamID := p.TeamID

	emit("prepare", "Preparing docker compose…")
	composeYAML := svc.DockerCompose
	rawCompose := svc.DockerComposeRaw
	if rawCompose == "" {
		rawCompose = composeYAML
	}

	srv := p.Server
	if srv != nil {
		if publicIP := strings.TrimSpace(srv.PublicIP); publicIP == "" || proxy.IsUnusableMagicIP(publicIP) {
			if detected := detectPublicIP(p.Client); detected != "" {
				_ = p.Store.SetServerPublicIP(ctx, teamID, p.ServerID, detected)
				srv.PublicIP = detected
			}
		}
		needsFQDN := svc.FQDN == "" || proxy.FQDNUsesUnusableMagicIP(svc.FQDN)
		if needsFQDN {
			magicIP := proxy.PreferMagicIP(srv.IP, srv.PublicIP)
			if fqdn := proxy.GenerateFQDN(svc.Name, svc.ID, magicIP, srv.WildcardDomain, srv.MagicDomain); fqdn != "" {
				fqdn = proxy.NormalizeDomains(fqdn)
				if !claimServiceHost(ctx, p, proxy.PrimaryHost(fqdn)) {
					// Generated host collides with another resource's
					// claim: deploying with it would hijack their
					// route. Keep the old (possibly empty) domain.
					emit("prepare", fmt.Sprintf("Warning: generated domain %s is already in use by another resource; not adopting it", fqdn))
				} else {
					if fqdn != svc.FQDN {
						emit("prepare", fmt.Sprintf("Updating domain %s → %s", svc.FQDN, fqdn))
					} else {
						emit("prepare", fmt.Sprintf("Assigned free domain %s", fqdn))
					}
					svc.FQDN = fqdn
					_ = p.Store.UpdateServiceFQDN(ctx, id, fqdn)
				}
			} else if proxy.FQDNUsesUnusableMagicIP(svc.FQDN) {
				emit("prepare", "Warning: server has no public IP — domain still points at localhost. Set Public IP on the server or run Validate.")
			}
		} else if n := proxy.NormalizeDomains(svc.FQDN); n != "" && n != svc.FQDN {
			svc.FQDN = n
			_ = p.Store.UpdateServiceFQDN(ctx, id, n)
			emit("prepare", fmt.Sprintf("Normalized domain → %s", n))
		}
	}

	fqdnHost := proxy.PrimaryHost(svc.FQDN)
	// Per-unit domain rows: ALL published rows route, each to its own unit.
	proxyType := ""
	if srv != nil {
		proxyType = srv.ProxyType
	}
	var routes []UnitRoute
	if domains, err := p.Store.ListServiceDomains(ctx, teamID, id); err == nil && len(domains) > 0 {
		routes = AppendUncoveredHosts(ServiceDomainRoutes(PublishedServiceDomains(domains)), svc.FQDN)
	}
	needPrepare := composeYAML == "" || composeYAML == svc.DockerComposeRaw || looksLikeUnpreparedCompose(svc.DockerComposeRaw, composeYAML)
	if fqdnHost != "" && composeYAML != "" {
		wantURL := proxy.AutoPublicURL(svc.FQDN)
		if !strings.Contains(composeYAML, fqdnHost) || !strings.Contains(composeYAML, wantURL) {
			needPrepare = true
		}
		if proxy.WantAutoHTTPS(svc.FQDN) && !strings.Contains(composeYAML, "certresolver") {
			needPrepare = true
		}
	}
	if proxy.FQDNUsesUnusableMagicIP(composeYAML) {
		needPrepare = true
	}
	// Tenant isolation: stored compose prepared before per-environment
	// networks existed joins only the shared ingress network. Force a
	// re-prepare so the next deploy migrates the stack onto its
	// environment network (internal services leave the shared network).
	envNet := serviceEnvironmentNetwork(svc)
	if composeNeedsEnvNetworkReprepare(composeYAML, envNet) {
		needPrepare = true
	}
	// Stored compose from before per-unit routing (single router) or from
	// the other proxy type must re-prepare, or extra unit domains keep
	// aliasing to the primary unit.
	if composeYAML != "" && len(routes) > 0 && !ComposeHasUnitRoutes(composeYAML, routes, proxyType) {
		needPrepare = true
	}
	if composeYAML != "" && len(routes) == 0 {
		if strings.EqualFold(strings.TrimSpace(proxyType), "caddy") && strings.Contains(composeYAML, "traefik.enable") {
			needPrepare = true
		}
		if !strings.EqualFold(strings.TrimSpace(proxyType), "caddy") &&
			!strings.EqualFold(strings.TrimSpace(proxyType), "none") &&
			reCaddySiteLabel.MatchString(composeYAML) {
			needPrepare = true
		}
	}

	if needPrepare {
		existing := ExtractMagicEnv(composeYAML)
		for k, v := range loadServiceMagicEnv(ctx, p.Store, teamID, id) {
			existing[k] = v
		}
		opts := PrepareOpts{
			ServiceID:         id.String(),
			BaseURL:           "http://127.0.0.1",
			RouterName:        svc.Name + "-" + id.String()[:8],
			ExistingEnv:       existing,
			SkipHTTPSRedirect: !svc.IsForceHTTPS,
		}
		if p.Dest != nil {
			opts.Network = p.Dest.Network
		}
		opts.InternalNetwork = envNet
		opts.ProxyType = proxyType
		if len(routes) > 0 {
			opts.Routes = routes
			// Legacy fields mirror the primary route (the one serving the
			// service's primary host) for magic env / GPU / logging.
			primary := routes[0]
			for _, r := range routes {
				for _, h := range r.Hosts {
					if proxy.HostFromDomainEntry(h) == fqdnHost {
						primary = r
					}
				}
			}
			if primary.Port != "" {
				opts.Port = primary.Port
			}
			opts.Redirect = primary.Redirect
			opts.RedirectPermanent = primary.RedirectPermanent
			opts.NoIndex = primary.NoIndex
			opts.SkipHTTPSRedirect = !primary.ForceHTTPS
			if name := strings.TrimSpace(primary.Unit); name != "" {
				opts.ProxyService = name
			}
			opts.FQDN = strings.Join(primary.Hosts, ",")
			opts.BaseURL = proxy.AutoPublicURL(opts.FQDN)
			for _, r := range routes {
				emit("prepare", fmt.Sprintf("Route %s → %s:%s", strings.Join(r.Hosts, ","), r.Unit, r.Port))
			}
		}
		if u, host := PreferURLFromMagicEnv(existing); u != "" && len(routes) == 0 {
			// A SERVICE_URL_* env var is tenant-writable (UI, .env
			// import): adopting its host as the service domain
			// without a claim would route another tenant's domain
			// (or the panel host) here. Only adopt on a won claim;
			// otherwise keep the service's own domain.
			adopted := host == "" || host == fqdnHost || claimServiceHost(ctx, p, host)
			if !adopted {
				emit("prepare", fmt.Sprintf("Warning: domain %s from Environment Variables is already in use by another resource; keeping %s", host, svc.FQDN))
				u, host = "", fqdnHost
			}
			opts.BaseURL = u
			if host != "" && host == fqdnHost && strings.TrimSpace(svc.FQDN) != "" {
				opts.FQDN = svc.FQDN
			} else {
				opts.FQDN = host
			}
			if adopted && host != "" && host != fqdnHost {
				svc.FQDN = proxy.NormalizeDomains(host)
				_ = p.Store.UpdateServiceFQDN(ctx, id, svc.FQDN)
				fqdnHost = proxy.PrimaryHost(svc.FQDN)
				emit("prepare", fmt.Sprintf("Using domain from Environment Variables: %s", svc.FQDN))
			}
			domainForSSL := opts.FQDN
			if strings.TrimSpace(domainForSSL) == "" {
				domainForSSL = host
			}
			if strings.TrimSpace(svc.FQDN) != "" {
				domainForSSL = svc.FQDN
			}
			if proxy.WantAutoHTTPS(domainForSSL) {
				opts.BaseURL = proxy.AutoPublicURL(domainForSSL)
				opts.FQDN = proxy.NormalizeDomains(domainForSSL)
				if proxy.WantAutoHTTPS(svc.FQDN) && strings.Contains(svc.FQDN, ",") {
					opts.FQDN = svc.FQDN
				}
			}
		} else if svc.FQDN != "" && len(routes) == 0 {
			opts.BaseURL = proxy.AutoPublicURL(svc.FQDN)
			opts.FQDN = svc.FQDN
		}
		prepared, fullEnv, err := PrepareCompose(rawCompose, opts)
		if err != nil {
			return fmt.Errorf("prepare compose: %w", err)
		}
		composeYAML = prepared
		_ = p.Store.UpdateServiceCompose(ctx, id, prepared)
		syncServiceCoolifyEnv(ctx, p.Store, teamID, id, rawCompose, prepared, fullEnv)
		if svc.FQDN != "" {
			emit("prepare", fmt.Sprintf("Compose prepared · domain %s", svc.FQDN))
			if proxy.WantAutoHTTPS(svc.FQDN) {
				emit("prepare", "Auto SSL enabled (Let's Encrypt) for custom domain")
			}
		} else {
			emit("prepare", "Compose prepared (volumes + magic env)")
		}
	} else {
		emit("prepare", "Using stored compose")
		if svc.FQDN != "" {
			emit("prepare", fmt.Sprintf("Public URL: %s", proxy.PublicURL(svc.FQDN)))
		}
		syncServiceCoolifyEnv(ctx, p.Store, teamID, id, rawCompose, composeYAML, ExtractMagicEnv(composeYAML))
	}

	_ = p.Store.UpdateServiceStatus(ctx, id, "deploying")
	emit("connect", "Connecting to server over SSH…")

	if p.Dest != nil && p.Dest.Network != "" {
		emit("network", fmt.Sprintf("Ensuring Docker network %q…", p.Dest.Network))
		if !proxy.ValidDestinationNetwork(p.Dest.Network) {
			_ = p.Store.UpdateServiceStatus(ctx, id, "exited")
			return fmt.Errorf("invalid destination network %q", p.Dest.Network)
		}
		if err := sshx.EnsureNetwork(p.Client, p.Dest.Network); err != nil {
			_ = p.Store.UpdateServiceStatus(ctx, id, "exited")
			return fmt.Errorf("create network: %w", err)
		}
	}

	if envNet != "" {
		// The prepared compose declares the environment network external,
		// so it must exist before compose up. Swarm destinations need an
		// overlay attachable network; EnsureEnvironmentNetwork picks.
		emit("network", fmt.Sprintf("Ensuring environment network %q…", envNet))
		swarm := p.Dest != nil && strings.EqualFold(strings.TrimSpace(p.Dest.Kind), "swarm")
		if _, err := proxy.EnsureEnvironmentNetwork(p.Client, svc.EnvironmentID.String(), swarm); err != nil {
			_ = p.Store.UpdateServiceStatus(ctx, id, "exited")
			return fmt.Errorf("environment network: %w", err)
		}
	}

	remoteDir := "/data/dockfin/services/" + id.String()
	emit("setup", fmt.Sprintf("Creating remote dir %s", remoteDir))
	_, errOut, err := sshx.RunArgs(p.Client, "mkdir", "-p", remoteDir)
	if err != nil {
		_ = p.Store.UpdateServiceStatus(ctx, id, "exited")
		return fmt.Errorf("mkdir: %v %s", err, errOut)
	}

	composePath := remoteDir + "/docker-compose.yml"
	emit("setup", "Writing docker-compose.yml…")
	if err := sshx.WriteFilePrivate(p.Client, composePath, []byte(composeYAML)); err != nil {
		_ = p.Store.UpdateServiceStatus(ctx, id, "exited")
		return fmt.Errorf("write compose: %w", err)
	}
	if err := writeServiceEnvFile(ctx, p, remoteDir); err != nil {
		_ = p.Store.UpdateServiceStatus(ctx, id, "exited")
		return err
	}
	emit("setup", "Compose file written")

	project := "dockfin-svc-" + id.String()[:8]
	upArgs := []string{"docker", "compose", "-p", project, "-f", composePath, "up", "-d", "--remove-orphans"}
	if p.Force {
		upArgs = append(upArgs, "--force-recreate")
		emit("compose", fmt.Sprintf("docker compose -p %s up -d --remove-orphans --force-recreate", project))
	} else {
		emit("compose", fmt.Sprintf("docker compose -p %s up -d --remove-orphans", project))
	}
	err = sshx.RunArgsStreaming(p.Client, func(line string) {
		emit("compose", line)
	}, upArgs...)
	if err != nil {
		_ = p.Store.UpdateServiceStatus(ctx, id, "exited")
		return fmt.Errorf("compose up: %w", err)
	}

	if fqdnHost != "" {
		waitServiceHTTPReady(p.Client, fqdnHost, emit)
	}

	_ = p.Store.UpdateServiceStatus(ctx, id, "running")
	return nil
}

func detectPublicIP(client *ssh.Client) string {
	if client == nil {
		return ""
	}
	out, _, err := sshx.RunArgs(client, "sh", "-c",
		`curl -4 -fsS --max-time 5 https://api.ipify.org 2>/dev/null || curl -4 -fsS --max-time 5 https://ifconfig.me/ip 2>/dev/null || curl -4 -fsS --max-time 5 https://icanhazip.com 2>/dev/null`)
	if err != nil {
		return ""
	}
	ip := strings.TrimSpace(out)
	if proxy.IsUnusableMagicIP(ip) {
		return ""
	}
	if net.ParseIP(ip) == nil {
		return ""
	}
	return ip
}

// httpReadyKind is the Traefik/localhost probe result (HTTP only — never TLS/ACME).
type httpReadyKind int

const (
	httpReadyUp httpReadyKind = iota
	httpReadyStarting
	httpReadyMissing
)

func classifyHTTPReady(code int) httpReadyKind {
	if code == 404 {
		return httpReadyMissing
	}
	if code >= 200 && code < 500 {
		return httpReadyUp
	}
	// 0, 502, 503, 504: Traefik is up but the container is still booting.
	return httpReadyStarting
}

func waitServiceHTTPReady(client *ssh.Client, fqdn string, emit func(stage, line string)) {
	host := proxy.PrimaryHost(fqdn)
	if host == "" {
		host = strings.TrimSpace(strings.Split(fqdn, ",")[0])
	}
	if host == "" || client == nil {
		return
	}
	magic := proxy.IsMagicDomainHost(host)
	// Probe Traefik HTTP on loopback only — never HTTPS / Let's Encrypt.
	waitFor := 18 * time.Second
	if !magic {
		waitFor = 30 * time.Second
	}
	public := proxy.AutoPublicURL(fqdn)
	if magic {
		emit("ready", fmt.Sprintf("Checking %s (HTTP only — no Let's Encrypt on magic domains)…", public))
	} else {
		emit("ready", fmt.Sprintf("Checking %s…", public))
	}
	deadline := time.Now().Add(waitFor)
	var last string
	for time.Now().Before(deadline) {
		safeHost := strings.ReplaceAll(host, "'", `'\''`)
		cmd := fmt.Sprintf(
			`curl -sS -o /dev/null -w '%%{http_code}' --connect-timeout 2 --max-time 4 -H 'Host: %s' http://127.0.0.1/ 2>/dev/null || echo 000`,
			safeHost,
		)
		out, _, _ := sshx.Run(client, cmd)
		code := strings.TrimSpace(out)
		if i := strings.LastIndexAny(code, "\n\r"); i >= 0 {
			code = strings.TrimSpace(code[i+1:])
		}
		last = code
		n, _ := strconv.Atoi(code)
		switch classifyHTTPReady(n) {
		case httpReadyUp:
			emit("ready", fmt.Sprintf("Service reachable (HTTP %s)", code))
			return
		case httpReadyStarting:
			if n == 502 || n == 503 || n == 504 {
				if magic {
					emit("ready", fmt.Sprintf(
						"Containers are up. %s may 502 until the app finishes booting — that is normal. Magic domains stay HTTP (no Let's Encrypt).",
						public,
					))
				} else {
					emit("ready", fmt.Sprintf(
						"Containers are up. %s may 502 until the app finishes booting — open it in a few seconds.",
						public,
					))
				}
				return
			}
		}
		time.Sleep(1500 * time.Millisecond)
	}
	if last == "502" || last == "503" || last == "504" || last == "000" {
		if magic {
			emit("ready", fmt.Sprintf(
				"Containers are running. %s may take a bit longer to boot (last HTTP %s). Magic domains stay HTTP.",
				public, last,
			))
		} else {
			emit("ready", fmt.Sprintf(
				"Containers are running. %s may take a bit longer to boot (last HTTP %s).",
				public, last,
			))
		}
		return
	}
	emit("ready", fmt.Sprintf("Still waiting on %s (last HTTP %s). Try the URL shortly.", public, last))
}

// serviceEnvironmentNetwork returns the per-environment internal network
// for a service, or "" when the service has no environment id (legacy /
// test fixtures): callers then keep the old shared-network-only wiring
// instead of grouping unrelated resources on a nil-uuid network.
func serviceEnvironmentNetwork(svc *store.Service) string {
	if svc == nil || svc.EnvironmentID == uuid.Nil {
		return ""
	}
	return proxy.EnvironmentNetworkName(svc.EnvironmentID.String())
}

// composeNeedsEnvNetworkReprepare reports whether stored prepared compose
// predates per-environment network isolation and must be re-prepared
// before deploy. Empty compose already forces prepare elsewhere.
func composeNeedsEnvNetworkReprepare(composeYAML, envNet string) bool {
	return envNet != "" && composeYAML != "" && !strings.Contains(composeYAML, envNet)
}

var reCaddySiteLabel = regexp.MustCompile(`(?m)^\s*caddy(_\d+)?:`)

func looksLikeUnpreparedCompose(raw, prepared string) bool {
	if prepared == "" || prepared == raw {
		return true
	}
	if strings.Contains(prepared, "$SERVICE_") {
		return true
	}
	// Stored compose prepared before sanitizeComposeDoc existed can still
	// carry host-global names / unprepared includes; re-prepare it once.
	if regexp.MustCompile(`(?m)^\s*container_name\s*:`).MatchString(prepared) ||
		regexp.MustCompile(`(?m)^(name|include)\s*:`).MatchString(prepared) {
		return true
	}
	if regexp.MustCompile(`(?m)^\s*-\s+SERVICE_(URL|FQDN|PASSWORD|USER)_[A-Z0-9_]+\s*$`).MatchString(prepared) {
		return true
	}
	// Stored compose from before the network_mode / host-file guards:
	// joining another container's netns or reading a host env/config file
	// must be re-prepared (and then rejected) instead of deployed as-is.
	if regexp.MustCompile(`(?m)^\s*network_mode\s*:\s*['"]?(container|ns):`).MatchString(prepared) ||
		regexp.MustCompile(`(?m)^\s*(env_file|label_file)\s*:\s*['"]?/`).MatchString(prepared) {
		return true
	}
	return hasNamedVolumeMounts(raw) && !hasTopLevelVolumes(prepared)
}

func hasTopLevelVolumes(compose string) bool {
	return regexp.MustCompile(`(?m)^volumes:\s*$`).MatchString(compose) ||
		strings.Contains(compose, "\nvolumes:\n") ||
		strings.HasPrefix(compose, "volumes:\n")
}

func hasNamedVolumeMounts(raw string) bool {
	return regexp.MustCompile(`(?m)^\s*-\s+([a-zA-Z][a-zA-Z0-9_.-]*):/`).MatchString(raw)
}

func loadServiceMagicEnv(ctx context.Context, st *store.Store, teamID, serviceID uuid.UUID) map[string]string {
	out := map[string]string{}
	vars, err := st.ListEnvVars(ctx, teamID, "service", serviceID, true)
	if err != nil {
		return out
	}
	for _, v := range vars {
		if strings.HasPrefix(v.Key, "SERVICE_") && strings.TrimSpace(v.Value) != "" {
			out[v.Key] = strings.TrimSpace(v.Value)
		}
	}
	return out
}

func syncServiceCoolifyEnv(ctx context.Context, st *store.Store, teamID, serviceID uuid.UUID, raw, prepared string, fullEnv map[string]string) {
	ui := CoolifyEnvForUI(raw, fullEnv)
	if len(ui) == 0 {
		ui = CoolifyEnvForUI(raw, ExtractMagicEnv(prepared))
	}
	if len(ui) == 0 {
		return
	}
	keep := map[string]bool{}
	for key, val := range ui {
		keep[key] = true
		preserve := strings.HasPrefix(key, "SERVICE_PASSWORD_") ||
			strings.HasPrefix(key, "SERVICE_BASE64_") ||
			strings.HasPrefix(key, "SERVICE_HEX_") ||
			strings.HasPrefix(key, "SERVICE_USER_")
		bypassLock := strings.HasPrefix(key, "SERVICE_URL_") || strings.HasPrefix(key, "SERVICE_FQDN_")
		_, _ = st.UpsertEnvVar(ctx, teamID, "service", serviceID, store.UpsertEnvVarInput{
			Key:        key,
			Value:      val,
			Runtime:    true,
			Buildtime:  !preserve, // URL/FQDN may be buildtime; magic secrets never
			Literal:    true,
			Comment:    "",
			KeepValue:  preserve,
			BypassLock: bypassLock,
		})
	}
	vars, err := st.ListEnvVars(ctx, teamID, "service", serviceID, false)
	if err != nil {
		return
	}
	for _, v := range vars {
		if !strings.HasPrefix(v.Key, "SERVICE_URL_") && !strings.HasPrefix(v.Key, "SERVICE_FQDN_") {
			continue
		}
		if keep[v.Key] {
			continue
		}
		_ = st.DeleteEnvVar(ctx, teamID, v.ID)
	}
}

// PreferURLFromMagicEnv picks SERVICE_URL_* as public base URL.
func PreferURLFromMagicEnv(env map[string]string) (baseURL, fqdn string) {
	keys := make([]string, 0)
	for k := range env {
		if strings.HasPrefix(k, "SERVICE_URL_") && env[k] != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		raw := strings.TrimSpace(env[k])
		host := proxy.HostFromDomainEntry(raw)
		if host == "" {
			u, err := url.Parse(raw)
			if err != nil || u.Host == "" {
				continue
			}
			host = u.Hostname()
		}
		if proxy.FQDNUsesUnusableMagicIP(host) {
			continue
		}
		return proxy.PublicURL(raw), host
	}
	fqKeys := make([]string, 0)
	for k, v := range env {
		if strings.HasPrefix(k, "SERVICE_FQDN_") && v != "" && !strings.Contains(v, "://") {
			fqKeys = append(fqKeys, k)
		}
	}
	sort.Strings(fqKeys)
	for _, k := range fqKeys {
		host := proxy.HostFromDomainEntry(env[k])
		if host == "" || proxy.FQDNUsesUnusableMagicIP(host) {
			continue
		}
		return proxy.PublicURL(host), host
	}
	return "", ""
}

// writeServiceEnvFile writes resolved runtime env next to the compose file.
// Docker Compose interpolates ${KEY} from that .env. Secret values are resolved
// in memory and are not written back to the control-plane database.
func writeServiceEnvFile(ctx context.Context, p DeployParams, remoteDir string) error {
	svc := p.Service
	if p.Store == nil || svc == nil || p.Client == nil {
		return nil
	}
	var projectID *uuid.UUID
	envID := svc.EnvironmentID
	if env, err := p.Store.GetEnvironment(ctx, p.TeamID, svc.EnvironmentID); err == nil {
		projectID = &env.ProjectID
	}
	m, err := p.Store.ResolvedEnvMap(ctx, p.TeamID, "service", svc.ID, projectID, &envID, svc.ServerID)
	if err != nil {
		return fmt.Errorf("resolve environment: %w", err)
	}
	// Always write, even when empty: leaving a previous .env in place
	// would keep deleted secrets interpolating into the compose file.
	if m == nil {
		m = map[string]string{}
	}
	if err := sshx.WriteFilePrivate(p.Client, remoteDir+"/.env", []byte(FormatEnvFile(m))); err != nil {
		return fmt.Errorf("write service env: %w", err)
	}
	return nil
}
