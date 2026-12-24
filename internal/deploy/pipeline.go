package deploy

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/dockfin/dockfin/internal/database"
	"github.com/dockfin/dockfin/internal/proxy"
	"github.com/dockfin/dockfin/internal/services"
	"github.com/dockfin/dockfin/internal/sshdial"
	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/dockfin/dockfin/internal/storagemount"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/ssh"
)

type LogFn func(stage, line string)

type Pipeline struct {
	Store *store.Store
	SSH   *sshx.Pool
	Log   LogFn
}

type Request struct {
	DeploymentID    uuid.UUID
	TeamID          uuid.UUID
	App             *store.Application
	Server          *store.Server
	Destination     *store.Destination
	PrivateKey      []byte
	BuildServer     *store.Server
	BuildPrivateKey []byte
	ForceRebuild    bool
	// CommitSHA / GitBranch override app defaults (rollback, webhook, PR preview).
	CommitSHA string
	GitBranch string
	// PullRequestID > 0 means a preview deploy — separate container + FQDN from production.
	PullRequestID int
	PreviewFQDN   string
	// skipFanOut prevents recursive additional-destination deploys.
	skipFanOut bool
}

// publicPreview reports a PR preview deploy on an app that allows
// public (fork) PR previews. That code is untrusted: it must not see
// production secrets, run commands on the host, or use host-escaping
// compose features. Trusted previews (public previews off) keep the
// Coolify behaviour of inheriting production env.
func publicPreview(req Request) bool {
	return req.PullRequestID > 0 && req.App != nil && req.App.IsPRDeploymentsPublicEnabled
}

func (p *Pipeline) log(stage, line string) {
	if p.Log != nil {
		p.Log(stage, line)
	}
}

func (p *Pipeline) checkCancelled(ctx context.Context, deploymentID uuid.UUID) error {
	if p.Store == nil || deploymentID == uuid.Nil {
		return nil
	}
	cancelled, err := p.Store.IsDeploymentCancelled(ctx, deploymentID)
	if err != nil {
		return nil
	}
	if cancelled {
		return fmt.Errorf("deployment cancelled")
	}
	return nil
}

// repairAppFQDN assigns or replaces free domains that embed loopback magic IPs
// (same rules as one-click service deploy). Skip for PR previews — they use PreviewFQDN.
func (p *Pipeline) repairAppFQDN(ctx context.Context, req *Request) {
	if req == nil || req.App == nil || req.Server == nil {
		return
	}
	if req.PullRequestID > 0 {
		return
	}
	needs := req.App.FQDN == "" || proxy.FQDNUsesUnusableMagicIP(req.App.FQDN)
	if !needs {
		// Bare domain.com → https://domain.com (or http:// for magic).
		if n := proxy.NormalizeDomains(req.App.FQDN); n != "" && n != req.App.FQDN {
			req.App.FQDN = n
			if p.Store != nil {
				_ = p.Store.UpdateApplication(ctx, req.App)
			}
		}
		return
	}
	magicIP := proxy.PreferMagicIP(req.Server.IP, req.Server.PublicIP)
	fqdn := proxy.GenerateFQDN(req.App.Name, req.App.ID, magicIP, req.Server.WildcardDomain, req.Server.MagicDomain)
	fqdn = proxy.NormalizeDomains(fqdn)
	if fqdn == "" || fqdn == req.App.FQDN {
		if proxy.FQDNUsesUnusableMagicIP(req.App.FQDN) {
			p.log("prepare", "Warning: server has no public IP — app domain still points at localhost")
		}
		return
	}
	// Claim before adopting: a generated/wildcard host that another
	// resource (or a wildcard claim) already holds must not be routed
	// to this app. Preserve existing hosts in the claim set.
	if p.Store != nil {
		hosts := []string{proxy.PrimaryHost(fqdn)}
		for _, entry := range proxy.SplitDomainEntries(req.App.FQDN) {
			if h := proxy.HostFromDomainEntry(entry); h != "" && h != hosts[0] {
				hosts = append(hosts, h)
			}
		}
		if err := p.Store.ClaimDomains(ctx, req.TeamID, "application", req.App.ID, hosts); err != nil {
			p.log("prepare", fmt.Sprintf("Warning: generated domain %s is already in use by another resource; not adopting it", fqdn))
			return
		}
	}
	if req.App.FQDN == "" {
		p.log("prepare", "Assigned free domain "+fqdn)
	} else {
		p.log("prepare", fmt.Sprintf("Updating domain %s → %s", req.App.FQDN, fqdn))
	}
	req.App.FQDN = fqdn
	if p.Store != nil {
		_ = p.Store.UpdateApplication(ctx, req.App)
	}
}

func (p *Pipeline) Run(ctx context.Context, req Request) error {
	if req.App == nil || req.Server == nil || req.Destination == nil {
		return fmt.Errorf("application, server and destination are required")
	}
	if p.SSH == nil {
		return fmt.Errorf("ssh pool unavailable")
	}
	if err := p.checkCancelled(ctx, req.DeploymentID); err != nil {
		return err
	}
	p.repairAppFQDN(ctx, &req)

	p.log("prepare", "Connecting to deploy server via SSH…")
	deployClient, err := p.dialServer(ctx, req.Server, req.PrivateKey)
	if err != nil {
		return err
	}

	buildClient := deployClient
	if req.BuildServer != nil && req.BuildServer.ID != req.Server.ID {
		p.log("prepare", "Connecting to build server via SSH…")
		key := req.BuildPrivateKey
		if len(key) == 0 {
			key = req.PrivateKey
		}
		buildClient, err = p.dialServer(ctx, req.BuildServer, key)
		if err != nil {
			return fmt.Errorf("build server ssh: %w", err)
		}
		p.log("prepare", "Using dedicated build server "+req.BuildServer.Name)
	}

	if err := p.checkCancelled(ctx, req.DeploymentID); err != nil {
		return err
	}

	p.log("prepare", "Ensuring data directories")
	if err := sshx.EnsureDataDirs(deployClient); err != nil {
		return fmt.Errorf("data directories: %w", err)
	}
	if buildClient != deployClient {
		if err := sshx.EnsureDataDirs(buildClient); err != nil {
			return fmt.Errorf("build server data directories: %w", err)
		}
	}

	p.log("prepare", fmt.Sprintf("Ensuring Docker network %q", req.Destination.Network))
	if err := p.ensureDestinationNetwork(deployClient, req.Destination); err != nil {
		return err
	}
	// Per-environment internal network (tenant isolation): single-container
	// apps are created on it and compose stacks declare it external, so it
	// must exist on the deploy host before either path runs. Swarm
	// destinations get an overlay attachable network.
	if err := p.ensureDeployInternalNetwork(deployClient, req, req.Destination); err != nil {
		return err
	}

	if err := p.checkCancelled(ctx, req.DeploymentID); err != nil {
		return err
	}

	switch req.App.BuildPack {
	case "dockerimage":
		return p.deployImage(ctx, deployClient, req)
	case "dockerfile":
		return p.deployDockerfile(ctx, buildClient, deployClient, req)
	case "dockercompose":
		return p.deployCompose(ctx, deployClient, req)
	case "static":
		return p.deployStatic(ctx, buildClient, deployClient, req)
	case "railpack":
		return p.deployRailpack(ctx, buildClient, deployClient, req)
	default:
		return fmt.Errorf("unsupported build pack: %s", req.App.BuildPack)
	}
}

func (p *Pipeline) dialServer(ctx context.Context, srv *store.Server, privKey []byte) (*ssh.Client, error) {
	if p.Store != nil && srv != nil && srv.TeamID != uuid.Nil {
		return sshdial.DialClient(ctx, p.Store, p.SSH, srv.TeamID, srv.ID)
	}
	res, err := p.SSH.Dial(sshx.Target{
		Host:                srv.IP,
		Port:                srv.Port,
		User:                srv.UserName,
		PrivateKey:          privKey,
		ExpectedFingerprint: srv.HostKeyFingerprint,
		ExpectedKeyType:     srv.HostKeyType,
	})
	if err != nil {
		return nil, fmt.Errorf("ssh: %w", err)
	}
	if res.IsNewHost && p.Store != nil {
		_ = p.Store.UpdateServerHostKey(ctx, srv.ID, res.Fingerprint, res.KeyType)
		p.log("prepare", "Trusted new host key "+res.Fingerprint)
	}
	return res.Client, nil
}

func (p *Pipeline) ensureDestinationNetwork(client *ssh.Client, dest *store.Destination) error {
	if !proxy.ValidDestinationNetwork(dest.Network) {
		return fmt.Errorf("invalid destination network %q", dest.Network)
	}
	if dest.Kind == "swarm" {
		_, _, err := sshx.RunArgs(client, "docker", "network", "inspect", dest.Network)
		if err == nil {
			return nil
		}
		_, errOut, err := sshx.RunArgs(client, "docker", "network", "create", "-d", "overlay", "--attachable", dest.Network)
		if err != nil {
			return fmt.Errorf("create overlay network %s: %v %s", dest.Network, err, errOut)
		}
		return nil
	}
	return sshx.EnsureNetwork(client, dest.Network)
}

func (p *Pipeline) transferIfNeeded(ctx context.Context, buildClient, deployClient *ssh.Client, req Request, imageTag string) error {
	if req.BuildServer == nil || req.BuildServer.ID == req.Server.ID {
		return nil
	}
	p.log("transfer", "Transferring image to deploy server…")
	if err := TransferImageContext(ctx, buildClient, deployClient, imageTag); err != nil {
		return fmt.Errorf("image transfer: %w", err)
	}
	p.log("transfer", "Image transfer complete")
	return nil
}

// fanOutAdditionalDestinations deploys the same image (or compose stack) to extra destinations.
// Failures after primary success mark the deployment failed.
func (p *Pipeline) fanOutAdditionalDestinations(ctx context.Context, primaryClient *ssh.Client, req Request, image string) error {
	if req.skipFanOut || req.PullRequestID != 0 || p.Store == nil || req.App == nil {
		return nil
	}
	ids, err := p.Store.ListAdditionalDestinations(ctx, req.TeamID, req.App.ID)
	if err != nil {
		return fmt.Errorf("list additional destinations: %w", err)
	}
	if len(ids) == 0 {
		return nil
	}
	primaryServerID := uuid.Nil
	if req.Destination != nil {
		primaryServerID = req.Destination.ServerID
	}
	for _, destID := range ids {
		p.log("transfer", fmt.Sprintf("Fan-out to additional destination %s…", destID))
		dest, err := p.Store.GetDestination(ctx, req.TeamID, destID)
		if err != nil {
			return fmt.Errorf("additional destination %s: %w", destID, err)
		}
		if primaryServerID != uuid.Nil && dest.ServerID == primaryServerID {
			p.log("transfer", fmt.Sprintf("Skipping additional destination %s — same server as primary (would clobber)", destID))
			continue
		}
		srv, err := p.Store.GetServer(ctx, req.TeamID, dest.ServerID)
		if err != nil {
			return fmt.Errorf("additional destination server: %w", err)
		}
		if srv.PrivateKeyID == nil {
			return fmt.Errorf("additional destination server %s has no private key", srv.Name)
		}
		enc, err := p.Store.GetPrivateKeyMaterial(ctx, req.TeamID, *srv.PrivateKeyID)
		if err != nil {
			return fmt.Errorf("additional destination key: %w", err)
		}
		plain, err := p.Store.Box.DecryptString(enc)
		if err != nil {
			return fmt.Errorf("decrypt additional destination key: %w", err)
		}
		client, err := p.dialServer(ctx, srv, []byte(plain))
		if err != nil {
			return fmt.Errorf("additional destination ssh: %w", err)
		}
		if err := sshx.EnsureDataDirs(client); err != nil {
			return fmt.Errorf("additional destination data directories: %w", err)
		}
		if err := p.ensureDestinationNetwork(client, dest); err != nil {
			return fmt.Errorf("additional destination network: %w", err)
		}
		if err := p.ensureDeployInternalNetwork(client, req, dest); err != nil {
			return fmt.Errorf("additional destination environment network: %w", err)
		}
		alt := req
		alt.Destination = dest
		alt.Server = srv
		alt.PrivateKey = []byte(plain)
		alt.skipFanOut = true
		alt.BuildServer = nil

		if req.App.BuildPack == "dockercompose" {
			if err := p.deployCompose(ctx, client, alt); err != nil {
				return fmt.Errorf("additional destination %s: %w", destID, err)
			}
			continue
		}
		if strings.TrimSpace(image) == "" {
			return fmt.Errorf("additional destination %s: no image to transfer", destID)
		}
		if err := TransferImageContext(ctx, primaryClient, client, image); err != nil {
			return fmt.Errorf("additional destination %s transfer: %w", destID, err)
		}
		name := containerNameFor(alt)
		if err := p.runWithHealthCutover(ctx, client, alt, name, image); err != nil {
			return fmt.Errorf("additional destination %s: %w", destID, err)
		}
	}
	p.log("transfer", "Additional destinations updated")
	return nil
}

func (p *Pipeline) envScopeIDs(ctx context.Context, req Request) (projectID, envID, serverID *uuid.UUID) {
	if req.App == nil {
		return nil, nil, nil
	}
	envID = &req.App.EnvironmentID
	if req.Destination != nil {
		serverID = &req.Destination.ServerID
	}
	if p.Store != nil {
		if env, err := p.Store.GetEnvironment(ctx, req.TeamID, req.App.EnvironmentID); err == nil {
			projectID = &env.ProjectID
		}
	}
	return projectID, envID, serverID
}

// runtimeEnvArgs returns name-only -e flags plus the values as shell
// exports. Values must never ride in docker argv: the remote shell's and
// docker client's command lines are visible to every user on the host
// via ps. Callers run the docker command through runWithEnv, which
// exports the values from a 0600 script; docker then reads them from
// its own environment for the name-only -e flags.
func (p *Pipeline) runtimeEnvArgs(ctx context.Context, req Request) ([]string, map[string]string, error) {
	if p.Store == nil {
		return nil, nil, nil
	}
	if req.App == nil {
		return nil, nil, fmt.Errorf("application is required")
	}
	var projectID, envID, serverID *uuid.UUID
	envID = &req.App.EnvironmentID
	if req.Destination != nil {
		serverID = &req.Destination.ServerID
	}
	if env, err := p.Store.GetEnvironment(ctx, req.TeamID, req.App.EnvironmentID); err == nil {
		projectID = &env.ProjectID
	}
	var m map[string]string
	var err error
	if publicPreview(req) {
		m, err = p.Store.ResolvedEnvMapPreviewOnly(ctx, req.TeamID, "application", req.App.ID)
	} else if req.PullRequestID > 0 {
		m, err = p.Store.ResolvedEnvMapPreview(ctx, req.TeamID, "application", req.App.ID, projectID, envID, serverID)
	} else {
		m, err = p.Store.ResolvedEnvMap(ctx, req.TeamID, "application", req.App.ID, projectID, envID, serverID)
	}
	if err != nil {
		return nil, nil, err
	}
	if len(m) == 0 {
		return nil, nil, nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		if !validEnvKey(k) {
			return nil, nil, fmt.Errorf("invalid environment variable name %q", k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	args := make([]string, 0, len(m)*2)
	exports := map[string]string{}
	for _, k := range keys {
		if strings.Contains(k, ".") {
			// Not a shell identifier, cannot be exported; keep the
			// inline form for these rare dotted names.
			args = append(args, "-e", k+"="+m[k])
			continue
		}
		args = append(args, "-e", k)
		exports[k] = m[k]
	}
	return args, exports, nil
}

// runWithEnv runs a remote command with extra environment values exported
// from a private (0600, unpredictable name) script file, so secret values
// appear neither in the SSH command string nor in the child argv (ps).
func runWithEnv(client *ssh.Client, exports map[string]string, argv ...string) (string, string, error) {
	if len(exports) == 0 {
		return sshx.RunArgs(client, argv...)
	}
	keys := make([]string, 0, len(exports))
	for k := range exports {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "export %s=%s\n", k, shellSingleQuote(exports[k]))
	}
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = shellSingleQuote(a)
	}
	b.WriteString("exec " + strings.Join(quoted, " ") + "\n")
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", "", err
	}
	scriptPath := "/tmp/dockfin-run-" + hex.EncodeToString(suffix[:]) + ".sh"
	if err := sshx.WriteFilePrivate(client, scriptPath, []byte(b.String())); err != nil {
		return "", "", err
	}
	defer func() { _, _, _ = sshx.RunArgs(client, "rm", "-f", scriptPath) }()
	return sshx.RunArgs(client, "sh", scriptPath)
}

var (
	memoryLimitRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?[bkmgBKMG]?$`)
	cpuLimitRe    = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
	envKeyRe      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*$`)
)

func validEnvKey(k string) bool { return envKeyRe.MatchString(k) }

func (p *Pipeline) limitArgs(app *store.Application) []string {
	if app == nil {
		return nil
	}
	var args []string
	if mem := strings.TrimSpace(app.LimitsMemory); mem != "" && mem != "0" {
		if memoryLimitRe.MatchString(mem) {
			args = append(args, "--memory", mem)
		} else {
			p.log("run", "Warning: ignoring invalid memory limit "+mem)
		}
	}
	if cpus := strings.TrimSpace(app.LimitsCpus); cpus != "" && cpus != "0" {
		if cpuLimitRe.MatchString(cpus) {
			args = append(args, "--cpus", cpus)
		} else {
			p.log("run", "Warning: ignoring invalid CPU limit "+cpus)
		}
	}
	return args
}

// proxyLabelArgs is the error-swallowing wrapper kept for tests/callers that
// cannot fail; deploy paths use proxyLabelArgsE so a configured basic-auth
// that cannot be rendered fails the deploy instead of silently deploying
// the app without authentication.
func (p *Pipeline) proxyLabelArgs(app *store.Application, proxyType string) []string {
	args, err := p.proxyLabelArgsE(app, proxyType)
	if err != nil {
		p.log("run", "Warning: proxy labels: "+err.Error())
		return nil
	}
	return args
}

func (p *Pipeline) proxyLabelArgsE(app *store.Application, proxyType string) ([]string, error) {
	if app == nil || app.FQDN == "" {
		return nil, nil
	}
	host := firstHost(app.FQDN)
	port := firstPort(app.PortsExposes)
	// Router/service/middleware names must be unique per application, not
	// just per display name: two apps called "web" (possibly different
	// tenants on one server) otherwise share one Traefik router and traffic
	// for one domain can land on the other app. Compose deploys already
	// suffix the id; match that here.
	routerName := app.Name
	if app.ID != uuid.Nil {
		routerName = app.Name + "-" + app.ID.String()[:8]
	}
	authUser := strings.TrimSpace(app.HTTPBasicAuthUsername)
	authConfigured := authUser != "" && strings.TrimSpace(app.HTTPBasicAuthPasswordEnc) != ""
	var authPlain string
	if authConfigured {
		if strings.ContainsAny(authUser, " \t\r\n:,") {
			return nil, fmt.Errorf("invalid basic auth username")
		}
		if p.Store == nil {
			return nil, fmt.Errorf("basic auth is configured but the store is unavailable")
		}
		plain, err := p.Store.Box.DecryptString(app.HTTPBasicAuthPasswordEnc)
		if err != nil || plain == "" {
			return nil, fmt.Errorf("basic auth password cannot be decrypted; refusing to deploy without authentication")
		}
		authPlain = plain
	}
	var labels []string
	switch strings.ToLower(proxyType) {
	case "caddy":
		// Auto SSL for custom domains; never for magic free domains. All
		// domains in the list get a site, not just the first.
		labels = proxy.CaddyLabels(routerName, app.FQDN, port, proxy.WantAutoHTTPS(app.FQDN) || (app.IsForceHTTPS && !proxy.IsMagicDomainHost(host)))
		if labels == nil {
			// Fail closed like the Traefik branch: deploying with no
			// site labels would silently drop routing AND basic auth.
			return nil, fmt.Errorf("no valid domain/port for proxy routing (fqdn=%q port=%q)", app.FQDN, port)
		}
		if authConfigured {
			// caddy basicauth takes a bcrypt hash; the plaintext must never
			// land in a docker label (visible via docker inspect). The
			// directive must be replicated into every indexed site
			// group (caddy_0, caddy_1, ...) or multi-host routes serve
			// without authentication.
			hash, err := bcrypt.GenerateFromPassword([]byte(authPlain), bcrypt.DefaultCost)
			if err != nil {
				return nil, fmt.Errorf("hash basic auth password: %w", err)
			}
			labels = append(labels, proxy.CaddyDirectiveLabels(labels,
				fmt.Sprintf("basicauth=%s %s", authUser, string(hash)), true)...)
		}
		if redir := strings.ToLower(strings.TrimSpace(app.Redirect)); (redir == "www" || redir == "non-www") && !proxy.IsMagicDomainHost(host) {
			for _, pair := range proxy.CaddyWWWRedirectLabels(routerName, host, redir, app.RedirectPermanent) {
				if i := strings.IndexByte(pair, '='); i > 0 {
					labels = append(labels, proxy.CaddyDirectiveLabels(labels,
						strings.TrimPrefix(pair[:i], "caddy.")+"="+pair[i+1:], false)...)
				}
			}
		}
	case "none":
		return nil, nil
	default:
		// Auto Let's Encrypt for custom domains; magic sslip/nip stay HTTP-only.
		forceHTTPS := app.IsForceHTTPS
		labels = proxy.TraefikLabelsHTTPS(routerName, app.FQDN, port, forceHTTPS)
		if labels == nil {
			return nil, fmt.Errorf("no valid domain/port for proxy routing (fqdn=%q port=%q)", app.FQDN, port)
		}
		var middlewares []string
		if authConfigured {
			hash := htpasswdBcrypt(authUser, authPlain)
			if hash == "" {
				return nil, fmt.Errorf("hash basic auth password failed; refusing to deploy without authentication")
			}
			for _, l := range proxy.TraefikBasicAuthLabels(routerName, hash) {
				if strings.Contains(l, ".middlewares=") {
					if i := strings.IndexByte(l, '='); i > 0 {
						middlewares = append(middlewares, l[i+1:])
					}
					continue
				}
				labels = append(labels, l)
			}
		}
		if redir := strings.ToLower(strings.TrimSpace(app.Redirect)); (redir == "www" || redir == "non-www") && !proxy.IsMagicDomainHost(host) {
			for _, l := range proxy.TraefikWWWRedirectLabels(routerName, redir, app.RedirectPermanent) {
				if strings.Contains(l, ".middlewares=") {
					if i := strings.IndexByte(l, '='); i > 0 {
						middlewares = append(middlewares, l[i+1:])
					}
					continue
				}
				labels = append(labels, l)
			}
		}
		router := sanitizeProxyRouter(routerName)
		if len(middlewares) > 0 {
			labels = append(labels, fmt.Sprintf("traefik.http.routers.%s.middlewares=%s", router, strings.Join(middlewares, ",")))
		}
		if app.IsGzipEnabled {
			gzipMW := router + "-gzip"
			labels = append(labels, fmt.Sprintf("traefik.http.middlewares.%s.compress=true", gzipMW))
			labels = appendTraefikMiddleware(labels, router, gzipMW)
		}
		if app.IsStripPrefixEnabled {
			if path := pathPrefixFromFQDN(app.FQDN); path != "" && path != "/" &&
				!strings.ContainsAny(path, ", \t\r\n`") {
				stripMW := router + "-stripprefix"
				labels = append(labels, fmt.Sprintf("traefik.http.middlewares.%s.stripprefix.prefixes=%s", stripMW, path))
				labels = appendTraefikMiddleware(labels, router, stripMW)
			}
		}
	}
	labels = append(labels, proxy.ParseCustomLabels(app.CustomLabels)...)
	var args []string
	for _, l := range labels {
		args = append(args, "-l", l)
	}
	return args, nil
}

func sanitizeProxyRouter(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// proxyLabelArgsReq uses preview FQDN / unique router name when PullRequestID > 0
// so preview deploys never overwrite production Traefik routes or containers.
func (p *Pipeline) proxyLabelArgsReq(req Request) []string {
	args, err := p.proxyLabelArgsReqE(req)
	if err != nil {
		p.log("run", "Warning: proxy labels: "+err.Error())
		return nil
	}
	return args
}

func (p *Pipeline) proxyLabelArgsReqE(req Request) ([]string, error) {
	if req.App == nil {
		return nil, fmt.Errorf("application is required")
	}
	app := *req.App
	if req.PullRequestID > 0 {
		// Never reuse production FQDN on a preview container (would steal Traefik Host rules).
		app.FQDN = strings.TrimSpace(req.PreviewFQDN)
		app.Name = fmt.Sprintf("%s-pr-%d", req.App.Name, req.PullRequestID)
	}
	proxyType := ""
	if req.Server != nil {
		proxyType = req.Server.ProxyType
	}
	args, err := p.proxyLabelArgsE(&app, proxyType)
	if err != nil || len(args) == 0 {
		return args, err
	}
	// Tenant isolation: the container is created on its environment
	// network and (when exposed) additionally connected to the shared
	// ingress network. Point Traefik at the shared network explicitly:
	// the proxy already lives there, so routing does not depend on the
	// proxy-join reconnect having attached it to the environment network
	// first, and it matches the compose-stack label choice. Caddy needs
	// no label — it routes containers sharing CADDY_INGRESS_NETWORKS,
	// which the shared-network connect satisfies.
	if !strings.EqualFold(strings.TrimSpace(proxyType), "caddy") &&
		!strings.EqualFold(strings.TrimSpace(proxyType), "none") &&
		req.Destination != nil && strings.TrimSpace(req.Destination.Network) != "" {
		args = withTraefikDockerNetwork(args, strings.TrimSpace(req.Destination.Network))
	}
	return args, nil
}

// withTraefikDockerNetwork sets traefik.docker.network=<network> on
// docker-run label args ("-l", "key=value" pairs), dropping any
// tenant-supplied value first: a custom label must not point Traefik at
// another environment's network.
func withTraefikDockerNetwork(args []string, network string) []string {
	out := make([]string, 0, len(args)+2)
	for i := 0; i < len(args); i++ {
		if args[i] == "-l" && i+1 < len(args) {
			if key, _, _ := strings.Cut(args[i+1], "="); strings.EqualFold(strings.TrimSpace(key), "traefik.docker.network") {
				i++
				continue
			}
		}
		out = append(out, args[i])
	}
	return append(out, "-l", "traefik.docker.network="+network)
}

func (p *Pipeline) waitHealthy(ctx context.Context, client *ssh.Client, name string, app *store.Application) error {
	if !app.HealthCheckEnabled {
		return nil
	}
	// Cap every knob: an unbounded retries×interval can pin a deploy worker
	// (and the app's deploy queue) for days.
	retries := app.HealthCheckRetries
	if retries <= 0 {
		retries = 10
	}
	if retries > 100 {
		retries = 100
	}
	interval := app.HealthCheckInterval
	if interval <= 0 {
		interval = 5
	}
	if interval > 300 {
		interval = 300
	}
	timeout := app.HealthCheckTimeout
	if timeout <= 0 {
		timeout = 5
	}
	if timeout > 120 {
		timeout = 120
	}
	startPeriod := app.HealthCheckStartPeriod
	if startPeriod > 3600 {
		startPeriod = 3600
	}
	// Overall deadline: capped knobs multiplied out (100 retries x
	// (300s interval + 120s timeout) + 1h start) would pin a deploy
	// worker for ~12 hours. 90 minutes is generous for any real boot.
	deadline := time.Now().Add(90 * time.Minute)
	sleepCtx := func(d time.Duration) error {
		if rem := time.Until(deadline); rem <= 0 {
			return fmt.Errorf("health check deadline exceeded")
		} else if d > rem {
			d = rem
		}
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		}
	}
	if startPeriod > 0 {
		p.log("healthcheck", fmt.Sprintf("Waiting %ds before health checks (start period)", startPeriod))
		if err := sleepCtx(time.Duration(startPeriod) * time.Second); err != nil {
			return err
		}
	}

	checkType := strings.ToLower(strings.TrimSpace(app.HealthCheckType))
	if checkType == "" {
		checkType = "http"
	}

	if checkType == "cmd" {
		cmd := strings.TrimSpace(app.HealthCheckCommand)
		if cmd == "" {
			return fmt.Errorf("health check type cmd requires health_check_command")
		}
		wantText := strings.TrimSpace(app.HealthCheckResponseText)
		p.log("healthcheck", fmt.Sprintf("Waiting for command health check (%d retries, %ds interval)", retries, interval))
		for i := 0; i < retries; i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("health check deadline exceeded")
			}
			// Bound each probe by the timeout knob: a hanging command
			// must not pin the worker forever. timeout(1) is in
			// coreutils/busybox; fall back to a direct run without it.
			probe := fmt.Sprintf(`if command -v timeout >/dev/null 2>&1; then timeout -k 5 %d sh -lc "$1"; else sh -lc "$1"; fi`, timeout)
			out, _, err := sshx.RunArgs(client, "docker", "exec", name, "sh", "-lc", probe, "dockfin-hc", cmd)
			if err == nil {
				if wantText == "" || strings.Contains(out, wantText) {
					p.log("healthcheck", "Command health check OK")
					return nil
				}
				p.log("healthcheck", "command output missing expected text")
			} else {
				p.log("healthcheck", "command health check failed")
			}
			if err := sleepCtx(time.Duration(interval) * time.Second); err != nil {
				return err
			}
		}
		return fmt.Errorf("health check failed: command not healthy after %d attempts", retries)
	}

	path := strings.TrimSpace(app.HealthCheckPath)
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	port := firstPort(app.PortsExposes)
	if app.HealthCheckPort != nil && *app.HealthCheckPort > 0 {
		port = fmt.Sprintf("%d", *app.HealthCheckPort)
	}
	method := strings.ToUpper(strings.TrimSpace(app.HealthCheckMethod))
	switch method {
	case "GET", "HEAD", "POST":
	default:
		method = "GET"
	}
	wantCode := app.HealthCheckReturnCode
	if wantCode <= 0 {
		wantCode = 200
	}
	scheme := strings.ToLower(strings.TrimSpace(app.HealthCheckScheme))
	if scheme == "" {
		scheme = "http"
	}
	host := strings.TrimSpace(app.HealthCheckHost)
	if host == "" {
		host = "localhost"
	}
	wantText := strings.TrimSpace(app.HealthCheckResponseText)

	p.log("healthcheck", fmt.Sprintf(
		"Waiting for HTTP %s %s://%s:%s%s → %d (%d retries, %ds interval)",
		method, scheme, host, port, path, wantCode, retries, interval,
	))

	for i := 0; i < retries; i++ {
		out, _, err := sshx.RunArgs(client, "docker", "inspect", "-f", "{{.State.Running}}", name)
		if err != nil || strings.TrimSpace(out) != "true" {
			p.log("healthcheck", "container not running yet")
			if err := sleepCtx(time.Duration(interval) * time.Second); err != nil {
				return err
			}
			continue
		}

		code, body, checkErr := httpHealthProbe(client, name, method, scheme, host, port, path, timeout)
		if checkErr != nil {
			// Fall back to Docker HEALTHCHECK / running when curl/wget unavailable.
			if strings.Contains(checkErr.Error(), "no http client") {
				health, _, hErr := sshx.RunArgs(client, "docker", "inspect", "-f", "{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}", name)
				status := strings.TrimSpace(health)
				if hErr != nil || status == "none" || status == "" {
					p.log("healthcheck", "Container is running (no in-container HTTP client)")
					return nil
				}
				if status == "healthy" {
					p.log("healthcheck", "Container is healthy")
					return nil
				}
				p.log("healthcheck", "health="+status)
			} else {
				p.log("healthcheck", checkErr.Error())
			}
			if err := sleepCtx(time.Duration(interval) * time.Second); err != nil {
				return err
			}
			continue
		}
		if code == wantCode && (wantText == "" || strings.Contains(body, wantText)) {
			p.log("healthcheck", fmt.Sprintf("HTTP %d OK", code))
			return nil
		}
		if code == wantCode && wantText != "" {
			p.log("healthcheck", "HTTP status OK but response text mismatch")
		} else {
			p.log("healthcheck", fmt.Sprintf("HTTP %d (want %d)", code, wantCode))
		}
		if err := sleepCtx(time.Duration(interval) * time.Second); err != nil {
			return err
		}
	}
	return fmt.Errorf("health check failed: container %s not healthy after %d attempts", name, retries)
}

// httpHealthProbe probes the app from inside the container so it works without
// published ports. Prefers curl, then wget. Returns status code and response body.
func httpHealthProbe(client *ssh.Client, container, method, scheme, host, port, path string, timeoutSec int) (int, string, error) {
	method = strings.ToUpper(strings.TrimSpace(method))
	switch method {
	case "GET", "HEAD", "POST":
	default:
		method = "GET"
	}
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	if scheme != "http" && scheme != "https" {
		scheme = "http"
	}
	host = strings.TrimSpace(host)
	if host == "" {
		host = "localhost"
	}
	if !validHealthHost(host) {
		return 0, "", fmt.Errorf("invalid health check host")
	}
	if !regexp.MustCompile(`^[0-9]{1,5}$`).MatchString(port) {
		return 0, "", fmt.Errorf("invalid health check port")
	}
	var portNum int
	if _, err := fmt.Sscanf(port, "%d", &portNum); err != nil || portNum < 1 || portNum > 65535 {
		return 0, "", fmt.Errorf("invalid health check port")
	}
	if path == "" || path[0] != '/' || strings.ContainsAny(path, " \t\n\r\"'`$;&|<>(){}") {
		return 0, "", fmt.Errorf("invalid health check path")
	}
	if !ValidContainerNameForHealth(container) {
		return 0, "", fmt.Errorf("invalid container name")
	}
	url := fmt.Sprintf("%s://%s:%s%s", scheme, host, port, path)
	timeout := fmt.Sprintf("%d", timeoutSec)
	out, _, err := sshx.RunArgs(client, "docker", "exec", container, "sh", "-lc",
		fmt.Sprintf(`if command -v curl >/dev/null 2>&1; then body=$(mktemp); code=$(curl -s -o "$body" -w '%%{http_code}' -X %s --max-time %s %q); cat "$body"; echo "___DOCKFIN_HC___$code"; rm -f "$body"; elif command -v wget >/dev/null 2>&1; then if [ %q = HEAD ]; then wget -q --spider --timeout=%s %q 2>/dev/null; else wget -q -O - --timeout=%s %q 2>/dev/null; fi; if [ $? -eq 0 ]; then echo "___DOCKFIN_HC___200"; else echo "___DOCKFIN_HC___503"; fi; else echo NOCLIENT; fi`,
			method, timeout, url, method, timeout, url, timeout, url))
	raw := strings.TrimSpace(out)
	if raw == "NOCLIENT" || (err != nil && raw == "") {
		return 0, "", fmt.Errorf("no http client in container")
	}
	const marker = "___DOCKFIN_HC___"
	idx := strings.LastIndex(raw, marker)
	if idx < 0 {
		if err != nil {
			return 0, "", fmt.Errorf("health probe failed: %v (%s)", err, raw)
		}
		return 0, "", fmt.Errorf("health probe returned %q", raw)
	}
	body := raw[:idx]
	codeStr := strings.TrimSpace(raw[idx+len(marker):])
	var code int
	if _, scanErr := fmt.Sscanf(codeStr, "%d", &code); scanErr != nil || code <= 0 {
		if err != nil {
			return 0, body, fmt.Errorf("health probe failed: %v (%s)", err, codeStr)
		}
		return 0, body, fmt.Errorf("health probe returned %q", codeStr)
	}
	return code, body, nil
}

// validHealthHost is a hostname or IP literal only. Anything else (userinfo
// "x@169.254.169.254", path, fragment) would turn the probe URL into a
// request to a different target than the one configured.
func validHealthHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for i, r := range host {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '-' || r == '_'
		if !ok || (i == 0 && (r == '.' || r == '-')) {
			return false
		}
	}
	return !strings.Contains(host, "..")
}

func ValidContainerNameForHealth(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for _, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '.' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}

func (p *Pipeline) deployImage(ctx context.Context, client *ssh.Client, req Request) error {
	image := strings.TrimSpace(req.App.DockerRegistryImageName)
	if image == "" {
		return fmt.Errorf("docker registry image name is required")
	}
	tag := strings.TrimSpace(req.App.DockerRegistryImageTag)
	if tag == "" {
		tag = "latest"
	}
	if !validImageName(image) {
		return fmt.Errorf("invalid docker image name %q", image)
	}
	full := image
	if strings.Contains(image, "@") {
		// Digest-pinned reference: appending :tag would corrupt it.
	} else {
		if !validImageTag(tag) {
			return fmt.Errorf("invalid docker image tag %q", tag)
		}
		full = image + ":" + tag
	}
	name := containerNameFor(req)
	workdir := "/data/dockfin/applications/" + req.App.ID.String()
	if req.PullRequestID > 0 {
		workdir = fmt.Sprintf("/data/dockfin/applications/%s-pr-%d", req.App.ID.String(), req.PullRequestID)
	}

	logout, err := p.dockerLoginIfNeeded(ctx, client, req)
	if err != nil {
		return err
	}
	defer logout()

	p.log("fetch", "Pulling image "+full)
	_, errOut, err := sshx.RunArgs(client, "docker", "pull", "--", full)
	if err != nil {
		return fmt.Errorf("docker pull: %v %s", err, errOut)
	}
	if err := p.runPreDeployCommand(client, req, workdir); err != nil {
		return err
	}

	return p.runWithHealthCutover(ctx, client, req, name, full)
}

// dockerLoginIfNeeded logs in to the app's registry and returns a
// logout func the caller must defer. The credential must not persist
// in the SSH user's ~/.docker/config.json: every later tenant deploy
// on the host would silently inherit pull access to this registry.
func (p *Pipeline) dockerLoginIfNeeded(ctx context.Context, client *ssh.Client, req Request) (func(), error) {
	noop := func() {}
	if req.App == nil || req.App.DockerRegistryID == nil || p.Store == nil {
		return noop, nil
	}
	reg, err := p.Store.GetDockerRegistry(ctx, req.TeamID, *req.App.DockerRegistryID)
	if err != nil {
		return noop, fmt.Errorf("docker registry: %w", err)
	}
	if strings.TrimSpace(reg.Username) == "" || strings.TrimSpace(reg.PasswordEnc) == "" {
		p.log("fetch", "Registry credentials incomplete — skipping docker login")
		return noop, nil
	}
	plain, err := p.Store.Box.DecryptString(reg.PasswordEnc)
	if err != nil {
		return noop, fmt.Errorf("decrypt registry password: %w", err)
	}
	server := strings.TrimSpace(reg.URL)
	if server == "" || server == "docker.io" || server == "https://index.docker.io/v1/" {
		server = ""
	}
	if strings.ContainsAny(reg.Username, " \t\r\n") || strings.HasPrefix(reg.Username, "-") ||
		strings.ContainsAny(server, " \t\r\n") || strings.HasPrefix(server, "-") {
		return noop, fmt.Errorf("invalid registry username or server")
	}
	p.log("fetch", "docker login "+reg.Name)
	// Password on stdin, never in the command string: the remote shell's
	// argv is visible to every user on the host via ps.
	loginCmd := "docker login -u " + shellSingleQuote(reg.Username) + " --password-stdin"
	if server != "" {
		loginCmd += " " + shellSingleQuote(server)
	}
	_, errOut, err := sshx.RunWithStdin(client, loginCmd, []byte(plain))
	if err != nil {
		return noop, fmt.Errorf("docker login: %v %s", err, errOut)
	}
	logout := func() {
		args := []string{"docker", "logout"}
		if server != "" {
			args = append(args, server)
		}
		_, _, _ = sshx.RunArgs(client, args...)
	}
	return logout, nil
}

func (p *Pipeline) deployDockerfile(ctx context.Context, buildClient, deployClient *ssh.Client, req Request) error {
	name := containerNameFor(req)
	workdir := "/data/dockfin/applications/" + req.App.ID.String()
	imageTag := "dockfin/" + req.App.ID.String() + ":latest"
	if req.PullRequestID > 0 {
		workdir = fmt.Sprintf("/data/dockfin/applications/%s-pr-%d", req.App.ID.String(), req.PullRequestID)
		imageTag = fmt.Sprintf("dockfin/%s-pr-%d:latest", req.App.ID.String(), req.PullRequestID)
	}

	p.log("prepare", "Preparing remote workdir "+workdir)
	_, errOut, err := sshx.RunArgs(buildClient, "mkdir", "-p", workdir+"/src")
	if err != nil {
		return fmt.Errorf("mkdir: %v %s", err, errOut)
	}

	logout, err := p.dockerLoginIfNeeded(ctx, buildClient, req)
	if err != nil {
		return err
	}
	defer logout()

	buildKeys, buildVals, err := p.dockerBuildtimeEnv(ctx, req)
	if err != nil {
		return err
	}
	dockerfilePath := ""
	inline := strings.TrimSpace(req.App.Dockerfile)
	if inline != "" {
		// Coolify SimpleDockerfile: write pasted content (no Git).
		content := inline
		if injectBuildArgsEnabled(req.App) && len(buildKeys) > 0 {
			content = services.InjectDockerfileBuildArgs(inline, buildKeys)
		}
		dockerfilePath = workdir + "/src/Dockerfile"
		p.log("prepare", "Writing inline Dockerfile")
		if err := sshx.WriteFile(buildClient, dockerfilePath, []byte(content+"\n")); err != nil {
			return fmt.Errorf("write dockerfile: %w", err)
		}
		if err := p.runPreDeployCommand(buildClient, req, workdir); err != nil {
			return err
		}
	} else {
		if req.App.GitRepository == "" {
			return fmt.Errorf("git repository or dockerfile content is required for dockerfile builds")
		}
		if err := p.gitClone(ctx, buildClient, req, workdir+"/src"); err != nil {
			return err
		}
		if err := p.runPreDeployCommand(buildClient, req, workdir); err != nil {
			return err
		}
		if sha := p.resolveGitHEAD(buildClient, workdir+"/src"); sha != "" {
			req.CommitSHA = sha
		}
		dockerfile := req.App.DockerfileLocation
		if dockerfile == "" {
			dockerfile = "/Dockerfile"
		}
		dockerfile = filepath.ToSlash(strings.TrimSpace(dockerfile))
		dockerfile = strings.TrimPrefix(dockerfile, "/")
		if dockerfile == "" || strings.Contains(dockerfile, "..") {
			return fmt.Errorf("invalid dockerfile path")
		}
		cleaned := filepath.ToSlash(filepath.Clean("/" + dockerfile))
		if cleaned == "/" || strings.Contains(cleaned, "..") {
			return fmt.Errorf("invalid dockerfile path")
		}
		dockerfile = strings.TrimPrefix(cleaned, "/")
		srcPath := workdir + "/src/" + dockerfile
		dockerfilePath = srcPath
		if injectBuildArgsEnabled(req.App) && len(buildKeys) > 0 {
			raw, errOut, err := sshx.RunArgs(buildClient, "cat", srcPath)
			if err != nil {
				return fmt.Errorf("read dockerfile: %v %s", err, errOut)
			}
			injected := services.InjectDockerfileBuildArgs(raw, buildKeys)
			dockerfilePath = workdir + "/src/Dockerfile.dockfin-args"
			if err := sshx.WriteFile(buildClient, dockerfilePath, []byte(injected)); err != nil {
				return fmt.Errorf("write injected dockerfile: %w", err)
			}
			p.log("build", "Injected ARG declarations for build-time env vars")
		}
	}

	if p.shouldSkipBuild(buildClient, req, imageTag) {
		if err := p.transferIfNeeded(ctx, buildClient, deployClient, req, imageTag); err != nil {
			return err
		}
		if err := p.runBuiltImage(ctx, deployClient, req, name, imageTag); err != nil {
			return err
		}
		p.persistDeployedCommit(buildClient, req, workdir+"/src")
		return nil
	}

	p.log("build", "Building image "+imageTag)
	builder := p.ensureBuildkitBuilder(buildClient, req)
	buildArgs := append(dockerBuildPrefix(builder), "-t", imageTag, "--label", "dockfin.app="+req.App.ID.String(), "-f", dockerfilePath)
	if target := strings.TrimSpace(req.App.DockerfileTargetBuild); target != "" {
		if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`).MatchString(target) {
			return fmt.Errorf("invalid dockerfile target %q", target)
		}
		buildArgs = append(buildArgs, "--target="+target)
	}
	if req.ForceRebuild || (req.App != nil && req.App.IsDisableBuildCache) {
		buildArgs = append(buildArgs, "--no-cache")
	}
	// Name-only --build-arg: docker reads the value from its environment,
	// so build-time secrets stay out of argv (ps) — see runWithEnv below.
	buildExports := map[string]string{}
	for _, k := range buildKeys {
		if strings.Contains(k, ".") {
			// A dotted name is not a valid Dockerfile ARG and cannot
			// be passed by name via the environment; putting the
			// value in argv would expose it via ps on the host.
			p.log("build", "warning: skipping dotted build-time env key "+k+" (not a valid build arg name)")
			continue
		}
		buildArgs = append(buildArgs, "--build-arg", k)
		buildExports[k] = buildVals[k]
	}
	if req.App.IncludeSourceCommitInBuild {
		if commit := deployCommit(req); commit != "" {
			buildArgs = append(buildArgs, "--build-arg", "SOURCE_COMMIT="+commit)
		}
	}
	secretFlags, secretExports, err := p.dockerBuildSecretArgs(ctx, req)
	if err != nil {
		return err
	}
	if len(secretFlags) > 0 {
		buildArgs = append(buildArgs, secretFlags...)
	}
	buildArgs = append(buildArgs, workdir+"/src")
	if len(secretExports) > 0 || len(buildExports) > 0 {
		var quoted []string
		for _, a := range buildArgs[1:] {
			quoted = append(quoted, shellSingleQuote(a))
		}
		exports := append([]string{}, secretExports...)
		keys := make([]string, 0, len(buildExports))
		for k := range buildExports {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			exports = append(exports, "export "+k+"="+shellSingleQuote(buildExports[k]))
		}
		buildCmd := strings.Join(exports, "\n") + "\nexport DOCKER_BUILDKIT=1\ndocker " + strings.Join(quoted, " ") + "\n"
		// Run from a 0600 script file, not a shell -c string: secret exports
		// in argv are visible to every user on the host via ps.
		var suffix [8]byte
		if _, rerr := rand.Read(suffix[:]); rerr != nil {
			return fmt.Errorf("build script name: %w", rerr)
		}
		scriptPath := workdir + "/.dockfin-build-" + hex.EncodeToString(suffix[:]) + ".sh"
		if werr := sshx.WriteFilePrivate(buildClient, scriptPath, []byte(buildCmd)); werr != nil {
			return fmt.Errorf("write build script: %w", werr)
		}
		_, errOut, err = sshx.RunArgs(buildClient, "sh", scriptPath)
		_, _, _ = sshx.RunArgs(buildClient, "rm", "-f", scriptPath)
	} else {
		_, errOut, err = sshx.RunArgs(buildClient, buildArgs...)
	}
	if err != nil {
		return fmt.Errorf("docker build: %v %s", err, errOut)
	}

	if err := p.transferIfNeeded(ctx, buildClient, deployClient, req, imageTag); err != nil {
		return err
	}
	if err := p.runBuiltImage(ctx, deployClient, req, name, imageTag); err != nil {
		return err
	}
	p.persistDeployedCommit(buildClient, req, workdir+"/src")
	return nil
}

// dockerBuildtimeEnv returns sorted build-time env keys and their values.
// Production builds exclude is_preview vars; PR preview builds merge production
// then overlay preview overrides (preview wins).
func (p *Pipeline) dockerBuildtimeEnv(ctx context.Context, req Request) (keys []string, vals map[string]string, err error) {
	vals = map[string]string{}
	if p.Store == nil || req.App == nil {
		return nil, vals, nil
	}
	vars, err := p.Store.ListEnvVars(ctx, req.TeamID, "application", req.App.ID, true)
	if err != nil || len(vars) == 0 {
		return nil, vals, err
	}
	literal := map[string]bool{}
	apply := func(previewOnly bool) {
		for _, v := range vars {
			if !v.IsBuildtime || v.IsPreview != previewOnly || !validEnvKey(v.Key) {
				continue
			}
			if v.Value == "" || strings.ContainsAny(v.Value, "\n\r") {
				continue
			}
			vals[v.Key] = v.Value
			literal[v.Key] = v.IsLiteral
		}
	}
	if publicPreview(req) {
		apply(true) // preview-only; no shared/vault expansion below
	} else {
		apply(false)
		if req.PullRequestID > 0 {
			apply(true)
		}
		projectID, envID, serverID := p.envScopeIDs(ctx, req)
		if err := p.Store.ApplySharedRefsErr(ctx, req.TeamID, projectID, envID, serverID, vals, literal); err != nil {
			return nil, nil, err
		}
		if err := p.Store.ApplyRemoteSecrets(ctx, req.TeamID, "application", req.App.ID, vals, literal); err != nil {
			return nil, nil, err
		}
	}
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, vals, nil
}

func (p *Pipeline) runBuiltImage(ctx context.Context, client *ssh.Client, req Request, name, imageTag string) error {
	if p.isSwarmDeploy(req) {
		return p.runSwarmService(ctx, client, req, name, imageTag)
	}
	return p.runWithHealthCutover(ctx, client, req, name, imageTag)
}

// runWithHealthCutover starts a candidate container without Traefik labels, waits
// for health, then swaps traffic by replacing the production container. If health
// fails, the previous container is left running.
// checkCandidateAlive catches a candidate that crash-loops on boot when the
// app has no health check configured: without it the cutover would replace a
// working container with a dead one and still report success.
func (p *Pipeline) checkCandidateAlive(client *ssh.Client, candidate string, app *store.Application) error {
	if app != nil && app.HealthCheckEnabled {
		return nil // waitHealthy covers it
	}
	lastStatus := ""
	for i := 0; i < 3; i++ {
		out, _, err := sshx.RunArgs(client, "docker", "inspect", "-f", "{{.State.Status}}", candidate)
		status := strings.TrimSpace(out)
		lastStatus = status
		if err == nil && status == "running" {
			return nil
		}
		if err == nil && (status == "exited" || status == "dead") {
			logs, _, _ := sshx.RunArgs(client, "docker", "logs", "--tail", "20", candidate)
			return fmt.Errorf("candidate container %s (last logs: %s)", status, strings.TrimSpace(logs))
		}
		time.Sleep(time.Second)
	}
	// Never reached running (restart loop / stuck created): cutting
	// over would replace a working container with a broken one.
	logs, _, _ := sshx.RunArgs(client, "docker", "logs", "--tail", "20", candidate)
	return fmt.Errorf("candidate container never reached running (status %q, last logs: %s)", lastStatus, strings.TrimSpace(logs))
}

// stripPublishArgs removes -p/--publish host port mappings. The
// candidate runs beside the old container, which already binds those
// host ports; publishing them again makes the candidate fail to start.
func stripPublishArgs(args []string) ([]string, bool) {
	out := make([]string, 0, len(args))
	stripped := false
	for i := 0; i < len(args); i++ {
		if (args[i] == "-p" || args[i] == "--publish") && i+1 < len(args) {
			stripped = true
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out, stripped
}

func (p *Pipeline) runWithHealthCutover(ctx context.Context, client *ssh.Client, req Request, name, image string) error {
	candidate := name + "-new"
	// The candidate/final containers are created on the environment
	// network; make sure it exists before touching the old container.
	if err := p.ensureDeployInternalNetwork(client, req, req.Destination); err != nil {
		return err
	}
	p.log("run", "Starting candidate container "+candidate)

	_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", candidate)

	oldRunning := false
	if out, _, err := sshx.RunArgs(client, "docker", "inspect", "-f", "{{.State.Running}}", name); err == nil && strings.TrimSpace(out) == "true" {
		oldRunning = true
	}

	// Omit Traefik labels on the candidate so production traffic stays on the old
	// container until health passes (avoids duplicate Host routers). The
	// candidate also stays off the shared ingress network (environment
	// network only, via dockerRunBaseArgs); only the labelled cutover
	// container joins shared, and only when the app is proxy-exposed.
	baseArgs, baseExports, err := p.dockerRunBaseArgs(ctx, client, req)
	if err != nil {
		return err
	}
	baseArgs, _ = stripPublishArgs(baseArgs)
	args := []string{
		"docker", "run", "-d",
		"--name", candidate,
	}
	args = append(args, baseArgs...)
	args = append(args, image)

	_, errOut, err := runWithEnv(client, baseExports, args...)
	if err != nil {
		return fmt.Errorf("docker run: %v %s", err, errOut)
	}

	if err := p.checkCandidateAlive(client, candidate, req.App); err != nil {
		p.log("run", "Candidate exited immediately — removing it and keeping previous container")
		_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", candidate)
		if !oldRunning {
			return err
		}
		return fmt.Errorf("%w (previous container left running)", err)
	}
	if err := p.waitHealthy(ctx, client, candidate, req.App); err != nil {
		p.log("run", "Candidate unhealthy — removing it and keeping previous container")
		_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", candidate)
		if !oldRunning {
			return err
		}
		return fmt.Errorf("%w (previous container left running)", err)
	}

	if err := p.checkCancelled(ctx, req.DeploymentID); err != nil {
		_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", candidate)
		return err
	}
	p.log("run", "Candidate healthy — cutting over with proxy labels")
	// Production needs Traefik labels; rename cannot add them, so recreate under
	// the final name then drop the unlabeled candidate.
	finalBase, finalExports, err := p.dockerRunBaseArgs(ctx, client, req)
	if err != nil {
		_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", candidate)
		return err
	}
	finalArgs := []string{
		"docker", "run", "-d",
		"--name", name + "-cutover",
	}
	finalArgs = append(finalArgs, finalBase...)
	labelArgs, err := p.proxyLabelArgsReqE(req)
	if err != nil {
		_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", candidate)
		return err
	}
	finalArgs = append(finalArgs, labelArgs...)
	finalArgs = append(finalArgs, image)

	_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", name+"-cutover")
	if _, hasPublish := stripPublishArgs(finalBase); hasPublish && oldRunning {
		// Published host ports cannot be bound twice: the candidate
		// already proved healthy, so drop old+candidate first and
		// accept the brief gap instead of failing the cutover run.
		p.log("run", "Published ports configured — removing previous container before cutover (brief downtime)")
		_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", name)
		_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", candidate)
		oldRunning = false
	}
	_, errOut, err = runWithEnv(client, finalExports, finalArgs...)
	if err != nil {
		_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", candidate)
		return fmt.Errorf("docker run (cutover): %v %s", err, errOut)
	}

	// Exposed apps must also be on the shared ingress network for the
	// proxy (Traefik label points there; Caddy routes only shared-network
	// containers). Connect before removing the old container: if this
	// fails, abort loudly with the previous container still serving
	// instead of silently leaving the new one unreachable.
	if err := p.connectSharedNetwork(client, req, name+"-cutover"); err != nil {
		p.log("run", "Shared network connect failed — aborting cutover: "+err.Error())
		_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", name+"-cutover")
		_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", candidate)
		if oldRunning {
			return fmt.Errorf("%w (previous container left running)", err)
		}
		return err
	}

	if _, errOut, err := sshx.RunArgs(client, "docker", "rm", "-f", name); err != nil &&
		!strings.Contains(errOut, "No such container") {
		// Old container still owns the name (and the traffic). Abort the
		// cutover rather than leaving two labelled containers fighting.
		_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", name+"-cutover")
		_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", candidate)
		return fmt.Errorf("remove previous container: %v %s (previous container left running)", err, strings.TrimSpace(errOut))
	}
	_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", candidate)
	_, errOut, err = sshx.RunArgs(client, "docker", "rename", name+"-cutover", name)
	if err != nil {
		return fmt.Errorf("docker rename: %v %s (new container is running as %s with proxy labels)", err, errOut, name+"-cutover")
	}

	if err := p.runPostDeployCommand(client, req, name); err != nil {
		return err
	}

	p.log("finalize", "Deployment finished")
	if p.Store != nil && req.PullRequestID == 0 {
		_ = p.Store.UpdateApplicationStatus(context.Background(), req.App.ID, "running")
	}
	if p.Store != nil && req.PullRequestID > 0 {
		_ = p.Store.UpdatePreviewStatus(context.Background(), req.TeamID, req.App.ID, req.PullRequestID, "running")
	}
	if err := p.fanOutAdditionalDestinations(ctx, client, req, image); err != nil {
		return err
	}
	if req.App != nil && req.App.DockerImagesToKeep > 0 {
		p.pruneOldImages(client, req.App.ID.String(), req.App.DockerImagesToKeep)
	}
	return nil
}

func restartPolicy(app *store.Application) string {
	if app == nil {
		return "unless-stopped"
	}
	p := strings.TrimSpace(app.CustomDockerRestartPolicy)
	switch {
	case p == "", p == "no", p == "always", p == "unless-stopped", p == "on-failure":
		if p == "" {
			p = "unless-stopped"
		}
	case strings.HasPrefix(p, "on-failure:"):
		// validated by docker; keep as-is
	default:
		p = "unless-stopped"
	}
	if app.CustomDockerMaxRestartCount > 0 && strings.HasPrefix(p, "on-failure") {
		return fmt.Sprintf("on-failure:%d", app.CustomDockerMaxRestartCount)
	}
	return p
}

func (p *Pipeline) gpuArgs(app *store.Application) []string {
	if app == nil || !app.IsGPUEnabled {
		return nil
	}
	if ids := strings.TrimSpace(app.GPUDeviceIDs); ids != "" {
		if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_,.-]*$`).MatchString(ids) {
			p.log("run", "Warning: ignoring invalid GPU device ids")
			return nil
		}
		return []string{"--gpus", fmt.Sprintf("device=%s", ids)}
	}
	if app.GPUCount > 0 {
		return []string{"--gpus", strconv.Itoa(app.GPUCount)}
	}
	return []string{"--gpus", "all"}
}

func (p *Pipeline) stopTimeoutArgs(app *store.Application) []string {
	if app == nil || app.CustomDockerStopTimeout <= 0 {
		return nil
	}
	timeout := app.CustomDockerStopTimeout
	if timeout > 3600 {
		timeout = 3600
	}
	return []string{"--stop-timeout", strconv.Itoa(timeout)}
}

func (p *Pipeline) deployStatic(ctx context.Context, buildClient, deployClient *ssh.Client, req Request) error {
	if req.App.GitRepository == "" {
		return fmt.Errorf("git repository is required for static builds")
	}
	name := containerNameFor(req)
	workdir := "/data/dockfin/applications/" + req.App.ID.String()
	imageTag := "dockfin/" + req.App.ID.String() + ":latest"
	if req.PullRequestID > 0 {
		workdir = fmt.Sprintf("/data/dockfin/applications/%s-pr-%d", req.App.ID.String(), req.PullRequestID)
		imageTag = fmt.Sprintf("dockfin/%s-pr-%d:latest", req.App.ID.String(), req.PullRequestID)
	}

	p.log("prepare", "Preparing static site workdir "+workdir)
	_, errOut, err := sshx.RunArgs(buildClient, "mkdir", "-p", workdir)
	if err != nil {
		return fmt.Errorf("mkdir: %v %s", err, errOut)
	}

	if err := p.gitClone(ctx, buildClient, req, workdir+"/src"); err != nil {
		return err
	}
	if err := p.runPreDeployCommand(buildClient, req, workdir); err != nil {
		return err
	}

	srcDir := workdir + "/src"
	if sha := p.resolveGitHEAD(buildClient, srcDir); sha != "" {
		req.CommitSHA = sha
	}

	if p.shouldSkipRebuild(buildClient, req, imageTag) {
		p.log("build", "Skipping rebuild — image unchanged")
		if err := p.transferIfNeeded(ctx, buildClient, deployClient, req, imageTag); err != nil {
			return err
		}
		if err := p.runBuiltImage(ctx, deployClient, req, name, imageTag); err != nil {
			return err
		}
		p.persistDeployedCommit(buildClient, req, srcDir)
		return nil
	}

	if publicPreview(req) && (strings.TrimSpace(req.App.InstallCommand) != "" || strings.TrimSpace(req.App.BuildCommand) != "") {
		// Install/build commands run on the host as the SSH user over
		// untrusted PR code (package.json scripts) — host compromise.
		return fmt.Errorf("static install/build commands are disabled for public PR previews (they would run untrusted code on the host); use a Dockerfile/railpack build or disable public previews")
	}
	if install := strings.TrimSpace(req.App.InstallCommand); install != "" {
		p.log("build", "Running install command")
		if _, errOut, err := sshx.Run(buildClient, fmt.Sprintf("cd %s && %s", shellQuotePath(srcDir), install)); err != nil {
			return fmt.Errorf("install command: %v %s", err, errOut)
		}
	}
	if build := strings.TrimSpace(req.App.BuildCommand); build != "" {
		p.log("build", "Running build command")
		if _, errOut, err := sshx.Run(buildClient, fmt.Sprintf("cd %s && %s", shellQuotePath(srcDir), build)); err != nil {
			return fmt.Errorf("build command: %v %s", err, errOut)
		}
	}

	dockerfile, nginxConf := buildStaticDockerfile(req.App)
	p.log("build", "Writing nginx Dockerfile for static site")
	dfPath := workdir + "/src/Dockerfile.dockfin-static"
	if err := sshx.WriteFile(buildClient, dfPath, []byte(dockerfile)); err != nil {
		return fmt.Errorf("write dockerfile: %w", err)
	}
	if err := sshx.WriteFile(buildClient, workdir+"/src/nginx.dockfin.conf", []byte(nginxConf)); err != nil {
		return fmt.Errorf("write nginx.conf: %w", err)
	}

	p.log("build", "Building static image "+imageTag)
	builder := p.ensureBuildkitBuilder(buildClient, req)
	buildArgs := append(dockerBuildPrefix(builder), "-t", imageTag, "--label", "dockfin.app="+req.App.ID.String(), "-f", dfPath)
	if req.ForceRebuild || (req.App != nil && req.App.IsDisableBuildCache) {
		buildArgs = append(buildArgs, "--no-cache")
	}
	buildArgs = append(buildArgs, workdir+"/src")
	_, errOut, err = sshx.RunArgs(buildClient, buildArgs...)
	if err != nil {
		return fmt.Errorf("docker build: %v %s", err, errOut)
	}

	appCopy := *req.App
	if appCopy.PortsExposes == "" || appCopy.PortsExposes == "3000" {
		appCopy.PortsExposes = "80"
	}
	req.App = &appCopy
	if err := p.transferIfNeeded(ctx, buildClient, deployClient, req, imageTag); err != nil {
		return err
	}
	if err := p.runBuiltImage(ctx, deployClient, req, name, imageTag); err != nil {
		return err
	}
	p.persistDeployedCommit(buildClient, req, workdir+"/src")
	return nil
}

// --- Build isolation + supply-chain pins (residual hardening) ---
//
// Railpack and BuildKit are pinned to exact versions/digests. Updating
// either is a deliberate code change: bump the version, update the
// checksums from the upstream release (checksums.txt asset), and let CI
// prove the new pin. Never reintroduce curl|bash or :latest here.
const (
	railpackVersion = "v0.46.1"
	// moby/buildkit v0.35.2, multi-arch index digest (Docker Hub, 2026-12-15).
	buildkitImage = "moby/buildkit:v0.35.2@sha256:806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c"
	// Dedicated bridge for builder containers: builds can reach the
	// internet (package registries) but are NOT on the tenant app network,
	// so a build cannot probe neighbouring tenants' containers/databases.
	buildNetwork = "dockfin-build-net"
)

// railpackChecksums are the SHA256 of the upstream release tarballs
// (railwayapp/railpack v0.46.1 checksums.txt, cross-checked against the
// GitHub API asset digests).
var railpackChecksums = map[string]string{
	"x86_64":  "3430e5a918f53b8a55aa3a9ee7f8265c1438947ecc587bc7491397cf1d372a60",
	"aarch64": "caec7d54b001862d87df480fe6b1d27991bc91910c16dfbc4cb4e65179d355ba",
}

// builderNameFor is the per-application BuildKit builder identity. Cache
// (including --mount=type=cache volumes and layer cache) lives in this
// builder only, so one tenant's build cannot poison or read another's.
// PR previews get a separate builder: preview code is less trusted and
// must not poison the production cache of the same app.
func builderNameFor(req Request) string {
	key := req.TeamID.String() + "/" + req.App.ID.String()
	if req.PullRequestID > 0 {
		key += fmt.Sprintf("/pr-%d", req.PullRequestID)
	}
	sum := sha256.Sum256([]byte(key))
	return "dockfin-bk-" + hex.EncodeToString(sum[:8])
}

// ensureBuildkitBuilder creates (idempotently) the per-app buildx builder
// and returns its name, or "" when buildx is unavailable on the host so
// callers can fall back to the shared docker-daemon builder with a log
// warning. The builder container is still privileged (BuildKit in Docker
// requires it; rootless needs host seccomp/apparmor setup we cannot assume)
// but it is per-app, cache-isolated, resource-limited, and on the build
// network instead of the tenant network.
func (p *Pipeline) ensureBuildkitBuilder(client *ssh.Client, req Request) string {
	name := builderNameFor(req)
	script := fmt.Sprintf(`set -eu
docker buildx version >/dev/null 2>&1 || exit 3
docker network inspect %s >/dev/null 2>&1 || docker network create %s >/dev/null
if ! docker buildx inspect %s >/dev/null 2>&1; then
  docker buildx create --name %s --driver docker-container \
    --driver-opt image=%s \
    --driver-opt network=%s \
    --driver-opt memory=4g \
    --driver-opt cpu-quota=200000 \
    --driver-opt cpu-period=100000 >/dev/null
fi
docker buildx inspect --bootstrap %s >/dev/null
`, buildNetwork, buildNetwork, name, name, buildkitImage, buildNetwork, name)
	if _, errOut, err := sshx.Run(client, script); err != nil {
		p.log("build", "per-app BuildKit builder unavailable, falling back to shared builder: "+strings.TrimSpace(errOut))
		return ""
	}
	return name
}

// dockerBuildArgs returns the argv prefix for an image build, using the
// per-app builder when available. --load puts the result in the host
// docker image store, matching plain `docker build` behaviour.
func dockerBuildPrefix(builder string) []string {
	if builder == "" {
		return []string{"docker", "build"}
	}
	return []string{"docker", "buildx", "build", "--builder", builder, "--load", "--provenance=false"}
}

// railpackInstallScript downloads the pinned Railpack release tarball,
// verifies its SHA256 (fail closed), and installs the binary. An existing
// binary is only reused when it reports the pinned version.
func railpackInstallScript() string {
	return fmt.Sprintf(`set -euo pipefail
export PATH="/usr/local/bin:/usr/bin:$HOME/.local/bin:$PATH"
if command -v railpack >/dev/null 2>&1 && railpack --version 2>/dev/null | grep -q %s; then
  exit 0
fi
arch="$(uname -m)"
case "$arch" in
  x86_64) want=%s ;;
  aarch64|arm64) arch=aarch64; want=%s ;;
  *) echo "unsupported architecture for railpack: $arch" >&2; exit 1 ;;
esac
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
url="https://github.com/railwayapp/railpack/releases/download/%s/railpack-%s-${arch}-unknown-linux-musl.tar.gz"
curl -fsSL --proto '=https' --tlsv1.2 "$url" -o "$tmp/railpack.tar.gz"
echo "${want}  $tmp/railpack.tar.gz" | sha256sum -c - >/dev/null
tar -xzf "$tmp/railpack.tar.gz" -C "$tmp"
dest=/usr/local/bin/railpack
if [ ! -w /usr/local/bin ]; then
  mkdir -p "$HOME/.local/bin"
  dest="$HOME/.local/bin/railpack"
fi
install -m 0755 "$tmp/railpack" "$dest"
"$dest" --version >/dev/null
`, shellSingleQuote(strings.TrimPrefix(railpackVersion, "v")),
		railpackChecksums["x86_64"], railpackChecksums["aarch64"],
		railpackVersion, railpackVersion)
}

func (p *Pipeline) ensureRailpack(client *ssh.Client) error {
	p.log("prepare", "Ensuring pinned railpack "+railpackVersion+" on build server…")
	_, errOut, err := sshx.Run(client, railpackInstallScript())
	if err != nil {
		return fmt.Errorf("install railpack %s: %v %s", railpackVersion, err, errOut)
	}
	return nil
}

func (p *Pipeline) deployRailpack(ctx context.Context, buildClient, deployClient *ssh.Client, req Request) error {
	if req.App.GitRepository == "" {
		return fmt.Errorf("git repository is required for railpack builds")
	}
	name := containerNameFor(req)
	workdir := "/data/dockfin/applications/" + req.App.ID.String()
	imageTag := "dockfin/" + req.App.ID.String() + ":latest"
	if req.PullRequestID > 0 {
		workdir = fmt.Sprintf("/data/dockfin/applications/%s-pr-%d", req.App.ID.String(), req.PullRequestID)
		imageTag = fmt.Sprintf("dockfin/%s-pr-%d:latest", req.App.ID.String(), req.PullRequestID)
	}

	p.log("prepare", "Preparing railpack workdir "+workdir)
	_, errOut, err := sshx.RunArgs(buildClient, "mkdir", "-p", workdir)
	if err != nil {
		return fmt.Errorf("mkdir: %v %s", err, errOut)
	}

	if err := p.gitClone(ctx, buildClient, req, workdir+"/src"); err != nil {
		return err
	}
	if err := p.runPreDeployCommand(buildClient, req, workdir); err != nil {
		return err
	}

	if sha := p.resolveGitHEAD(buildClient, workdir+"/src"); sha != "" {
		req.CommitSHA = sha
	}

	if p.shouldSkipRebuild(buildClient, req, imageTag) {
		p.log("build", "Skipping rebuild — image unchanged")
		if err := p.transferIfNeeded(ctx, buildClient, deployClient, req, imageTag); err != nil {
			return err
		}
		if err := p.runBuiltImage(ctx, deployClient, req, name, imageTag); err != nil {
			return err
		}
		p.persistDeployedCommit(buildClient, req, workdir+"/src")
		return nil
	}

	srcDir := workdir + "/src"
	base := strings.TrimSpace(req.App.BaseDirectory)
	if base != "" && base != "/" && base != "." {
		joined := services.JoinBaseAndComposePath(base, "/")
		rel := strings.Trim(strings.TrimPrefix(joined, "/"), "/")
		for _, seg := range strings.Split(rel, "/") {
			if seg == ".." {
				return fmt.Errorf("invalid base directory %q", base)
			}
		}
		if rel != "" {
			srcDir = srcDir + "/" + rel
		}
	}

	if err := p.ensureRailpack(buildClient); err != nil {
		return err
	}
	builder := p.ensureBuildkitBuilder(buildClient, req)
	p.log("build", "Building with railpack CLI")
	envFlags, err := p.railpackEnvFlags(ctx, req)
	if err != nil {
		return err
	}
	envFlags += railpackCommandEnv(req.App)
	noCache := ""
	if req.ForceRebuild || (req.App != nil && req.App.IsDisableBuildCache) {
		noCache = " --no-cache"
	}
	// Per-app BuildKit: reuse the buildx builder container when available;
	// otherwise a per-app standalone container with its own cache volume,
	// resource limits, and the build network. Never the old shared
	// dockfin-buildkit with a floating :latest image.
	buildkitHost := "docker-container://buildx_buildkit_" + builder + "0"
	standalone := ""
	if builder == "" {
		bkName := builderNameFor(req)
		buildkitHost = "docker-container://" + bkName
		standalone = fmt.Sprintf(`docker network inspect %s >/dev/null 2>&1 || docker network create %s >/dev/null
if ! docker ps --format '{{.Names}}' 2>/dev/null | grep -qx %s; then
  docker rm -f %s >/dev/null 2>&1 || true
  docker run -d --privileged --name %s --network %s --memory=4g --cpus=2 --pids-limit=1024 -v %s-cache:/var/lib/buildkit %s >/dev/null
fi
`, buildNetwork, buildNetwork, bkName, bkName, bkName, buildNetwork, bkName, buildkitImage)
	}
	buildCmd := fmt.Sprintf(
		`set -euo pipefail
export PATH="/usr/local/bin:/usr/bin:$HOME/.local/bin:$PATH"
%s
export BUILDKIT_HOST=%s
cd %s
railpack build . --name %s%s%s
`,
		standalone, shellSingleQuote(buildkitHost),
		shellSingleQuote(srcDir), shellSingleQuote(imageTag), noCache, envFlags,
	)
	// The build command embeds --env secret values; run it from a 0600
	// script so they never appear in the remote shell argv (ps).
	scriptPath := workdir + "/.dockfin-railpack.sh"
	if werr := sshx.WriteFilePrivate(buildClient, scriptPath, []byte(buildCmd)); werr != nil {
		return fmt.Errorf("write railpack script: %w", werr)
	}
	_, errOut, err = sshx.RunArgs(buildClient, "sh", scriptPath)
	_, _, _ = sshx.RunArgs(buildClient, "rm", "-f", scriptPath)
	if err != nil {
		return fmt.Errorf("railpack build failed: %v %s", err, errOut)
	}

	if err := p.transferIfNeeded(ctx, buildClient, deployClient, req, imageTag); err != nil {
		return err
	}
	if err := p.runBuiltImage(ctx, deployClient, req, name, imageTag); err != nil {
		return err
	}
	p.persistDeployedCommit(buildClient, req, workdir+"/src")
	return nil
}
func (p *Pipeline) railpackEnvFlags(ctx context.Context, req Request) (string, error) {
	// Buildtime vars only: railpack --env values are baked into the
	// image environment, so passing every resolved runtime secret
	// (the old behaviour) leaked them to anyone who can pull/inspect
	// the image. Runtime vars are injected again at container start.
	_, envMap, err := p.dockerBuildtimeEnv(ctx, req)
	if err != nil {
		return "", err
	}
	if len(envMap) == 0 {
		return "", nil
	}
	keys := make([]string, 0, len(envMap))
	for k := range envMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		v := envMap[k]
		// Skip empty / multiline secrets that would break the remote shell.
		if v == "" || strings.ContainsAny(v, "\n\r") {
			continue
		}
		b.WriteString(" --env ")
		b.WriteString(shellSingleQuote(k + "=" + v))
	}
	return b.String(), nil
}

func (p *Pipeline) deployCompose(ctx context.Context, client *ssh.Client, req Request) error {
	workdir := "/data/dockfin/applications/" + req.App.ID.String()
	project := "dockfin-" + req.App.ID.String()[:8]
	if req.PullRequestID > 0 {
		workdir = fmt.Sprintf("/data/dockfin/applications/%s-pr-%d", req.App.ID.String(), req.PullRequestID)
		project = fmt.Sprintf("dockfin-%s-pr-%d", req.App.ID.String()[:8], req.PullRequestID)
	}
	p.log("prepare", "Preparing compose workdir "+workdir)
	_, errOut, err := sshx.RunArgs(client, "mkdir", "-p", workdir+"/src")
	if err != nil {
		return fmt.Errorf("mkdir: %v %s", err, errOut)
	}

	rawCompose := strings.TrimSpace(req.App.DockerComposeRaw)
	if req.App.GitRepository != "" {
		if err := p.gitClone(ctx, client, req, workdir+"/src"); err != nil {
			return err
		}
	} else if rawCompose != "" {
		p.log("prepare", "Using pasted docker_compose_raw (no Git)")
		composeFile := workdir + "/src/docker-compose.yaml"
		if err := sshx.WriteFilePrivate(client, composeFile, []byte(rawCompose+"\n")); err != nil {
			return fmt.Errorf("write compose: %w", err)
		}
		req.App.DockerComposeLocation = "/docker-compose.yaml"
	} else {
		return fmt.Errorf("git repository or docker_compose_raw is required for dockercompose")
	}
	if err := p.runPreDeployCommand(client, req, workdir); err != nil {
		return err
	}
	composePath, loc, err := p.resolveComposePath(client, req, workdir+"/src")
	if err != nil {
		return err
	}
	if loc != "" && req.PullRequestID == 0 && p.Store != nil && loc != req.App.DockerComposeLocation {
		req.App.DockerComposeLocation = loc
		_ = p.Store.UpdateApplication(context.Background(), req.App)
		p.log("prepare", "Using compose file "+loc)
	}
	deployPath := composePath

	if publicPreview(req) && !req.App.ComposePrepare {
		return fmt.Errorf("compose prepare must be enabled for public PR previews (raw compose from a fork could claim host resources)")
	}
	if previewRequiresComposePrepare(req) && !req.App.ComposePrepare {
		return fmt.Errorf("compose prepare must be enabled for network-isolated previews (raw compose could join the production network); enable compose prepare or allow preview access to the production network")
	}
	if req.App.ComposePrepare {
		adapted, err := p.adaptComposeForDockfin(ctx, client, req, composePath)
		if err != nil {
			return err
		}
		deployPath = adapted
	} else {
		p.log("prepare", "Compose prepare disabled — deploying repository file as-is")
	}

	// Write Dockfin env as a sidecar file (never overwrite the repo's .env).
	envFile, envErr := p.writeComposeEnvFile(ctx, client, req, deployPath)
	if envErr != nil {
		// Continuing would start the stack with compose-file default values
		// in place of the configured secrets.
		return fmt.Errorf("write compose env file: %w", envErr)
	}

	logout, err := p.dockerLoginIfNeeded(ctx, client, req)
	if err != nil {
		return err
	}
	defer logout()

	if req.Destination.Kind == "swarm" {
		p.log("run", "docker stack deploy")
		// swarm stack deploy has no --env-file; vars should already be baked via prepare when enabled.
		_, errOut, err = sshx.RunArgs(client, "docker", "stack", "deploy", "-c", deployPath, "--with-registry-auth", project)
	} else {
		p.log("run", "docker compose up -d")
		buildCmd := strings.TrimSpace(req.App.DockerComposeCustomBuildCommand)
		startCmd := strings.TrimSpace(req.App.DockerComposeCustomStartCommand)
		if publicPreview(req) && (buildCmd != "" || startCmd != "") {
			// Custom commands run on the host over untrusted PR code.
			p.log("run", "warning: custom compose build/start commands are disabled for public PR previews; using default compose build/up")
			buildCmd, startCmd = "", ""
		}
		noCache := req.ForceRebuild || req.App.IsDisableBuildCache
		if buildCmd != "" || startCmd != "" {
			if buildCmd != "" {
				if noCache && !strings.Contains(buildCmd, "--no-cache") {
					p.log("run", "warning: disable build cache is on but custom build command may still use cache — add --no-cache to the command")
				}
				p.log("run", "custom compose build")
				_, errOut, err = sshx.Run(client, fmt.Sprintf("cd %s && %s", shellQuotePath(workdir), buildCmd))
				if err != nil {
					return fmt.Errorf("custom build: %v %s", err, errOut)
				}
			} else if noCache {
				buildArgs := []string{"docker", "compose", "-p", project}
				if envFile != "" {
					buildArgs = append(buildArgs, "--env-file", envFile)
				}
				buildArgs = append(buildArgs, "-f", deployPath, "build", "--no-cache")
				p.log("run", "docker compose build --no-cache (before custom start)")
				_, errOut, err = sshx.RunArgs(client, buildArgs...)
				if err != nil {
					return fmt.Errorf("compose build: %v %s", err, errOut)
				}
			}
			if startCmd != "" {
				p.log("run", "custom compose start")
				_, errOut, err = sshx.Run(client, fmt.Sprintf("cd %s && %s", shellQuotePath(workdir), startCmd))
			} else {
				args := []string{"docker", "compose", "-p", project}
				if envFile != "" {
					args = append(args, "--env-file", envFile)
				}
				args = append(args, "-f", deployPath, "up", "-d", "--remove-orphans")
				_, errOut, err = sshx.RunArgs(client, args...)
			}
		} else if noCache {
			buildArgs := []string{"docker", "compose", "-p", project}
			if envFile != "" {
				buildArgs = append(buildArgs, "--env-file", envFile)
			}
			buildArgs = append(buildArgs, "-f", deployPath, "build", "--no-cache")
			p.log("run", "docker compose build --no-cache")
			_, errOut, err = sshx.RunArgs(client, buildArgs...)
			if err != nil {
				return fmt.Errorf("compose build: %v %s", err, errOut)
			}
			args := []string{"docker", "compose", "-p", project}
			if envFile != "" {
				args = append(args, "--env-file", envFile)
			}
			args = append(args, "-f", deployPath, "up", "-d", "--remove-orphans")
			_, errOut, err = sshx.RunArgs(client, args...)
		} else {
			args := []string{"docker", "compose", "-p", project}
			if envFile != "" {
				args = append(args, "--env-file", envFile)
			}
			args = append(args, "-f", deployPath, "up", "-d", "--build", "--remove-orphans")
			_, errOut, err = sshx.RunArgs(client, args...)
		}
	}
	if err != nil {
		return fmt.Errorf("compose deploy: %v %s", err, errOut)
	}
	if err := p.runPostDeployCommand(client, req, ""); err != nil {
		return err
	}
	p.log("finalize", "Compose stack is up")
	if p.Store != nil && req.PullRequestID == 0 {
		_ = p.Store.UpdateApplicationStatus(context.Background(), req.App.ID, "running")
	}
	if p.Store != nil && req.PullRequestID > 0 {
		_ = p.Store.UpdatePreviewStatus(context.Background(), req.TeamID, req.App.ID, req.PullRequestID, "running")
	}
	if err := p.fanOutAdditionalDestinations(ctx, client, req, ""); err != nil {
		return err
	}
	return nil
}

// resolveComposePath picks the compose file after clone.
// Tries the configured location first; if missing (or empty/auto), scans common names.
// Returns absolute remote path and repo-relative location ("/docker-compose.yml").
func (p *Pipeline) resolveComposePath(client *ssh.Client, req Request, srcDir string) (absPath, location string, err error) {
	// Coolify: base_directory + docker_compose_location → effective path.
	joined := services.JoinBaseAndComposePath(req.App.BaseDirectory, req.App.DockerComposeLocation)
	preferred := services.NormalizeComposeLocation(joined)
	if preferred == "" && strings.TrimSpace(req.App.DockerComposeLocation) != "" &&
		strings.TrimSpace(req.App.DockerComposeLocation) != "auto" &&
		strings.TrimSpace(req.App.DockerComposeLocation) != "auto-detect" {
		// Fall back to location alone when join produced nothing useful.
		preferred = services.NormalizeComposeLocation(req.App.DockerComposeLocation)
	}
	if req.App.DockerComposeLocation != "" && preferred == "" &&
		strings.TrimSpace(req.App.DockerComposeLocation) != "auto" &&
		strings.TrimSpace(req.App.DockerComposeLocation) != "auto-detect" {
		return "", "", fmt.Errorf("invalid compose path")
	}
	if preferred != "" {
		rel := strings.TrimPrefix(preferred, "/")
		candidate := srcDir + "/" + rel
		// Ensure candidate stays under srcDir.
		if !strings.HasPrefix(candidate, srcDir+"/") && candidate != srcDir {
			return "", "", fmt.Errorf("compose path escapes repository")
		}
		if remoteFileExists(client, candidate) {
			if err := ensureRemoteUnderDir(client, srcDir, candidate); err != nil {
				return "", "", err
			}
			return candidate, preferred, nil
		}
		p.log("prepare", fmt.Sprintf("Compose path %s not found — auto-detecting…", preferred))
	} else {
		p.log("prepare", "Compose path empty — auto-detecting…")
	}

	found, findErr := p.findComposeFilesRemote(client, srcDir)
	if findErr != nil {
		return "", "", findErr
	}
	best := services.PreferComposeFile(found)
	if best == "" {
		hint := "docker-compose.yaml / docker-compose.yml / compose.yaml"
		if preferred != "" {
			return "", "", fmt.Errorf("compose file %s not found (also searched for %s)", preferred, hint)
		}
		return "", "", fmt.Errorf("no compose file found in repository (looked for %s under the repo, max depth 3)", hint)
	}
	if len(found) > 1 {
		p.log("prepare", fmt.Sprintf("Found %d compose files; using %s", len(found), best))
	} else {
		p.log("prepare", "Auto-detected compose file "+best)
	}
	foundPath := srcDir + "/" + strings.TrimPrefix(best, "/")
	if err := ensureRemoteUnderDir(client, srcDir, foundPath); err != nil {
		return "", "", err
	}
	return foundPath, best, nil
}

// ensureRemoteUnderDir rejects a symlinked file that resolves outside dir:
// a repo (or a previous deploy) must not point the compose deploy at another
// tenant's stack or a host config file.
func ensureRemoteUnderDir(client *ssh.Client, dir, file string) error {
	// Fail closed: this check is the only thing stopping a symlinked
	// compose file in the repo from pointing at another tenant's stack
	// (or /data/dockfin). If the path cannot be resolved, refuse.
	out, _, err := sshx.RunArgs(client, "readlink", "-f", file)
	if err != nil {
		out, _, err = sshx.RunArgs(client, "realpath", file)
		if err != nil {
			return fmt.Errorf("cannot resolve compose path %s", file)
		}
	}
	real := strings.TrimSpace(out)
	dirOut, _, derr := sshx.RunArgs(client, "readlink", "-f", dir)
	if derr != nil {
		dirOut, _, derr = sshx.RunArgs(client, "realpath", dir)
	}
	realDir := strings.TrimSpace(dirOut)
	if derr != nil || real == "" || realDir == "" {
		return fmt.Errorf("cannot resolve compose path %s", file)
	}
	if real != realDir && !strings.HasPrefix(real, realDir+"/") {
		return fmt.Errorf("compose path %s resolves outside the repository", file)
	}
	return nil
}

func remoteFileExists(client *ssh.Client, path string) bool {
	_, _, err := sshx.RunArgs(client, "test", "-f", path)
	return err == nil
}

func (p *Pipeline) findComposeFilesRemote(client *ssh.Client, srcDir string) ([]string, error) {
	// -maxdepth 3 ≡ local WalkDir (dirs up to depth 2): ./a/b/compose.yml is included.
	// -iname for case-insensitive names on Linux remotes.
	script := fmt.Sprintf(`cd %s && find . -maxdepth 3 \( -iname 'docker-compose.yaml' -o -iname 'docker-compose.yml' -o -iname 'compose.yaml' -o -iname 'compose.yml' \) ! -path './.git/*' ! -path '*/node_modules/*' ! -path '*/vendor/*' ! -path '*/.venv/*' 2>/dev/null | sed 's|^\./||' || true`, shellSingleQuote(srcDir))
	out, errOut, err := sshx.Run(client, script)
	if err != nil {
		// Fall back to root-only probes when find is unavailable.
		p.log("prepare", fmt.Sprintf("find compose warning: %v %s — trying root filenames", err, errOut))
		var found []string
		for _, name := range services.CommonComposeFilenames {
			candidate := srcDir + "/" + name
			if remoteFileExists(client, candidate) {
				found = append(found, "/"+name)
			}
		}
		return services.SortComposeFiles(found), nil
	}
	var found []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, "..") {
			continue
		}
		found = append(found, "/"+strings.TrimPrefix(filepath.ToSlash(line), "/"))
	}
	return services.SortComposeFiles(found), nil
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// adaptComposeForDockfin reads the cloned compose file, runs PrepareCompose (Traefik
// labels, shared network, strip host ports, magic env), and writes docker-compose.dockfin.yml
// beside the original so relative build contexts stay valid.
func (p *Pipeline) adaptComposeForDockfin(ctx context.Context, client *ssh.Client, req Request, composePath string) (string, error) {
	p.log("prepare", "Adapting compose for Dockfin (Traefik, network, ports)…")
	raw, errOut, err := sshx.RunArgs(client, "cat", composePath)
	if err != nil {
		return "", fmt.Errorf("read compose %s: %v %s", composePath, err, errOut)
	}
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("compose file is empty: %s", composePath)
	}
	if publicPreview(req) {
		if err := services.CheckPreviewComposeSafety(raw); err != nil {
			return "", err
		}
	}

	domainList := strings.TrimSpace(req.App.FQDN)
	if req.PullRequestID > 0 {
		domainList = strings.TrimSpace(req.PreviewFQDN)
	}
	// Auto HTTPS + Let's Encrypt for custom domains; magic sslip/nip stay http://.
	baseURL := proxy.AutoPublicURL(domainList)
	routerName := req.App.Name + "-" + req.App.ID.String()[:8]
	if req.PullRequestID > 0 {
		routerName = fmt.Sprintf("%s-pr-%d", req.App.Name, req.PullRequestID)
	}
	// Non-empty PortsExposes overrides; empty → auto-detect from compose (# port:, ports:).
	port := services.DetectProxyPortForGitCompose(raw, req.App.PortsExposes)
	opts := services.PrepareOpts{
		ServiceID:         req.App.ID.String(),
		Network:           "",
		BaseURL:           baseURL,
		FQDN:              domainList,
		RouterName:        routerName,
		Port:              port,
		Redirect:          req.App.Redirect,
		RedirectPermanent: req.App.RedirectPermanent,
		SkipHTTPSRedirect: !req.App.IsForceHTTPS,
	}
	if req.Destination != nil {
		opts.Network = req.Destination.Network
	}
	if req.Server != nil {
		opts.ProxyType = req.Server.ProxyType
	}
	// Per-unit domains route each host to its own compose unit/port.
	// Preview deploys keep the single preview FQDN — production unit
	// domains must never land on a PR stack.
	if req.PullRequestID == 0 {
		domains := services.ParseComposeDomainsJSON(req.App.DockerComposeDomains)
		routes := services.ComposeDomainRoutes(domains, req.App.Redirect, req.App.RedirectPermanent, req.App.IsForceHTTPS)
		if len(routes) > 0 {
			opts.Routes = services.AppendUncoveredHosts(routes, domainList)
			for _, r := range opts.Routes {
				p.log("prepare", fmt.Sprintf("Route %s → %s:%s", strings.Join(r.Hosts, ","), r.Unit, r.Port))
			}
		}
	}
	// All stack services join the internal network (environment network,
	// or the isolated preview network for previews without production
	// access); only routed units also join shared (PrepareCompose).
	// The network itself is ensured in Run / fan-out before compose up.
	opts.InternalNetwork = deployInternalNetwork(req)
	if p.Store != nil {
		envMap, err := p.composeExistingEnv(ctx, req)
		if err != nil {
			return "", err
		}
		opts.ExistingEnv = envMap
	}
	if user := strings.TrimSpace(req.App.HTTPBasicAuthUsername); user != "" && strings.TrimSpace(req.App.HTTPBasicAuthPasswordEnc) != "" {
		// Fail closed like the single-container path: a decrypt
		// failure must not silently deploy the stack without the
		// configured basic auth.
		if strings.ContainsAny(user, " \t\r\n:,") {
			return "", fmt.Errorf("invalid basic auth username")
		}
		if p.Store == nil {
			return "", fmt.Errorf("basic auth is configured but the store is unavailable")
		}
		plain, err := p.Store.Box.DecryptString(req.App.HTTPBasicAuthPasswordEnc)
		if err != nil || plain == "" {
			return "", fmt.Errorf("basic auth password cannot be decrypted; refusing to deploy without authentication")
		}
		opts.BasicAuthUsers = htpasswdBcryptCompose(user, plain)
		if opts.BasicAuthUsers == "" {
			return "", fmt.Errorf("hash basic auth password failed; refusing to deploy without authentication")
		}
	}
	opts.ExtraLabels = proxy.ParseCustomLabels(req.App.CustomLabels)
	if req.App.IsGPUEnabled {
		opts.GPUEnabled = true
		opts.GPUCount = req.App.GPUCount
		p.log("prepare", "GPU enabled — injecting gpus + deploy.resources device reservation (compose)")
	}
	if rp := strings.TrimSpace(req.App.CustomDockerRestartPolicy); rp != "" {
		opts.RestartPolicy = rp
	}
	if req.App.CustomDockerStopTimeout > 0 {
		opts.StopGracePeriodSec = req.App.CustomDockerStopTimeout
	}
	if req.Destination != nil && req.Destination.Kind == "swarm" {
		opts.SwarmReplicas = req.App.SwarmReplicas
		opts.SwarmWorkersOnly = req.App.IsSwarmOnlyWorkerNodes
		for _, c := range strings.FieldsFunc(req.App.SwarmPlacementConstraints, func(r rune) bool {
			return r == ',' || r == '\n' || r == ';'
		}) {
			c = strings.TrimSpace(c)
			if c != "" {
				opts.SwarmPlacementConstraints = append(opts.SwarmPlacementConstraints, c)
			}
		}
	}

	prepared, magicEnv, err := services.PrepareCompose(raw, opts)
	if err != nil {
		return "", fmt.Errorf("prepare compose: %w", err)
	}

	// Keep prepared file next to the original so build: . / relative volumes resolve.
	dir := composePath
	if i := strings.LastIndex(composePath, "/"); i >= 0 {
		dir = composePath[:i]
	}
	preparedPath := dir + "/docker-compose.dockfin.yml"
	if err := sshx.WriteFilePrivate(client, preparedPath, []byte(prepared)); err != nil {
		return "", fmt.Errorf("write prepared compose: %w", err)
	}
	// Prepared compose embeds magic passwords / basic-auth hashes.
	_, _, _ = sshx.RunArgs(client, "chmod", "600", preparedPath)
	p.log("prepare", fmt.Sprintf("Wrote adapted compose %s (proxy port %s)", preparedPath, port))

	// Persist magic secrets/URLs into application env so redeploys reuse passwords.
	if req.PullRequestID == 0 {
		p.syncApplicationComposeEnv(ctx, req, raw, prepared, magicEnv)
	}
	return preparedPath, nil
}

func (p *Pipeline) composeExistingEnv(ctx context.Context, req Request) (map[string]string, error) {
	if p.Store == nil || req.App == nil {
		return nil, nil
	}
	var projectID, envID, serverID *uuid.UUID
	envID = &req.App.EnvironmentID
	if req.Destination != nil {
		serverID = &req.Destination.ServerID
	}
	if env, err := p.Store.GetEnvironment(ctx, req.TeamID, req.App.EnvironmentID); err == nil {
		projectID = &env.ProjectID
	}
	var (
		m   map[string]string
		err error
	)
	if publicPreview(req) {
		m, err = p.Store.ResolvedEnvMapPreviewOnly(ctx, req.TeamID, "application", req.App.ID)
	} else if req.PullRequestID > 0 {
		m, err = p.Store.ResolvedEnvMapPreview(ctx, req.TeamID, "application", req.App.ID, projectID, envID, serverID)
	} else {
		m, err = p.Store.ResolvedEnvMap(ctx, req.TeamID, "application", req.App.ID, projectID, envID, serverID)
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}

// writeComposeEnvFile writes Dockfin-managed vars to .env.dockfin (does not clobber repo .env).
// Returns the remote path when a file was written, or "" when there was nothing to write.
func (p *Pipeline) writeComposeEnvFile(ctx context.Context, client *ssh.Client, req Request, composePath string) (string, error) {
	envMap, err := p.composeExistingEnv(ctx, req)
	if err != nil {
		return "", err
	}
	if len(envMap) == 0 {
		return "", nil
	}
	dir := composePath
	if i := strings.LastIndex(composePath, "/"); i >= 0 {
		dir = composePath[:i]
	}
	envPath := dir + "/.env.dockfin"
	body := services.FormatEnvFile(envMap)
	if err := sshx.WriteFilePrivate(client, envPath, []byte(body)); err != nil {
		return "", err
	}
	_, _, _ = sshx.RunArgs(client, "chmod", "600", envPath)
	p.log("prepare", "Wrote compose env file "+envPath)
	return envPath, nil
}

// syncApplicationComposeEnv stores Coolify-style SERVICE_* values on the application
// so redeploy reuses passwords and the Environment Variables UI shows URLs.
func (p *Pipeline) syncApplicationComposeEnv(ctx context.Context, req Request, raw, prepared string, fullEnv map[string]string) {
	if p.Store == nil || req.App == nil {
		return
	}
	// Persist compose preview for the General page (raw + deployable).
	preparedStore := prepared
	if !req.App.ComposePrepare {
		preparedStore = raw
	}
	if err := p.Store.UpdateApplicationComposePreview(ctx, req.TeamID, req.App.ID, raw, preparedStore); err != nil {
		p.log("prepare", "Warning: could not persist compose preview: "+err.Error())
	}

	ui := services.CoolifyEnvForUI(raw, fullEnv)
	if len(ui) == 0 {
		ui = services.CoolifyEnvForUI(raw, services.ExtractMagicEnv(prepared))
	}
	for key, val := range ui {
		preserve := strings.HasPrefix(key, "SERVICE_PASSWORD_") ||
			strings.HasPrefix(key, "SERVICE_BASE64_") ||
			strings.HasPrefix(key, "SERVICE_HEX_") ||
			strings.HasPrefix(key, "SERVICE_USER_")
		bypassLock := strings.HasPrefix(key, "SERVICE_URL_") || strings.HasPrefix(key, "SERVICE_FQDN_")
		_, err := p.Store.UpsertEnvVar(ctx, req.TeamID, "application", req.App.ID, store.UpsertEnvVarInput{
			Key:        key,
			Value:      val,
			Runtime:    true,
			Buildtime:  !preserve, // URL/FQDN may be buildtime; magic secrets never
			Literal:    true,
			KeepValue:  preserve,
			BypassLock: bypassLock,
		})
		if err != nil {
			p.log("prepare", "Warning: could not sync env "+key+": "+err.Error())
		}
	}
	// Always sync ${VAR}/:- /:? refs even when there are no SERVICE_* magic keys.
	for _, ref := range services.ComposeEnvForUI(raw) {
		_, err := p.Store.UpsertEnvVar(ctx, req.TeamID, "application", req.App.ID, store.UpsertEnvVarInput{
			Key:           ref.Key,
			Value:         ref.Value,
			Runtime:       true,
			Buildtime:     ref.Buildtime,
			Literal:       true,
			Comment:       ref.Comment,
			KeepValue:     true,
			PreserveFlags: true,
		})
		if err != nil {
			p.log("prepare", "Warning: could not sync compose env "+ref.Key+": "+err.Error())
		}
	}
}

func containerName(app *store.Application) string {
	return "dockfin-" + app.ID.String()
}

func containerNameFor(req Request) string {
	if req.PullRequestID > 0 && req.App != nil {
		return fmt.Sprintf("dockfin-%s-pr-%d", req.App.ID.String(), req.PullRequestID)
	}
	if req.App == nil {
		return ""
	}
	if req.App.IsConsistentContainerNameEnabled {
		if custom := sanitizeContainerName(req.App.CustomInternalName); custom != "" {
			name := custom
			if !strings.HasPrefix(name, "dockfin-") {
				name = "dockfin-" + name
			}
			// A custom name must not be able to claim the proxy, the
			// maintenance container, or another application's
			// dockfin-<uuid> container (cutover does docker rm -f <name>).
			if name == "dockfin-proxy" || name == "dockfin-maintenance" ||
				name == "dockfin-buildkit" || name == "dockfin-dockfin" ||
				name == "dockfin-updater" || name == "dockfin-postgres" ||
				name == "dockfin-redis" || name == "dockfin-sentinel" ||
				name == "dockfin-cloudflared" || isDockfinUUIDName(name) ||
				strings.HasPrefix(name, "dockfin-db-") ||
				strings.HasPrefix(name, "dockfin-svc-") ||
				strings.HasPrefix(name, "dockfin-env-") ||
				strings.HasPrefix(name, "dockfin-bk-") ||
				(len(name) > 16 && name[16] == '-' && isHex8(name[8:16])) ||
				strings.HasSuffix(name, "-new") || strings.HasSuffix(name, "-cutover") {
				// fall through to the uuid name
			} else {
				return name
			}
		}
	}
	return containerName(req.App)
}

var dockfinUUIDNameRe = regexp.MustCompile(`^dockfin-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(-pr-[0-9]+)?$`)

func isDockfinUUIDName(name string) bool { return dockfinUUIDNameRe.MatchString(name) }

func isHex8(s string) bool {
	if len(s) != 8 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func firstHost(fqdn string) string {
	return proxy.PrimaryHost(fqdn)
}

func firstPort(ports string) string {
	parts := strings.FieldsFunc(ports, func(r rune) bool {
		return r == ',' || r == ' ' || r == ';'
	})
	for _, part := range parts {
		part = strings.TrimSpace(part)
		// Accept "3000" and "3000:80" (expose:internal) forms.
		if i := strings.LastIndex(part, ":"); i >= 0 {
			part = part[i+1:]
		}
		if n, err := strconv.Atoi(part); err == nil && n >= 1 && n <= 65535 {
			return part
		}
	}
	return "80"
}

func htpasswdBcrypt(user, pass string) string {
	h, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	if err != nil {
		return ""
	}
	return user + ":" + string(h)
}

// htpasswdBcryptCompose doubles `$` so Docker Compose variable substitution
// leaves a single `$` for Traefik. Docker run -l (shell-quoted) must use htpasswdBcrypt.
func htpasswdBcryptCompose(user, pass string) string {
	return strings.ReplaceAll(htpasswdBcrypt(user, pass), "$", "$$")
}

func (p *Pipeline) volumeArgs(ctx context.Context, client *ssh.Client, req Request) ([]string, error) {
	if p.Store == nil || req.App == nil || req.App.BuildPack == "dockercompose" {
		return nil, nil
	}
	vols, err := p.Store.ListVolumes(ctx, req.TeamID, "application", req.App.ID)
	if err != nil {
		return nil, err
	}
	if len(vols) == 0 {
		return nil, nil
	}
	var args []string
	for _, v := range vols {
		host, err := appVolumeHost(ctx, p, req, v)
		if err != nil {
			return nil, err
		}
		content := ""
		if v.IsFile {
			content, err = p.Store.VolumeContent(ctx, req.TeamID, v.ID)
			if err != nil {
				return nil, err
			}
		}
		if err := storagemount.Prepare(client, host, v.IsFile, content); err != nil {
			return nil, err
		}
		mount := strings.TrimSpace(v.MountPath)
		if !strings.HasPrefix(mount, "/") {
			mount = "/" + mount
		}
		if mount == "/" || strings.ContainsAny(mount, ":\n\r\x00") {
			return nil, fmt.Errorf("invalid volume mount path %q", v.MountPath)
		}
		args = append(args, "-v", host+":"+mount)
	}
	return args, nil
}

// appVolumeHost allows an application to mount one SQLite data directory on the same server.
// Every other host path still goes through the normal reserved-path check.
func appVolumeHost(ctx context.Context, p *Pipeline, req Request, v store.Volume) (string, error) {
	if id, ok := database.SqliteDataDirID(v.HostPath); ok {
		dbID, err := uuid.Parse(id)
		if err != nil {
			return "", fmt.Errorf("sqlite data directory is not a database")
		}
		db, err := p.Store.GetDatabase(ctx, req.TeamID, dbID)
		if err != nil {
			return "", fmt.Errorf("sqlite data directory is not a database on this team")
		}
		if db.Engine != "sqlite" {
			return "", fmt.Errorf("only a sqlite database directory can be mounted into an application")
		}
		if v.IsFile {
			return "", fmt.Errorf("sqlite data directory cannot be mounted as a file")
		}
		if req.Destination == nil || db.DestinationID == nil {
			return "", fmt.Errorf("application and sqlite database both need a destination")
		}
		dbDest, err := p.Store.GetDestination(ctx, req.TeamID, *db.DestinationID)
		if err != nil {
			return "", err
		}
		// Compare the server this deploy is using. An additional destination on
		// another machine must not create an empty copy of the data directory.
		if req.Destination.ServerID != dbDest.ServerID {
			return "", fmt.Errorf("sqlite database is not on this server")
		}
		return database.HostDataDir(db.ID.String()), nil
	}
	return storagemount.ResolveHost("application", req.App.ID.String(), v.Name, v.HostPath, v.IsFile)
}

func (p *Pipeline) customDockerRunArgs(app *store.Application) ([]string, error) {
	if app == nil {
		return nil, nil
	}
	opts := splitDockerRunOptions(app.CustomDockerRunOptions)
	if err := validateCustomDockerRunOptions(opts); err != nil {
		return nil, err
	}
	return opts, nil
}

// validateCustomDockerRunOptions is an ALLOWLIST, not a blocklist. The old
// blocklist missed host-escaping / limit-bypassing spellings that docker
// accepts happily: a bare positional token replaces the image (the real
// image becomes its command), -m/-c override the managed memory/CPU
// limits, -h sets the hostname, --link joins another tenant's container,
// --cidfile writes to an arbitrary host path, --group-add/--sysctl/
// --cgroup-parent/--ip/--mac-address/--log-driver/--device-read-bps and
// friends all reach host or neighbour resources. Only options that stay
// inside the container and cannot override Dockfin-managed settings pass.
func validateCustomDockerRunOptions(opts []string) error {
	boolFlags := map[string]bool{
		"--read-only": true, "--init": true, "--tty": true, "--interactive": true,
		"-t": true, "-i": true, "-it": true, "-ti": true,
	}
	valueFlags := map[string]func(string) bool{
		"--cap-drop":            validCapDrop,
		"--user":                validRunUser,
		"-u":                    validRunUser,
		"--workdir":             validRunWorkdir,
		"-w":                    validRunWorkdir,
		"--stop-signal":         validStopSignal,
		"--tmpfs":               validTmpfs,
		"--shm-size":            func(v string) bool { return validByteSize(v, 2<<30) },
		"--pids-limit":          validPidsLimit,
		"--ulimit":              validUlimit,
		"--security-opt":        func(v string) bool { return v == "no-new-privileges" || v == "no-new-privileges:true" },
		"--health-cmd":          func(v string) bool { return v != "" && len(v) <= 512 },
		"--health-interval":     validHealthDuration,
		"--health-timeout":      validHealthDuration,
		"--health-start-period": validHealthDuration,
		"--health-retries":      validPidsLimit,
		"--log-opt":             validLogOpt,
	}
	for i := 0; i < len(opts); i++ {
		opt := opts[i]
		name, value, hasValue := opt, "", false
		if j := strings.IndexByte(opt, '='); j >= 0 && strings.HasPrefix(opt, "--") {
			name, value, hasValue = opt[:j], opt[j+1:], true
		}
		if boolFlags[name] && !hasValue {
			continue
		}
		// Attached short values: -u1000, -w/app.
		if !hasValue && len(name) > 2 && name[0] == '-' && name[1] != '-' {
			if check, ok := valueFlags[name[:2]]; ok {
				if !check(name[2:]) {
					return fmt.Errorf("custom docker run option %s has an invalid value", name[:2])
				}
				continue
			}
		}
		check, ok := valueFlags[name]
		if !ok {
			return fmt.Errorf("custom docker run option %s is not allowed (managed by Dockfin or host-escaping)", name)
		}
		if !hasValue {
			if i+1 >= len(opts) {
				return fmt.Errorf("custom docker run option %s needs a value", name)
			}
			i++
			value = opts[i]
		}
		if !check(value) {
			return fmt.Errorf("custom docker run option %s has an invalid value", name)
		}
	}
	return nil
}

func validCapDrop(v string) bool {
	return regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`).MatchString(v)
}

func validRunUser(v string) bool {
	return regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(:[A-Za-z0-9_][A-Za-z0-9_.-]*)?$`).MatchString(v)
}

func validRunWorkdir(v string) bool {
	return strings.HasPrefix(v, "/") && !strings.Contains(v, "..") &&
		!strings.ContainsAny(v, "\n\r\x00")
}

func validStopSignal(v string) bool {
	return regexp.MustCompile(`^(SIG[A-Z0-9]+|[0-9]{1,2})$`).MatchString(v)
}

func validTmpfs(v string) bool {
	path, opts, _ := strings.Cut(v, ":")
	if !validRunWorkdir(path) || path == "/" {
		return false
	}
	for _, o := range strings.Split(opts, ",") {
		if o == "" {
			continue
		}
		switch {
		case o == "rw" || o == "nosuid" || o == "nodev" || o == "noexec" || o == "exec":
		case strings.HasPrefix(o, "size="):
			if !validByteSize(strings.TrimPrefix(o, "size="), 2<<30) {
				return false
			}
		case strings.HasPrefix(o, "mode="):
			if !regexp.MustCompile(`^mode=[0-7]{3,4}$`).MatchString(o) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// validByteSize accepts docker byte sizes (123, 512k, 64m, 2g) up to max.
func validByteSize(v string, max int64) bool {
	m := regexp.MustCompile(`^([0-9]+)([bkmgBKMG]?)$`).FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || n <= 0 {
		return false
	}
	switch strings.ToLower(m[2]) {
	case "k":
		n <<= 10
	case "m":
		n <<= 20
	case "g":
		n <<= 30
	}
	return n <= max
}

func validPidsLimit(v string) bool {
	n, err := strconv.Atoi(v)
	return err == nil && n >= 1 && n <= 4096
}

func validUlimit(v string) bool {
	name, rest, ok := strings.Cut(v, "=")
	if !ok {
		return false
	}
	switch name {
	case "nofile", "nproc", "core", "fsize", "memlock", "stack", "cpu", "data", "rss", "as", "locks", "msgqueue", "nice", "rtprio", "sigpending":
	default:
		return false
	}
	for _, part := range strings.Split(rest, ":") {
		n, err := strconv.ParseInt(part, 10, 64)
		if err != nil || n < 0 || n > 1<<20 {
			return false
		}
	}
	return true
}

func validHealthDuration(v string) bool {
	d, err := time.ParseDuration(v)
	return err == nil && d >= time.Second && d <= time.Hour
}

func validLogOpt(v string) bool {
	k, val, ok := strings.Cut(v, "=")
	if !ok {
		return false
	}
	switch k {
	case "max-size":
		return validByteSize(val, 1<<30)
	case "max-file":
		n, err := strconv.Atoi(val)
		return err == nil && n >= 1 && n <= 20
	case "compress":
		return val == "true" || val == "false"
	}
	return false
}

func splitDockerRunOptions(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []string
	var cur strings.Builder
	inQuote := rune(0)
	for _, r := range raw {
		switch {
		case inQuote != 0:
			if r == inQuote {
				inQuote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			inQuote = r
		case unicode.IsSpace(r):
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func shellQuotePath(p string) string {
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}

// ownContainerTarget reports whether a pre/post-deploy exec target belongs
// to this application: its own container name, its candidate/cutover names,
// or a compose container of its own project. Anything else (another
// tenant's container, the panel, a database) is refused — docker exec into
// it would be cross-tenant code execution.
func ownContainerTarget(req Request, target string) bool {
	if req.App == nil || target == "" {
		return false
	}
	own := containerNameFor(req)
	if target == own || target == own+"-new" || target == own+"-cutover" {
		return true
	}
	project := "dockfin-" + req.App.ID.String()[:8]
	if req.PullRequestID > 0 {
		project = fmt.Sprintf("dockfin-%s-pr-%d", req.App.ID.String()[:8], req.PullRequestID)
		return strings.HasPrefix(target, project+"-") || strings.HasPrefix(target, project+"_")
	}
	// Production must not exec into a PR preview container of the same
	// app (dockfin-<id8>-pr-<n>-<unit>-1 also carries the prod prefix),
	// and a preview target must not reach production units.
	if regexp.MustCompile(`^` + regexp.QuoteMeta(project) + `[-_]pr[-_][0-9]+[-_]`).MatchString(target) {
		return false
	}
	return strings.HasPrefix(target, project+"-") || strings.HasPrefix(target, project+"_")
}

func (p *Pipeline) runPreDeployCommand(client *ssh.Client, req Request, workdir string) error {
	cmd := strings.TrimSpace(req.App.PreDeploymentCommand)
	if cmd == "" {
		return nil
	}
	p.log("prepare", "Running pre-deployment command")
	if cname := strings.TrimSpace(req.App.PreDeploymentCommandContainer); cname != "" {
		if !ownContainerTarget(req, cname) {
			return fmt.Errorf("pre-deployment command container %q does not belong to this application", cname)
		}
		// No host fallback: a command written for the container must not
		// silently run on the host as root when exec fails.
		if _, errOut, err := sshx.RunArgs(client, "docker", "exec", cname, "sh", "-lc", cmd); err != nil {
			return fmt.Errorf("pre-deployment command in container %s: %v %s", cname, err, strings.TrimSpace(errOut))
		}
		return nil
	}
	if publicPreview(req) {
		p.log("prepare", "warning: host pre-deployment command skipped for public PR preview (untrusted code)")
		return nil
	}
	if workdir == "" {
		workdir = "/data/dockfin/applications/" + req.App.ID.String()
	}
	_, errOut, err := sshx.Run(client, fmt.Sprintf("mkdir -p %s && cd %s && %s", shellQuotePath(workdir), shellQuotePath(workdir), cmd))
	if err != nil {
		p.log("prepare", "pre-deployment command failed: "+errOut)
		return fmt.Errorf("pre-deployment command: %v %s", err, errOut)
	}
	return nil
}

func (p *Pipeline) runPostDeployCommand(client *ssh.Client, req Request, container string) error {
	cmd := strings.TrimSpace(req.App.PostDeploymentCommand)
	if cmd == "" {
		return nil
	}
	p.log("finalize", "Running post-deployment command")
	target := strings.TrimSpace(req.App.PostDeploymentCommandContainer)
	if target == "" {
		target = container
	}
	if target != "" {
		if !ownContainerTarget(req, target) {
			return fmt.Errorf("post-deployment command container %q does not belong to this application", target)
		}
		if _, errOut, err := sshx.RunArgs(client, "docker", "exec", target, "sh", "-lc", cmd); err != nil {
			return fmt.Errorf("post-deployment command in container %s: %v %s", target, err, strings.TrimSpace(errOut))
		}
		return nil
	}
	if publicPreview(req) {
		p.log("finalize", "warning: host post-deployment command skipped for public PR preview (untrusted code)")
		return nil
	}
	workdir := "/data/dockfin/applications/" + req.App.ID.String()
	_, errOut, err := sshx.Run(client, fmt.Sprintf("cd %s && %s", shellQuotePath(workdir), cmd))
	if err != nil {
		p.log("finalize", "post-deployment command failed: "+errOut)
		return fmt.Errorf("post-deployment command: %v %s", err, errOut)
	}
	return nil
}
