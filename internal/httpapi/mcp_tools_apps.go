package httpapi

// MCP tools for servers, projects/environments and applications.
//
// These handlers mirror the HTTP API's guards (team scoping on every store
// call, project ACL via allowResourceAction, team-admin for server writes,
// domain claims, git remote SSRF validation) because the central MCP layer
// only enforces token scope/confirm/audit/rate-limit. Secrets are never
// returned: env values are masked, webhook secrets are minted but not
// echoed, SSH private keys/passwords are accepted write-only.
//
// Where an HTTP handler is bound to *http.Request (create application,
// validate server, domain availability, compose load), the minimal logic is
// duplicated here with the same validation, or a synthetic request carrying
// only the context is passed to the existing helper.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/crypto"
	"github.com/dockfin/dockfin/internal/envvars"
	"github.com/dockfin/dockfin/internal/git"
	"github.com/dockfin/dockfin/internal/proxy"
	"github.com/dockfin/dockfin/internal/redact"
	"github.com/dockfin/dockfin/internal/services"
	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

// ---- shared helpers (mcpApps* prefix avoids collisions with other workers) ----

func mcpAppsHas(args map[string]any, key string) bool {
	_, ok := args[key]
	return ok
}

// mcpAppsRawStr reads a string without trimming (argStr trims, which would
// corrupt env values with significant leading/trailing whitespace).
func mcpAppsRawStr(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	s, _ := args[key].(string)
	return s
}

// mcpAppsUUID reads the first present key as a UUID (primary name plus
// aliases such as "id" vs "application_id").
func mcpAppsUUID(args map[string]any, keys ...string) (uuid.UUID, error) {
	for _, k := range keys {
		if strings.TrimSpace(argStr(args, k)) != "" {
			return argUUID(args, k)
		}
	}
	return uuid.Nil, fmt.Errorf("%s required", keys[0])
}

func mcpAppsOptUUID(args map[string]any, keys ...string) (*uuid.UUID, error) {
	for _, k := range keys {
		if strings.TrimSpace(argStr(args, k)) != "" {
			id, err := argUUID(args, k)
			if err != nil {
				return nil, err
			}
			return &id, nil
		}
	}
	return nil, nil
}

func mcpAppsBoolDefault(args map[string]any, key string, def bool) bool {
	if !mcpAppsHas(args, key) {
		return def
	}
	return argBool(args, key)
}

func mcpAppsLimit(args map[string]any) int {
	n := mcpPage(args)
	if n <= 0 || n > 100 {
		return 100
	}
	return n
}

// mcpAppsRole returns the caller's team role ("" when unknown / no user).
func (b *mcpBackend) mcpAppsRole(ctx context.Context) string {
	if b.userID == uuid.Nil {
		return ""
	}
	role, err := b.api.Store.UserRoleOnTeam(ctx, b.userID, b.teamID)
	if err != nil {
		return ""
	}
	return role
}

func (b *mcpBackend) mcpAppsIsTeamAdmin(ctx context.Context) bool {
	if b.userID == uuid.Nil {
		return false
	}
	if b.instanceAdmin {
		return true
	}
	role := b.mcpAppsRole(ctx)
	return role == "owner" || role == "admin"
}

// mcpAppsUnrestricted mirrors unrestrictedMember: team admin, or a member
// without a project restriction. Server inventory details and project
// creation are gated on this, like the HTTP API.
func (b *mcpBackend) mcpAppsUnrestricted(ctx context.Context) (bool, error) {
	if b.mcpAppsIsTeamAdmin(ctx) {
		return true, nil
	}
	scope, err := b.scope(ctx)
	if err != nil {
		return false, err
	}
	return scope.Unrestricted, nil
}

// mcpAppsAllow is allowResourceAction plus the HTTP middleware's team-admin
// bypass (allowResourceAction alone does not know the caller's role).
func (b *mcpBackend) mcpAppsAllow(ctx context.Context, kind string, id uuid.UUID, action store.AccessAction) error {
	if b.mcpAppsIsTeamAdmin(ctx) {
		return nil
	}
	return b.api.allowResourceAction(ctx, b.teamID, b.userID, kind, id, action)
}

// mcpAppsAllowManage mirrors requireManageAccess (env var writes): admin,
// unrestricted, or a "manage" project grant. Deploy/view grants fail.
func (b *mcpBackend) mcpAppsAllowManage(ctx context.Context, kind string, id uuid.UUID) error {
	if b.mcpAppsIsTeamAdmin(ctx) {
		return nil
	}
	scope, err := b.scope(ctx)
	if err != nil {
		return err
	}
	if scope.Unrestricted {
		return nil
	}
	projectID, found, err := b.api.Store.ProjectIDForResource(ctx, b.teamID, kind, id)
	if err != nil {
		return err
	}
	if !found || scope.Grants[projectID] != "manage" {
		return store.ErrNotFound
	}
	return nil
}

func (b *mcpBackend) mcpAppsRequireTeamAdmin(ctx context.Context) error {
	if !b.mcpAppsIsTeamAdmin(ctx) {
		return fmt.Errorf("admin or owner role required")
	}
	return nil
}

// mcpAppsRequest builds a context-only request for existing helpers that
// take *http.Request but only read r.Context() (assertDomainAvailable,
// loadApplicationCompose).
func mcpAppsRequest(ctx context.Context) *http.Request {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/mcp", nil)
	return req
}

func mcpAppsBusyErr(status string) error {
	switch status {
	case "stopping", "starting", "restarting", "deleting":
		return fmt.Errorf("wait until %s finishes", status)
	}
	return nil
}

// ---- views (secret-free) ----

func mcpAppsServerView(s store.Server, unrestricted bool) map[string]any {
	row := map[string]any{
		"id": s.ID, "name": s.Name, "description": s.Description,
		"is_reachable": s.IsReachable, "is_usable": s.IsUsable,
		"docker_version": s.DockerVersion,
		"proxy_type":     s.ProxyType, "proxy_status": s.ProxyStatus,
		"is_build_server": s.IsBuildServer, "is_swarm_manager": s.IsSwarmManager,
		"has_private_key": s.PrivateKeyID != nil,
		"created_at":      s.CreatedAt,
	}
	if unrestricted {
		row["ip"] = s.IP
		row["public_ip"] = s.PublicIP
		row["port"] = s.Port
		row["user"] = s.UserName
		row["private_key_id"] = s.PrivateKeyID
		row["jump_host_id"] = s.JumpHostID
		row["host_key_fingerprint"] = s.HostKeyFingerprint
		row["wildcard_domain"] = s.WildcardDomain
		row["magic_domain"] = s.MagicDomain
	}
	return row
}

func mcpAppsProjectView(p store.Project) map[string]any {
	return map[string]any{
		"id": p.ID, "name": p.Name, "description": p.Description,
		"is_empty": p.IsEmpty, "created_at": p.CreatedAt,
	}
}

func mcpAppsEnvView(e store.Environment) map[string]any {
	return map[string]any{
		"id": e.ID, "project_id": e.ProjectID, "name": e.Name,
		"description": e.Description, "is_empty": e.IsEmpty,
		"deploy_frozen": e.DeployFrozen, "created_at": e.CreatedAt,
	}
}

// mcpAppsAppView never includes inline Dockerfile/compose content (may embed
// secrets), basic-auth material, or host command fields.
func mcpAppsAppView(a *store.Application) map[string]any {
	return map[string]any{
		"id": a.ID, "name": a.Name, "description": a.Description,
		"status": a.Status, "build_pack": a.BuildPack, "fqdn": a.FQDN,
		"domains":                               proxy.HostsFromDomainList(a.FQDN),
		"docker_compose_domains":                parseComposeDomains(a.DockerComposeDomains),
		"environment_id":                        a.EnvironmentID,
		"destination_id":                        a.DestinationID,
		"git_repository":                        redact.Secrets(a.GitRepository),
		"git_branch":                            a.GitBranch,
		"git_commit_sha":                        a.GitCommitSHA,
		"git_source_id":                         a.GitSourceID,
		"private_key_id":                        a.PrivateKeyID,
		"dockerfile_location":                   a.DockerfileLocation,
		"has_dockerfile":                        strings.TrimSpace(a.Dockerfile) != "",
		"docker_compose_location":               a.DockerComposeLocation,
		"has_docker_compose_raw":                strings.TrimSpace(a.DockerComposeRaw) != "",
		"compose_prepare":                       a.ComposePrepare,
		"base_directory":                        a.BaseDirectory,
		"docker_registry_image_name":            a.DockerRegistryImageName,
		"docker_registry_image_tag":             a.DockerRegistryImageTag,
		"ports_exposes":                         a.PortsExposes,
		"is_force_https":                        a.IsForceHTTPS,
		"is_auto_deploy_enabled":                a.IsAutoDeployEnabled,
		"is_preview_enabled":                    a.IsPreviewEnabled,
		"preview_can_access_production_network": a.PreviewCanAccessProductionNetwork,
		"has_http_basic_auth":                   a.HasHTTPBasicAuth,
		"health_check_enabled":                  a.HealthCheckEnabled,
		"health_check_path":                     a.HealthCheckPath,
		"created_at":                            a.CreatedAt,
	}
}

func mcpAppsMaskedValue(hasValue bool) string {
	if hasValue {
		return "********"
	}
	return ""
}

func mcpAppsEnvVarView(v store.EnvVar) map[string]any {
	return map[string]any{
		"id": v.ID, "key": v.Key,
		"value": mcpAppsMaskedValue(v.HasValue), "has_value": v.HasValue,
		"is_preview": v.IsPreview, "is_runtime": v.IsRuntime,
		"is_buildtime": v.IsBuildtime, "is_literal": v.IsLiteral,
		"is_multiline": v.IsMultiline, "is_locked": v.IsLocked,
		"is_build_secret": v.IsBuildSecret, "comment": v.Comment,
	}
}

// mcpAppsRedactLog redacts known env values plus generic secret shapes.
func mcpAppsRedactLog(text string, secretValues []string) string {
	out := text
	// Longest first so a short value cannot partially consume a longer one.
	vals := append([]string(nil), secretValues...)
	sort.Slice(vals, func(i, j int) bool { return len(vals[i]) > len(vals[j]) })
	for _, v := range vals {
		if len(strings.TrimSpace(v)) >= 4 {
			out = strings.ReplaceAll(out, v, "***")
		}
	}
	return redact.Secrets(out)
}

// ---- validation helpers ----

// mcpAppsValidateServerHost accepts an IP or hostname SSH target. Private /
// loopback targets are legitimate (self-hosted servers); cloud metadata
// hosts and malformed numeric forms are blocked like git remotes.
func mcpAppsValidateServerHost(host string) error {
	host = strings.TrimSpace(host)
	if host == "" || strings.ContainsAny(host, " \t\r\n/\\@'\"`<>;|&$(){}") || strings.Contains(host, "://") {
		return fmt.Errorf("invalid server ip/hostname")
	}
	if git.BlockedFetchHost(host) {
		return fmt.Errorf("server ip/hostname is not allowed")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() {
			return fmt.Errorf("invalid server ip/hostname")
		}
		return nil
	}
	if len(host) > 253 {
		return fmt.Errorf("invalid server ip/hostname")
	}
	for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return fmt.Errorf("invalid server ip/hostname")
		}
		for _, r := range label {
			ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_'
			if !ok {
				return fmt.Errorf("invalid server ip/hostname")
			}
		}
	}
	return nil
}

func mcpAppsValidatePorts(s string) error {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	for _, part := range strings.Split(s, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("invalid ports_exposes")
		}
	}
	return nil
}

// mcpAppsNormalizeBuildPack maps friendly aliases to stored build packs.
func mcpAppsNormalizeBuildPack(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "dockerfile", "git":
		return "dockerfile", nil
	case "dockercompose", "compose", "docker-compose":
		return "dockercompose", nil
	case "dockerimage", "image", "docker-image":
		return "dockerimage", nil
	case "static":
		return "static", nil
	case "railpack", "nixpacks": // nixpacks removed; legacy clients map over
		return "railpack", nil
	}
	return "", fmt.Errorf("invalid build_pack (dockerfile, dockercompose, dockerimage, static, railpack)")
}

func mcpAppsValidateGit(repo, branch string) error {
	if strings.TrimSpace(repo) != "" {
		if err := git.ValidateRemote(repo); err != nil {
			return err
		}
	}
	return git.ValidateRef(branch)
}

func mcpAppsValidateBaseDir(base string) (string, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		base = "/"
	}
	if strings.Contains(base, "..") {
		return "", fmt.Errorf("invalid base_directory")
	}
	return base, nil
}

var mcpAppsConfirmProp = func() map[string]any {
	return propBool("Must be true to confirm this destructive action")
}

// mcpToolsApps returns the servers/projects/environments/applications tools.
func mcpToolsApps() []mcpTool {
	idProp := func(what string) map[string]any { return propStr(what + " UUID") }
	limitProp := func() map[string]any { return propInt("Max items to return (default 50, max 100)") }
	return []mcpTool{
		// ---- servers ----
		{Name: "list_servers", Group: "servers", Scope: scopeRead,
			Description: "List servers in the team. IP/port/user are only included for unrestricted members.",
			InputSchema: schemaObj(map[string]any{"limit": limitProp()}),
			Handler:     mcpAppsListServers},
		{Name: "get_server", Group: "servers", Scope: scopeRead,
			Description: "Get one server. Never returns SSH keys or passwords; ip/port/user only for unrestricted members.",
			InputSchema: schemaObj(map[string]any{"id": idProp("Server")}, "id"),
			Handler:     mcpAppsGetServer},
		{Name: "add_server", Group: "servers", Scope: scopeWrite,
			Description: "Add a server (team admin/owner only, like the HTTP API). Auth is by existing private_key_id or a write-only private_key PEM that is stored encrypted and never echoed. Password auth is not supported by Dockfin servers.",
			InputSchema: schemaObj(map[string]any{
				"name": propStr("Server name"), "description": propStr("Description"),
				"ip": propStr("IP address or hostname"), "port": propInt("SSH port (default 22)"),
				"user": propStr("SSH user (default root)"), "user_name": propStr("Alias of user"),
				"private_key_id": propStr("Existing private key UUID"),
				"private_key":    propStr("SSH private key PEM (write-only, stored encrypted, never returned)"),
				"proxy_type":     propStr("traefik, caddy, or none (default traefik)"),
				"jump_host_id":   propStr("Jump host server UUID"),
			}, "name", "ip"),
			Handler: mcpAppsAddServer},
		{Name: "test_server", Group: "servers", Scope: scopeWrite,
			Description: "Test SSH reachability and Docker on a server and update its status (team admin/owner only).",
			InputSchema: schemaObj(map[string]any{"id": idProp("Server")}, "id"),
			Handler:     mcpAppsTestServer},
		{Name: "delete_server", Group: "servers", Scope: scopeDestructive, Destructive: true,
			Description: "Delete a server (team admin/owner only). Refused while it still has applications, services or databases.",
			InputSchema: schemaObj(map[string]any{"id": idProp("Server"), "confirm": mcpAppsConfirmProp()}, "id", "confirm"),
			Handler:     mcpAppsDeleteServer},

		// ---- projects / environments ----
		{Name: "list_projects", Group: "projects", Scope: scopeRead,
			Description: "List projects visible to the caller.",
			InputSchema: schemaObj(map[string]any{"limit": limitProp()}),
			Handler:     mcpAppsListProjects},
		{Name: "get_project", Group: "projects", Scope: scopeRead,
			Description: "Get a project with its environments.",
			InputSchema: schemaObj(map[string]any{"id": idProp("Project")}, "id"),
			Handler:     mcpAppsGetProject},
		{Name: "create_project", Group: "projects", Scope: scopeWrite,
			Description: "Create a project (unrestricted members only, like the HTTP API). A default environment is created with it.",
			InputSchema: schemaObj(map[string]any{
				"name": propStr("Project name"), "description": propStr("Description"),
			}, "name"),
			Handler: mcpAppsCreateProject},
		{Name: "update_project", Group: "projects", Scope: scopeWrite,
			Description: "Rename a project or change its description.",
			InputSchema: schemaObj(map[string]any{
				"id": idProp("Project"), "name": propStr("New name"), "description": propStr("New description"),
			}, "id"),
			Handler: mcpAppsUpdateProject},
		{Name: "delete_project", Group: "projects", Scope: scopeDestructive, Destructive: true,
			Description: "Delete an empty project. Refused while environments still contain resources.",
			InputSchema: schemaObj(map[string]any{"id": idProp("Project"), "confirm": mcpAppsConfirmProp()}, "id", "confirm"),
			Handler:     mcpAppsDeleteProject},
		{Name: "list_environments", Group: "projects", Scope: scopeRead,
			Description: "List environments in a project.",
			InputSchema: schemaObj(map[string]any{"project_id": idProp("Project"), "limit": limitProp()}, "project_id"),
			Handler:     mcpAppsListEnvironments},
		{Name: "create_environment", Group: "projects", Scope: scopeWrite,
			Description: "Create an environment in a project.",
			InputSchema: schemaObj(map[string]any{
				"project_id": idProp("Project"), "name": propStr("Environment name"),
				"description": propStr("Description"),
			}, "project_id", "name"),
			Handler: mcpAppsCreateEnvironment},
		{Name: "delete_environment", Group: "projects", Scope: scopeDestructive, Destructive: true,
			Description: "Delete an empty environment from a project.",
			InputSchema: schemaObj(map[string]any{
				"project_id": idProp("Project"), "id": idProp("Environment"),
				"confirm": mcpAppsConfirmProp(),
			}, "project_id", "id", "confirm"),
			Handler: mcpAppsDeleteEnvironment},

		// ---- applications ----
		{Name: "list_applications", Group: "applications", Scope: scopeRead,
			Description: "List applications visible to the caller, optionally filtered by environment_id.",
			InputSchema: schemaObj(map[string]any{
				"environment_id": propStr("Environment UUID filter"), "limit": limitProp(),
			}),
			Handler: mcpAppsListApplications},
		{Name: "get_application", Group: "applications", Scope: scopeRead,
			Description: "Get one application (secrets and inline Dockerfile/compose content are never returned).",
			InputSchema: schemaObj(map[string]any{"id": idProp("Application")}, "id"),
			Handler:     mcpAppsGetApplication},
		{Name: "create_application", Group: "applications", Scope: scopeWrite,
			Description: "Create an application. build_pack: dockerfile (git_repository or inline dockerfile), dockercompose (git_repository or docker_compose_raw), dockerimage (docker_registry_image_name), static, railpack. Destination via destination_id or server_id. Env var values are write-only.",
			InputSchema: schemaObj(map[string]any{
				"environment_id": propStr("Environment UUID"), "name": propStr("Application name"),
				"description": propStr("Description"), "build_pack": propStr("dockerfile|dockercompose|dockerimage|static|railpack"),
				"destination_id": propStr("Destination UUID"), "server_id": propStr("Server UUID (uses its default destination)"),
				"fqdn": propStr("Domain list, comma-separated"), "git_repository": propStr("Git repository URL or owner/repo"),
				"git_branch": propStr("Git branch (default main)"), "git_source_id": propStr("Git source UUID"),
				"private_key_id": propStr("Deploy key UUID"), "dockerfile": propStr("Inline Dockerfile content"),
				"dockerfile_location":        propStr("Dockerfile path in repo (default /Dockerfile)"),
				"docker_compose_location":    propStr("Compose file path in repo"),
				"docker_compose_raw":         propStr("Inline docker compose YAML"),
				"compose_prepare":            propBool("Adapt compose for Dockfin (default true)"),
				"base_directory":             propStr("Base directory in repo (default /)"),
				"docker_registry_image_name": propStr("Image name for dockerimage pack"),
				"docker_registry_image_tag":  propStr("Image tag"),
				"ports_exposes":              propStr("Exposed ports, comma-separated"),
				"environment_variables": map[string]any{
					"type": "array", "description": "Env vars to seed: [{key, value, is_runtime, is_buildtime}] (values write-only)",
					"items": map[string]any{"type": "object"},
				},
				"env_vars": map[string]any{
					"type": "object", "description": "Env vars to seed as {KEY: value} (values write-only)",
				},
			}, "environment_id", "name"),
			Handler: mcpAppsCreateApplication},
		{Name: "update_application", Group: "applications", Scope: scopeWrite,
			Description: "Update safe application fields only (name, description, git repo/branch, build pack, base/compose/dockerfile locations, ports, registry image, per-unit docker_compose_domains for compose apps, preview_can_access_production_network). Previews are network-isolated from production by default; enabling preview_can_access_production_network requires team admin/owner and never applies to public (fork) previews. Host-impacting fields and destination changes are not available here; plain domains use add_domain/remove_domain.",
			InputSchema: schemaObj(map[string]any{
				"id": idProp("Application"), "name": propStr("Name"), "description": propStr("Description"),
				"git_repository": propStr("Git repository URL or owner/repo"), "git_branch": propStr("Git branch"),
				"build_pack":     propStr("dockerfile|dockercompose|dockerimage|static|railpack"),
				"base_directory": propStr("Base directory"), "dockerfile_location": propStr("Dockerfile path"),
				"docker_compose_location": propStr("Compose file path"), "ports_exposes": propStr("Exposed ports"),
				"docker_registry_image_name": propStr("Image name"), "docker_registry_image_tag": propStr("Image tag"),
				"preview_can_access_production_network": propBool("Let trusted previews join the production environment network (default false = isolated preview network; enabling requires team admin/owner; public/fork previews never join)"),
			}, "id"),
			Handler: mcpAppsUpdateApplication},
		{Name: "deploy_application", Group: "applications", Scope: scopeDeploy,
			Description: "Queue a deployment of an application.",
			InputSchema: schemaObj(map[string]any{
				"id": idProp("Application"), "force_rebuild": propBool("Force rebuild without cache"),
			}, "id"),
			Handler: mcpAppsDeployApplication},
		{Name: "redeploy_application", Group: "applications", Scope: scopeDeploy,
			Description: "Redeploy an application, optionally forcing a rebuild.",
			InputSchema: schemaObj(map[string]any{
				"id": idProp("Application"), "force_rebuild": propBool("Force rebuild without cache"),
			}, "id"),
			Handler: mcpAppsDeployApplication},
		{Name: "start_application", Group: "applications", Scope: scopeDeploy,
			Description: "Start an application's containers (queued).",
			InputSchema: schemaObj(map[string]any{"id": idProp("Application")}, "id"),
			Handler:     mcpAppsPowerApplication("start", "starting", "running")},
		{Name: "stop_application", Group: "applications", Scope: scopeDeploy,
			Description: "Stop an application's containers (queued).",
			InputSchema: schemaObj(map[string]any{"id": idProp("Application")}, "id"),
			Handler:     mcpAppsPowerApplication("stop", "stopping", "exited")},
		{Name: "restart_application", Group: "applications", Scope: scopeDeploy,
			Description: "Restart an application's containers (queued).",
			InputSchema: schemaObj(map[string]any{"id": idProp("Application")}, "id"),
			Handler:     mcpAppsPowerApplication("restart", "restarting", "running")},
		{Name: "application_logs", Group: "applications", Scope: scopeRead,
			Description: "Tail an application's container logs (max 500 lines, secrets redacted).",
			InputSchema: schemaObj(map[string]any{
				"id": idProp("Application"), "tail": propInt("Lines to return (default 200, max 500)"),
				"container": propStr("Container name (compose apps; must belong to the application)"),
			}, "id"),
			Handler: mcpAppsApplicationLogs},
		{Name: "list_env_vars", Group: "applications", Scope: scopeRead,
			Description: "List an application's environment variables with masked values.",
			InputSchema: schemaObj(map[string]any{
				"id": idProp("Application"), "is_preview": propBool("Only preview (true) or production (false) vars"),
			}, "id"),
			Handler: mcpAppsListEnvVars},
		{Name: "set_env_var", Group: "applications", Scope: scopeWrite,
			Description: "Create or update an application environment variable (manage grant required). The value is never echoed.",
			InputSchema: schemaObj(map[string]any{
				"id": idProp("Application"), "key": propStr("Variable name"), "value": propStr("Variable value (write-only)"),
				"is_runtime":   propBool("Available at runtime (default true)"),
				"is_buildtime": propBool("Available at build time (default false; build args persist in image history)"),
				"is_literal":   propBool("Literal value (no shared-var resolution)"),
				"is_multiline": propBool("Multiline value"), "is_locked": propBool("Lock after setting (write-only)"),
				"is_preview":      propBool("Preview deployment variable"),
				"is_build_secret": propBool("Pass as build secret"), "comment": propStr("Comment"),
			}, "id", "key", "value"),
			Handler: mcpAppsSetEnvVar},
		{Name: "delete_env_var", Group: "applications", Scope: scopeDestructive, Destructive: true,
			Description: "Delete an application environment variable by var_id, or by application id + key (manage grant required). Requires confirm=true.",
			InputSchema: schemaObj(map[string]any{
				"var_id": propStr("Environment variable UUID"), "id": propStr("Application UUID (with key)"),
				"key": propStr("Variable name (with id)"), "is_preview": propBool("Preview variable"),
				"confirm": mcpAppsConfirmProp(),
			}, "confirm"),
			Handler: mcpAppsDeleteEnvVar},
		{Name: "list_domains", Group: "applications", Scope: scopeRead,
			Description: "List domains assigned to an application, including per-unit docker_compose_domains for compose apps.",
			InputSchema: schemaObj(map[string]any{"id": idProp("Application")}, "id"),
			Handler:     mcpAppsListDomains},
		{Name: "add_domain", Group: "applications", Scope: scopeWrite,
			Description: "Add a domain to an application (validated and claimed instance-wide). For compose apps pass unit (and optional port) to route it to that compose unit.",
			InputSchema: schemaObj(map[string]any{
				"id": idProp("Application"), "domain": propStr("Domain, e.g. app.example.com"),
				"unit": propStr("Compose unit this domain routes to (compose apps)"),
				"port": propInt("Container port on that unit (with unit)"),
			}, "id", "domain"),
			Handler: mcpAppsAddDomain},
		{Name: "remove_domain", Group: "applications", Scope: scopeDestructive, Destructive: true,
			Description: "Remove a domain from an application. Requires confirm=true.",
			InputSchema: schemaObj(map[string]any{
				"id": idProp("Application"), "domain": propStr("Domain to remove"),
				"confirm": mcpAppsConfirmProp(),
			}, "id", "domain", "confirm"),
			Handler: mcpAppsRemoveDomain},
		{Name: "delete_application", Group: "applications", Scope: scopeDestructive, Destructive: true,
			Description: "Delete an application and clean up its containers (queued). Options default to true.",
			InputSchema: schemaObj(map[string]any{
				"id": idProp("Application"), "confirm": mcpAppsConfirmProp(),
				"delete_volumes":        propBool("Delete volumes (default true)"),
				"delete_configurations": propBool("Delete configurations (default true)"),
				"delete_networks":       propBool("Delete networks (default true)"),
				"docker_cleanup":        propBool("Run docker cleanup (default true)"),
			}, "id", "confirm"),
			Handler: mcpAppsDeleteApplication},
	}
}

// ---- server handlers ----

func mcpAppsListServers(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	list, err := b.api.Store.ListServers(ctx, b.teamID)
	if err != nil {
		return nil, err
	}
	unrestricted, err := b.mcpAppsUnrestricted(ctx)
	if err != nil {
		return nil, err
	}
	limit := mcpAppsLimit(args)
	out := make([]map[string]any, 0, len(list))
	for _, s := range list {
		if len(out) >= limit {
			break
		}
		out = append(out, mcpAppsServerView(s, unrestricted))
	}
	return map[string]any{"servers": out, "count": len(out), "total": len(list)}, nil
}

func mcpAppsGetServer(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	id, err := mcpAppsUUID(args, "id", "server_id")
	if err != nil {
		return nil, err
	}
	srv, err := b.api.Store.GetServer(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	unrestricted, err := b.mcpAppsUnrestricted(ctx)
	if err != nil {
		return nil, err
	}
	return mcpAppsServerView(*srv, unrestricted), nil
}

func mcpAppsAddServer(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	if err := b.mcpAppsRequireTeamAdmin(ctx); err != nil {
		return nil, err
	}
	if strings.TrimSpace(argStr(args, "password")) != "" {
		return nil, fmt.Errorf("password auth is not supported for servers; use private_key_id or private_key")
	}
	name := strings.TrimSpace(argStr(args, "name"))
	if len(name) > 255 || len(argStr(args, "description")) > 2000 || len(argStr(args, "private_key")) > 64<<10 {
		return nil, fmt.Errorf("name, description or private_key too large")
	}
	host := strings.TrimSpace(argStr(args, "ip"))
	if host == "" {
		host = strings.TrimSpace(argStr(args, "host"))
	}
	if name == "" || host == "" {
		return nil, fmt.Errorf("name and ip required")
	}
	if err := mcpAppsValidateServerHost(host); err != nil {
		return nil, err
	}
	port := argInt(args, "port", 22)
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("port out of range")
	}
	user := strings.TrimSpace(argStr(args, "user"))
	if user == "" {
		user = strings.TrimSpace(argStr(args, "user_name"))
	}
	if user == "" {
		user = "root"
	}
	if !git.ValidSSHUser(user) {
		return nil, fmt.Errorf("invalid user")
	}
	proxyType := strings.ToLower(strings.TrimSpace(argStr(args, "proxy_type")))
	if proxyType == "" {
		proxyType = "traefik"
	}
	switch proxyType {
	case "traefik", "caddy", "none":
	default:
		return nil, fmt.Errorf("proxy_type must be traefik, caddy, or none")
	}
	keyID, err := mcpAppsOptUUID(args, "private_key_id")
	if err != nil {
		return nil, err
	}
	if keyID != nil {
		if _, err := b.api.Store.GetPrivateKey(ctx, b.teamID, *keyID); err != nil {
			return nil, err
		}
	}
	jumpID, err := mcpAppsOptUUID(args, "jump_host_id")
	if err != nil {
		return nil, err
	}
	if jumpID != nil {
		if _, err := b.api.Store.GetServer(ctx, b.teamID, *jumpID); err != nil {
			return nil, err
		}
	}
	// Write-only PEM: validate, encrypt and store like handleCreateKey.
	// The plaintext is never returned or logged.
	var createdKeyID *uuid.UUID
	if pem := argStr(args, "private_key"); strings.TrimSpace(pem) != "" {
		if keyID != nil {
			return nil, fmt.Errorf("pass only one of private_key_id and private_key")
		}
		signer, err := ssh.ParsePrivateKey([]byte(pem))
		if err != nil {
			return nil, fmt.Errorf("invalid private key")
		}
		pub := string(ssh.MarshalAuthorizedKey(signer.PublicKey()))
		sum := sha256.Sum256(signer.PublicKey().Marshal())
		fp := "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
		enc, err := b.api.Store.Box.EncryptString(pem)
		if err != nil {
			return nil, err
		}
		key, err := b.api.Store.CreatePrivateKey(ctx, b.teamID, name+" key", "Created via MCP add_server", pub, enc, fp)
		if err != nil {
			return nil, err
		}
		keyID = &key.ID
		createdKeyID = &key.ID
	}
	srv, err := b.api.Store.CreateServer(ctx, b.teamID, keyID, name,
		argStr(args, "description"), host, user, port, proxyType)
	if err != nil {
		if createdKeyID != nil {
			_ = b.api.Store.DeletePrivateKey(ctx, b.teamID, *createdKeyID)
		}
		return nil, err
	}
	if jumpID != nil {
		if err := b.api.Store.SetServerJumpHost(ctx, b.teamID, srv.ID, jumpID); err != nil {
			// Roll back so a failed add does not leave a half-configured server.
			_ = b.api.Store.DeleteServer(ctx, b.teamID, srv.ID)
			if createdKeyID != nil {
				_ = b.api.Store.DeletePrivateKey(ctx, b.teamID, *createdKeyID)
			}
			return nil, err
		}
		if fresh, err := b.api.Store.GetServer(ctx, b.teamID, srv.ID); err == nil {
			srv = fresh
		}
	}
	return mcpAppsServerView(*srv, true), nil
}

// mcpAppsTestServer duplicates handleValidateServer's logic (handler-bound
// to *http.Request) with the same status updates.
func mcpAppsTestServer(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	if err := b.mcpAppsRequireTeamAdmin(ctx); err != nil {
		return nil, err
	}
	id, err := mcpAppsUUID(args, "id", "server_id")
	if err != nil {
		return nil, err
	}
	srv, err := b.api.Store.GetServer(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	fail := func(reachable bool, cause error) (any, error) {
		_ = b.api.Store.UpdateServerStatus(ctx, id, reachable, false, "", "unknown")
		return map[string]any{
			"id": id, "reachable": reachable, "usable": false,
			"error": redact.Secrets(cause.Error()),
		}, nil
	}
	if srv.JumpHostID == nil {
		if err := sshx.TCPReachable(srv.IP, srv.Port, 5*time.Second); err != nil {
			return fail(false, err)
		}
	}
	client, err := b.api.dialServerTeam(ctx, b.teamID, id)
	if err != nil {
		return fail(true, err)
	}
	if err := sshx.EnsureDataDirs(client); err != nil {
		return fail(true, err)
	}
	version, err := sshx.ValidateDocker(client)
	if err != nil {
		return fail(true, err)
	}
	_ = sshx.EnsureNetwork(client, "dockfin")
	_ = proxy.EnsureProxyJoinedResourceNetworks(client)
	proxyStatus := proxy.ProxyStatus(client)
	publicIP := strings.TrimSpace(srv.PublicIP)
	if publicIP == "" || proxy.IsUnusableMagicIP(publicIP) {
		if detected := detectServerPublicIP(client); detected != "" {
			publicIP = detected
			_ = b.api.Store.SetServerPublicIP(ctx, b.teamID, id, publicIP)
		} else if publicIP == "" && !proxy.IsUnusableMagicIP(srv.IP) {
			publicIP = srv.IP
			_ = b.api.Store.SetServerPublicIP(ctx, b.teamID, id, publicIP)
		}
	}
	_ = b.api.Store.UpdateServerStatus(ctx, id, true, true, version, proxyStatus)
	return map[string]any{
		"id": id, "reachable": true, "usable": true,
		"docker_version": version, "proxy_status": proxyStatus,
		"public_ip": publicIP, "magic_ip": proxy.PreferMagicIP(srv.IP, publicIP),
	}, nil
}

func mcpAppsDeleteServer(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	if err := b.mcpAppsRequireTeamAdmin(ctx); err != nil {
		return nil, err
	}
	id, err := mcpAppsUUID(args, "id", "server_id")
	if err != nil {
		return nil, err
	}
	srv, err := b.api.Store.GetServer(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	n, err := b.api.Store.ServerResourceCount(ctx, id)
	if err != nil {
		return nil, err
	}
	if n > 0 {
		return nil, fmt.Errorf("server still has %d resources — delete its applications, services and databases first so their containers are cleaned up, then delete the server", n)
	}
	if err := b.api.Store.DeleteServer(ctx, b.teamID, id); err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "name": srv.Name, "status": "deleted"}, nil
}

// ---- project / environment handlers ----

func mcpAppsListProjects(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	list, err := b.api.Store.ListProjects(ctx, b.teamID)
	if err != nil {
		return nil, err
	}
	unrestricted, err := b.mcpAppsUnrestricted(ctx)
	if err != nil {
		return nil, err
	}
	var grants map[uuid.UUID]string
	if !unrestricted {
		scope, err := b.scope(ctx)
		if err != nil {
			return nil, err
		}
		grants = scope.Grants
	}
	limit := mcpAppsLimit(args)
	out := make([]map[string]any, 0, len(list))
	for _, p := range list {
		if !unrestricted {
			if _, ok := grants[p.ID]; !ok {
				continue
			}
		}
		if len(out) >= limit {
			break
		}
		out = append(out, mcpAppsProjectView(p))
	}
	return map[string]any{"projects": out, "count": len(out)}, nil
}

func mcpAppsGetProject(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	id, err := mcpAppsUUID(args, "id", "project_id")
	if err != nil {
		return nil, err
	}
	p, err := b.api.Store.GetProject(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	if err := b.mcpAppsAllow(ctx, "project", id, store.ActionRead); err != nil {
		return nil, err
	}
	out := mcpAppsProjectView(*p)
	envs, err := b.api.Store.ListEnvironments(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	envOut := make([]map[string]any, 0, len(envs))
	for _, e := range envs {
		envOut = append(envOut, mcpAppsEnvView(e))
	}
	out["environments"] = envOut
	return out, nil
}

func mcpAppsCreateProject(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	unrestricted, err := b.mcpAppsUnrestricted(ctx)
	if err != nil {
		return nil, err
	}
	if !unrestricted {
		return nil, store.ErrNotFound
	}
	name := strings.TrimSpace(argStr(args, "name"))
	if name == "" || len(name) > 255 || len(argStr(args, "description")) > 2000 {
		return nil, fmt.Errorf("name required (max 255 chars)")
	}
	p, env, err := b.api.Store.CreateProject(ctx, b.teamID, name, argStr(args, "description"))
	if err != nil {
		return nil, err
	}
	return map[string]any{"project": mcpAppsProjectView(*p), "environment": mcpAppsEnvView(*env)}, nil
}

func mcpAppsUpdateProject(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	id, err := mcpAppsUUID(args, "id", "project_id")
	if err != nil {
		return nil, err
	}
	p, err := b.api.Store.GetProject(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	if err := b.mcpAppsAllow(ctx, "project", id, store.ActionWrite); err != nil {
		return nil, err
	}
	name, desc := p.Name, p.Description
	if mcpAppsHas(args, "name") {
		name = strings.TrimSpace(argStr(args, "name"))
		if name == "" {
			return nil, fmt.Errorf("name required")
		}
	}
	if mcpAppsHas(args, "description") {
		desc = argStr(args, "description")
	}
	updated, err := b.api.Store.UpdateProject(ctx, b.teamID, id, name, desc)
	if err != nil {
		return nil, err
	}
	return mcpAppsProjectView(*updated), nil
}

func mcpAppsDeleteProject(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	id, err := mcpAppsUUID(args, "id", "project_id")
	if err != nil {
		return nil, err
	}
	p, err := b.api.Store.GetProject(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	if err := b.mcpAppsAllow(ctx, "project", id, store.ActionDelete); err != nil {
		return nil, err
	}
	var envIDs []uuid.UUID
	if envs, err := b.api.Store.ListEnvironments(ctx, b.teamID, id); err == nil {
		for _, env := range envs {
			envIDs = append(envIDs, env.ID)
		}
	}
	if err := b.api.Store.DeleteProject(ctx, b.teamID, id); err != nil {
		return nil, err
	}
	b.api.removeEnvironmentNetworksBestEffort(b.teamID, envIDs)
	return map[string]any{"id": id, "name": p.Name, "status": "deleted"}, nil
}

func mcpAppsListEnvironments(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	pid, err := mcpAppsUUID(args, "project_id", "id")
	if err != nil {
		return nil, err
	}
	if _, err := b.api.Store.GetProject(ctx, b.teamID, pid); err != nil {
		return nil, err
	}
	if err := b.mcpAppsAllow(ctx, "project", pid, store.ActionRead); err != nil {
		return nil, err
	}
	envs, err := b.api.Store.ListEnvironments(ctx, b.teamID, pid)
	if err != nil {
		return nil, err
	}
	limit := mcpAppsLimit(args)
	out := make([]map[string]any, 0, len(envs))
	for _, e := range envs {
		if len(out) >= limit {
			break
		}
		out = append(out, mcpAppsEnvView(e))
	}
	return map[string]any{"environments": out, "count": len(out)}, nil
}

func mcpAppsCreateEnvironment(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	pid, err := mcpAppsUUID(args, "project_id")
	if err != nil {
		return nil, err
	}
	if _, err := b.api.Store.GetProject(ctx, b.teamID, pid); err != nil {
		return nil, err
	}
	if err := b.mcpAppsAllow(ctx, "project", pid, store.ActionWrite); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(argStr(args, "name"))
	if name == "" {
		return nil, fmt.Errorf("name required")
	}
	env, err := b.api.Store.CreateEnvironment(ctx, b.teamID, pid, name, argStr(args, "description"))
	if err != nil {
		return nil, err
	}
	return mcpAppsEnvView(*env), nil
}

func mcpAppsDeleteEnvironment(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	pid, err := mcpAppsUUID(args, "project_id")
	if err != nil {
		return nil, err
	}
	eid, err := mcpAppsUUID(args, "id", "environment_id")
	if err != nil {
		return nil, err
	}
	env, err := b.api.Store.GetEnvironment(ctx, b.teamID, eid)
	if err != nil {
		return nil, err
	}
	if env.ProjectID != pid {
		return nil, store.ErrNotFound
	}
	if err := b.mcpAppsAllow(ctx, "environment", eid, store.ActionDelete); err != nil {
		return nil, err
	}
	if err := b.api.Store.DeleteEnvironment(ctx, b.teamID, pid, eid); err != nil {
		return nil, err
	}
	b.api.removeEnvironmentNetworksBestEffort(b.teamID, []uuid.UUID{eid})
	return map[string]any{"id": eid, "name": env.Name, "status": "deleted"}, nil
}

// ---- application handlers ----

func (b *mcpBackend) mcpAppsGetApp(ctx context.Context, args map[string]any, action store.AccessAction) (*store.Application, error) {
	id, err := mcpAppsUUID(args, "id", "application_id")
	if err != nil {
		return nil, err
	}
	app, err := b.api.Store.GetApplication(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	if err := b.mcpAppsAllow(ctx, "application", app.ID, action); err != nil {
		return nil, err
	}
	return app, nil
}

func mcpAppsListApplications(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	envID, err := mcpAppsOptUUID(args, "environment_id")
	if err != nil {
		return nil, err
	}
	if envID != nil {
		if _, err := b.api.Store.GetEnvironment(ctx, b.teamID, *envID); err != nil {
			return nil, err
		}
		if err := b.mcpAppsAllow(ctx, "environment", *envID, store.ActionRead); err != nil {
			return nil, err
		}
	}
	list, err := b.api.Store.ListApplications(ctx, b.teamID, envID)
	if err != nil {
		return nil, err
	}
	unrestricted, err := b.mcpAppsUnrestricted(ctx)
	if err != nil {
		return nil, err
	}
	var scope store.AccessScope
	if !unrestricted {
		if scope, err = b.scope(ctx); err != nil {
			return nil, err
		}
	}
	limit := mcpAppsLimit(args)
	out := make([]map[string]any, 0, len(list))
	for i := range list {
		if !unrestricted {
			projectID, ok := scope.EnvProject[list[i].EnvironmentID]
			if !ok {
				continue
			}
			if _, granted := scope.Grants[projectID]; !granted {
				continue
			}
		}
		if len(out) >= limit {
			break
		}
		out = append(out, mcpAppsAppView(&list[i]))
	}
	return map[string]any{"applications": out, "count": len(out)}, nil
}

func mcpAppsGetApplication(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	app, err := b.mcpAppsGetApp(ctx, args, store.ActionRead)
	if err != nil {
		return nil, err
	}
	return mcpAppsAppView(app), nil
}

// mcpAppsParseEnvSeed accepts environment_variables:[{key,value,...}] and/or
// env_vars:{KEY:value}. Values are write-only and never echoed back.
func mcpAppsParseEnvSeed(args map[string]any) (map[string]store.UpsertEnvVarInput, error) {
	seed := map[string]store.UpsertEnvVarInput{}
	if raw, ok := args["env_vars"]; ok && raw != nil {
		obj, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("env_vars must be an object")
		}
		for k, v := range obj {
			key := strings.TrimSpace(k)
			if !envvars.ValidEnvKey(key) {
				return nil, fmt.Errorf("invalid environment variable key %q", key)
			}
			val, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("env_vars values must be strings")
			}
			if len(val) > 32<<10 {
				return nil, fmt.Errorf("environment variable value too large")
			}
			seed[key] = store.UpsertEnvVarInput{Key: key, Value: val, Runtime: true, Buildtime: isPublicBuildEnvKey(key)}
		}
	}
	if raw, ok := args["environment_variables"]; ok && raw != nil {
		arr, ok := raw.([]any)
		if !ok {
			return nil, fmt.Errorf("environment_variables must be an array")
		}
		for _, item := range arr {
			obj, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("environment_variables items must be objects")
			}
			key := strings.TrimSpace(argStr(obj, "key"))
			if !envvars.ValidEnvKey(key) {
				return nil, fmt.Errorf("invalid environment variable key %q", key)
			}
			if len(mcpAppsRawStr(obj, "value")) > 32<<10 {
				return nil, fmt.Errorf("environment variable value too large")
			}
			seed[key] = store.UpsertEnvVarInput{
				Key: key, Value: mcpAppsRawStr(obj, "value"),
				Runtime:   mcpAppsBoolDefault(obj, "is_runtime", true),
				Buildtime: mcpAppsBoolDefault(obj, "is_buildtime", isPublicBuildEnvKey(key)),
				Literal:   argBool(obj, "is_literal"),
				Multiline: argBool(obj, "is_multiline"),
				Locked:    argBool(obj, "is_locked"),
				IsPreview: argBool(obj, "is_preview"),
			}
		}
	}
	if len(seed) > 100 {
		return nil, fmt.Errorf("too many environment variables (max 100)")
	}
	return seed, nil
}

// mcpAppsCreateApplication duplicates handleCreateApplication's validation
// and side effects (domain claim, env seeding, compose load, webhook secret
// minting, auto magic domain, DNS sync), minus echoing the webhook secret.
func mcpAppsCreateApplication(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	envID, err := mcpAppsUUID(args, "environment_id")
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(argStr(args, "name"))
	if name == "" || len(name) > 255 || len(argStr(args, "description")) > 2000 {
		return nil, fmt.Errorf("environment_id and name (max 255 chars) required")
	}
	if len(argStr(args, "dockerfile")) > 256<<10 || len(argStr(args, "docker_compose_raw")) > 256<<10 {
		return nil, fmt.Errorf("inline dockerfile/compose too large")
	}
	buildPack, err := mcpAppsNormalizeBuildPack(argStr(args, "build_pack"))
	if err != nil {
		return nil, err
	}
	gitRepo := strings.TrimSpace(argStr(args, "git_repository"))
	gitBranch := strings.TrimSpace(argStr(args, "git_branch"))
	if gitBranch == "" {
		gitBranch = "main"
	}
	dockerfile := strings.TrimSpace(argStr(args, "dockerfile"))
	dockerfileLoc := strings.TrimSpace(argStr(args, "dockerfile_location"))
	if dockerfileLoc == "" {
		dockerfileLoc = "/Dockerfile"
	}
	if strings.Contains(dockerfileLoc, "..") {
		return nil, fmt.Errorf("invalid dockerfile_location")
	}
	composeLoc := strings.TrimSpace(argStr(args, "docker_compose_location"))
	if composeLoc != "" {
		composeLoc = services.NormalizeComposeLocation(composeLoc)
	}
	composeRaw := strings.TrimSpace(argStr(args, "docker_compose_raw"))
	baseDir, err := mcpAppsValidateBaseDir(argStr(args, "base_directory"))
	if err != nil {
		return nil, err
	}
	ports := strings.TrimSpace(argStr(args, "ports_exposes"))
	if err := mcpAppsValidatePorts(ports); err != nil {
		return nil, err
	}
	imageName := strings.TrimSpace(argStr(args, "docker_registry_image_name"))
	// Per-pack source requirements (stricter than HTTP, which allows an
	// empty shell): an agent-created app must have something to deploy.
	switch buildPack {
	case "dockerimage":
		if imageName == "" {
			return nil, fmt.Errorf("docker_registry_image_name required for dockerimage build_pack")
		}
		if strings.ContainsAny(imageName, " \t\r\n;|&$`'\"<>") || strings.HasPrefix(imageName, "-") {
			return nil, fmt.Errorf("invalid docker_registry_image_name")
		}
	case "dockercompose":
		if gitRepo == "" && composeRaw == "" {
			return nil, fmt.Errorf("git_repository or docker_compose_raw required for dockercompose build_pack")
		}
	case "dockerfile":
		if gitRepo == "" && dockerfile == "" {
			return nil, fmt.Errorf("git_repository or dockerfile required for dockerfile build_pack")
		}
	default: // static, railpack
		if gitRepo == "" {
			return nil, fmt.Errorf("git_repository required for %s build_pack", buildPack)
		}
	}
	if buildPack == "dockerfile" && dockerfile != "" {
		gitRepo = ""
		if ports == "" {
			if p := services.PortFromDockerfile(dockerfile); p > 0 {
				ports = strconv.Itoa(p)
			}
		}
	}
	if err := mcpAppsValidateGit(gitRepo, gitBranch); err != nil {
		return nil, err
	}
	if ports == "" && buildPack != "dockercompose" {
		ports = "3000"
	}
	fqdn := strings.TrimSpace(argStr(args, "fqdn"))
	if fqdn != "" && !isValidHostnameList(fqdn) {
		return nil, fmt.Errorf("invalid fqdn")
	}
	fqdn = proxy.NormalizeDomains(fqdn)
	// Authorise the target environment before the instance-wide domain
	// claim check, so an unauthorised caller cannot use this tool as an
	// oracle for domains claimed by other teams.
	if _, err := b.api.Store.GetEnvironment(ctx, b.teamID, envID); err != nil {
		return nil, err
	}
	if err := b.mcpAppsAllow(ctx, "environment", envID, store.ActionWrite); err != nil {
		return nil, err
	}
	if err := b.api.assertDomainAvailable(mcpAppsRequest(ctx), fqdn, "application", uuid.Nil); err != nil {
		return nil, err
	}
	envSeed, err := mcpAppsParseEnvSeed(args)
	if err != nil {
		return nil, err
	}
	app := &store.Application{
		TeamID: b.teamID, EnvironmentID: envID, Name: name,
		Description: argStr(args, "description"), FQDN: fqdn,
		BuildPack: buildPack, GitRepository: gitRepo, GitBranch: gitBranch,
		Dockerfile: dockerfile, DockerfileLocation: dockerfileLoc,
		DockerComposeLocation:   composeLoc,
		DockerRegistryImageName: imageName,
		DockerRegistryImageTag:  strings.TrimSpace(argStr(args, "docker_registry_image_tag")),
		PortsExposes:            ports, BaseDirectory: baseDir,
		ComposePrepare:   mcpAppsBoolDefault(args, "compose_prepare", true),
		DockerComposeRaw: composeRaw,
	}
	if id, err := mcpAppsOptUUID(args, "git_source_id"); err != nil {
		return nil, err
	} else if id != nil {
		if _, err := b.api.Store.GetGitSource(ctx, b.teamID, *id); err != nil {
			return nil, err
		}
		app.GitSourceID = id
	}
	if id, err := mcpAppsOptUUID(args, "private_key_id"); err != nil {
		return nil, err
	} else if id != nil {
		if _, err := b.api.Store.GetPrivateKey(ctx, b.teamID, *id); err != nil {
			return nil, err
		}
		app.PrivateKeyID = id
	}
	if id, err := mcpAppsOptUUID(args, "destination_id"); err != nil {
		return nil, err
	} else if id != nil {
		if _, err := b.api.Store.GetDestination(ctx, b.teamID, *id); err != nil {
			return nil, err
		}
		app.DestinationID = id
	}
	if app.DestinationID == nil {
		if sid, err := mcpAppsOptUUID(args, "server_id"); err != nil {
			return nil, err
		} else if sid != nil {
			if _, err := b.api.Store.GetServer(ctx, b.teamID, *sid); err != nil {
				return nil, err
			}
			dests, err := b.api.Store.ListDestinations(ctx, b.teamID, sid)
			if err != nil {
				return nil, err
			}
			if len(dests) == 0 {
				return nil, fmt.Errorf("server has no destination")
			}
			chosen := dests[0]
			for _, d := range dests {
				if strings.EqualFold(d.Name, "Default") {
					chosen = d
					break
				}
			}
			app.DestinationID = &chosen.ID
		}
	}
	created, err := b.api.Store.CreateApplication(ctx, app)
	if err != nil {
		return nil, err
	}
	if err := b.api.claimDomainsErr(ctx, b.teamID, "application", created.ID, created.FQDN); err != nil {
		_ = b.api.Store.DeleteApplication(ctx, b.teamID, created.ID)
		if errors.Is(err, store.ErrConflict) {
			return nil, errDomainClaimed
		}
		return nil, err
	}
	if composeRaw != "" {
		created.DockerComposeRaw = composeRaw
		if err := b.api.Store.UpdateApplication(ctx, created); err != nil {
			return nil, err
		}
	}
	if len(envSeed) == 0 && !mcpAppsHas(args, "environment_variables") && !mcpAppsHas(args, "env_vars") && created.Dockerfile != "" {
		for k, v := range services.EnvFromDockerfile(created.Dockerfile) {
			envSeed[k] = store.UpsertEnvVarInput{Key: k, Value: v, Runtime: true, Buildtime: isPublicBuildEnvKey(k)}
		}
	}
	for _, in := range envSeed {
		_, _ = b.api.Store.UpsertEnvVar(ctx, b.teamID, "application", created.ID, in)
	}
	if created.BuildPack == "dockercompose" && strings.TrimSpace(created.GitRepository) != "" {
		if _, err := b.api.loadApplicationCompose(mcpAppsRequest(ctx), b.teamID, created); err == nil {
			if fresh, err := b.api.Store.GetApplication(ctx, b.teamID, created.ID); err == nil {
				created = fresh
			}
		}
	}
	// Mint a webhook secret like HTTP create, but never return it via MCP.
	if secret, err := crypto.RandomToken(24); err == nil {
		_ = b.api.Store.SetWebhookSecret(ctx, b.teamID, created.ID, secret)
	}
	if created.FQDN == "" && created.DestinationID != nil {
		if srv, err := b.api.resolveServerForDomain(ctx, created.TeamID, nil, created.DestinationID); err == nil {
			if auto := generateResourceFQDN(created.Name, created.ID, srv); auto != "" {
				created.FQDN = proxy.NormalizeDomains(auto)
				if err := b.api.Store.UpdateApplication(ctx, created); err == nil {
					if err := b.api.claimDomainsErr(ctx, b.teamID, "application", created.ID, created.FQDN); err != nil {
						created.FQDN = ""
						_ = b.api.Store.UpdateApplication(ctx, created)
						_ = b.api.claimDomainsErr(ctx, b.teamID, "application", created.ID, "")
					}
				}
			}
		}
	}
	out := mcpAppsAppView(created)
	if warnings := b.api.syncApplicationDNS(ctx, created); len(warnings) > 0 {
		out["dns_warnings"] = warnings
	}
	return out, nil
}

func mcpAppsUpdateApplication(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	app, err := b.mcpAppsGetApp(ctx, args, store.ActionWrite)
	if err != nil {
		return nil, err
	}
	changed := false
	setStr := func(key string, dst *string) {
		if mcpAppsHas(args, key) {
			*dst = argStr(args, key)
			changed = true
		}
	}
	if mcpAppsHas(args, "name") {
		name := strings.TrimSpace(argStr(args, "name"))
		if name == "" {
			return nil, fmt.Errorf("name required")
		}
		app.Name = name
		changed = true
	}
	setStr("description", &app.Description)
	if mcpAppsHas(args, "build_pack") {
		bp, err := mcpAppsNormalizeBuildPack(argStr(args, "build_pack"))
		if err != nil {
			return nil, err
		}
		app.BuildPack = bp
		changed = true
	}
	setStr("git_repository", &app.GitRepository)
	setStr("git_branch", &app.GitBranch)
	if err := mcpAppsValidateGit(app.GitRepository, app.GitBranch); err != nil {
		return nil, err
	}
	if mcpAppsHas(args, "base_directory") {
		base, err := mcpAppsValidateBaseDir(argStr(args, "base_directory"))
		if err != nil {
			return nil, err
		}
		app.BaseDirectory = base
		changed = true
	}
	if mcpAppsHas(args, "dockerfile_location") {
		loc := strings.TrimSpace(argStr(args, "dockerfile_location"))
		if loc == "" || strings.Contains(loc, "..") {
			return nil, fmt.Errorf("invalid dockerfile_location")
		}
		app.DockerfileLocation = loc
		changed = true
	}
	if mcpAppsHas(args, "docker_compose_location") {
		raw := strings.TrimSpace(argStr(args, "docker_compose_location"))
		if raw != "" && raw != "auto" && raw != "auto-detect" {
			norm := services.NormalizeComposeLocation(raw)
			if norm == "" {
				return nil, fmt.Errorf("invalid docker_compose_location")
			}
			app.DockerComposeLocation = norm
		} else {
			app.DockerComposeLocation = services.NormalizeComposeLocation(raw)
		}
		changed = true
	}
	if mcpAppsHas(args, "ports_exposes") {
		ports := strings.TrimSpace(argStr(args, "ports_exposes"))
		if err := mcpAppsValidatePorts(ports); err != nil {
			return nil, err
		}
		app.PortsExposes = ports
		changed = true
	}
	if mcpAppsHas(args, "docker_registry_image_name") {
		img := strings.TrimSpace(argStr(args, "docker_registry_image_name"))
		if len(img) > 255 || strings.HasPrefix(img, "-") ||
			strings.ContainsAny(img, " \t\r\n;|&$`'\"<>") {
			return nil, fmt.Errorf("invalid docker_registry_image_name")
		}
		app.DockerRegistryImageName = img
		changed = true
	}
	if mcpAppsHas(args, "docker_registry_image_tag") {
		tag := strings.TrimSpace(argStr(args, "docker_registry_image_tag"))
		if len(tag) > 128 || strings.HasPrefix(tag, "-") ||
			strings.ContainsAny(tag, " \t\r\n;|&$`'\"<>") {
			return nil, fmt.Errorf("invalid docker_registry_image_tag")
		}
		app.DockerRegistryImageTag = tag
		changed = true
	}
	domainsChanged := false
	aggFQDN := ""
	if mcpAppsHas(args, "docker_compose_domains") {
		raw, err := json.Marshal(args["docker_compose_domains"])
		if err != nil {
			return nil, fmt.Errorf("invalid docker_compose_domains")
		}
		domains := parseComposeDomains(raw)
		if msg := validateComposeDomains(domains); msg != "" {
			return nil, fmt.Errorf("%s", msg)
		}
		agg := aggregateComposeDomains(domains)
		if agg != "" && !isValidHostnameList(agg) {
			return nil, fmt.Errorf("invalid fqdn in docker_compose_domains")
		}
		normalized, err := json.Marshal(domains)
		if err != nil {
			return nil, fmt.Errorf("invalid docker_compose_domains")
		}
		app.DockerComposeDomains = normalized
		if agg != "" {
			aggFQDN = proxy.NormalizeDomains(agg)
		} else {
			aggFQDN = app.FQDN
		}
		domainsChanged = true
		changed = true
	}
	previewNetChanged := false
	if mcpAppsHas(args, "preview_can_access_production_network") {
		want := argBool(args, "preview_can_access_production_network")
		// Granting preview code a path to production databases/services
		// is a security decision: team admin/owner only to turn it on.
		// Turning it off (back to isolation) needs only write access.
		if want && !app.PreviewCanAccessProductionNetwork {
			if err := b.mcpAppsRequireTeamAdmin(ctx); err != nil {
				return nil, err
			}
		}
		if want != app.PreviewCanAccessProductionNetwork {
			previewNetChanged = true
		}
		changed = true
	}
	if !changed {
		return nil, fmt.Errorf("no updatable fields provided")
	}
	var warnings []string
	if domainsChanged {
		// Claims the aggregate hosts and persists the whole app (incl.
		// the per-unit map) in one update, mirroring the HTTP handler.
		w, err := b.mcpAppsSetAppFQDN(ctx, app, aggFQDN)
		if err != nil {
			return nil, err
		}
		warnings = w
	} else if err := b.api.Store.UpdateApplication(ctx, app); err != nil {
		return nil, err
	}
	if previewNetChanged {
		want := argBool(args, "preview_can_access_production_network")
		if err := b.api.Store.SetApplicationPreviewProdNetworkAccess(ctx, b.teamID, app.ID, want); err != nil {
			return nil, err
		}
	}
	fresh, err := b.api.Store.GetApplication(ctx, b.teamID, app.ID)
	if err != nil {
		return nil, err
	}
	view := mcpAppsAppView(fresh)
	if len(warnings) > 0 {
		view["dns_warnings"] = warnings
	}
	return view, nil
}

func mcpAppsDeployApplication(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	app, err := b.mcpAppsGetApp(ctx, args, store.ActionDeploy)
	if err != nil {
		return nil, err
	}
	if err := mcpAppsBusyErr(app.Status); err != nil {
		return nil, err
	}
	// Reuse the existing backend deploy path (destination, freeze, queue
	// limit, enqueue). It re-checks ActionDeploy itself.
	return b.DeployApplication(ctx, app.ID.String(), argBool(args, "force_rebuild"))
}

// mcpAppsPowerApplication mirrors queueResourcePower (HTTP-bound) for
// start/stop/restart: same busy guard, same queued job payload, so compose
// applications are handled by applyApplicationPower in the worker.
func mcpAppsPowerApplication(action, interim, statusOnOK string) func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	return func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
		app, err := b.mcpAppsGetApp(ctx, args, store.ActionDeploy)
		if err != nil {
			return nil, err
		}
		status, err := b.api.resourceStatus(ctx, b.teamID, "application", app.ID)
		if err != nil {
			return nil, err
		}
		if err := mcpAppsBusyErr(status); err != nil {
			return nil, err
		}
		payload, _ := json.Marshal(map[string]string{
			"resource_type": "application",
			"resource_id":   app.ID.String(),
			"action":        action,
			"status_on_ok":  statusOnOK,
		})
		job, err := b.api.Store.EnqueueJob(ctx, b.teamID, "resource_power", payload)
		if err != nil {
			return nil, err
		}
		_ = b.api.setResourceStatus(ctx, "application", app.ID, interim)
		return map[string]any{"id": app.ID, "job_id": job.ID, "status": interim}, nil
	}
}

func mcpAppsApplicationLogs(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	app, err := b.mcpAppsGetApp(ctx, args, store.ActionRead)
	if err != nil {
		return nil, err
	}
	if app.DestinationID == nil {
		return nil, fmt.Errorf("application has no destination")
	}
	dest, err := b.api.Store.GetDestination(ctx, b.teamID, *app.DestinationID)
	if err != nil {
		return nil, err
	}
	client, err := b.api.dialServerTeam(ctx, b.teamID, dest.ServerID)
	if err != nil {
		return nil, fmt.Errorf("%s", redact.Secrets(err.Error()))
	}
	var live []string
	if app.BuildPack == "dockercompose" {
		project := "dockfin-" + app.ID.String()[:8]
		out, _, err := sshx.RunArgs(client, "docker", "ps", "-a",
			"--filter", "label=com.docker.compose.project="+project, "--format", "{{.Names}}")
		if err == nil {
			live = composeContainerNames(out)
		}
	}
	container := strings.TrimSpace(argStr(args, "container"))
	if container == "" {
		if len(live) > 0 {
			container = live[0]
		} else if app.BuildPack != "dockercompose" {
			container = "dockfin-" + app.ID.String()
		}
	}
	if container == "" || !applicationLogContainerAllowed(app, container, live) {
		return nil, fmt.Errorf("container is not part of this application")
	}
	tail := argInt(args, "tail", 200)
	if tail <= 0 {
		tail = 200
	}
	if tail > 500 {
		tail = 500
	}
	out, errOut, err := sshx.RunArgsContext(ctx, client, "docker", "logs", "--tail", strconv.Itoa(tail), container)
	text := out
	if strings.TrimSpace(errOut) != "" {
		// docker logs writes the app's stderr to stderr; include both.
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		text += errOut
	}
	if err != nil && strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("docker logs: %s", redact.Secrets(err.Error()))
	}
	// Redact this app's own env values (fetched only for redaction, never
	// returned) plus generic secret shapes.
	var secretValues []string
	if vars, err := b.api.Store.ListEnvVars(ctx, b.teamID, "application", app.ID, true); err == nil {
		for _, v := range vars {
			secretValues = append(secretValues, v.Value)
		}
	}
	text = mcpAppsRedactLog(text, secretValues)
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		lines = []string{}
	}
	if len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	const maxLogBytes = 64 << 10
	truncated := false
	total := 0
	kept := lines[:0]
	for _, line := range lines {
		if total+len(line)+1 > maxLogBytes {
			truncated = true
			break
		}
		total += len(line) + 1
		kept = append(kept, line)
	}
	return map[string]any{
		"id": app.ID, "container": container, "tail": tail,
		"lines": kept, "count": len(kept), "truncated": truncated,
	}, nil
}

func mcpAppsListEnvVars(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	app, err := b.mcpAppsGetApp(ctx, args, store.ActionRead)
	if err != nil {
		return nil, err
	}
	b.api.ensureApplicationComposeEnv(ctx, b.teamID, app.ID)
	vars, err := b.api.Store.ListEnvVars(ctx, b.teamID, "application", app.ID, false)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(vars))
	for _, v := range vars {
		if mcpAppsHas(args, "is_preview") && v.IsPreview != argBool(args, "is_preview") {
			continue
		}
		out = append(out, mcpAppsEnvVarView(v))
	}
	return map[string]any{"id": app.ID, "environment_variables": out, "count": len(out)}, nil
}

func mcpAppsSetEnvVar(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	app, err := b.mcpAppsGetApp(ctx, args, store.ActionWrite)
	if err != nil {
		return nil, err
	}
	if err := b.mcpAppsAllowManage(ctx, "application", app.ID); err != nil {
		return nil, err
	}
	key := strings.TrimSpace(argStr(args, "key"))
	if !envvars.ValidEnvKey(key) {
		return nil, fmt.Errorf("invalid environment variable key")
	}
	if !mcpAppsHas(args, "value") {
		return nil, fmt.Errorf("value required")
	}
	if _, ok := args["value"].(string); !ok {
		return nil, fmt.Errorf("value must be a string")
	}
	if len(mcpAppsRawStr(args, "value")) > 64<<10 || len(argStr(args, "comment")) > 1000 {
		return nil, fmt.Errorf("value or comment too large")
	}
	literal := argBool(args, "is_literal") || argBool(args, "is_multiline")
	v, err := b.api.Store.UpsertEnvVar(ctx, b.teamID, "application", app.ID, store.UpsertEnvVarInput{
		Key:           key,
		Value:         mcpAppsRawStr(args, "value"),
		Runtime:       mcpAppsBoolDefault(args, "is_runtime", true),
		Buildtime:     mcpAppsBoolDefault(args, "is_buildtime", isPublicBuildEnvKey(key)),
		Literal:       literal,
		Multiline:     argBool(args, "is_multiline"),
		Locked:        argBool(args, "is_locked"),
		IsPreview:     argBool(args, "is_preview"),
		IsBuildSecret: argBool(args, "is_build_secret"),
		Comment:       argStr(args, "comment"),
	})
	if err != nil {
		return nil, err
	}
	// Never echo the value back, locked or not.
	v.Value = ""
	return mcpAppsEnvVarView(*v), nil
}

func mcpAppsDeleteEnvVar(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	var varID uuid.UUID
	if id, err := mcpAppsOptUUID(args, "var_id"); err != nil {
		return nil, err
	} else if id != nil {
		varID = *id
	} else {
		// application id + key form
		app, err := b.mcpAppsGetApp(ctx, args, store.ActionWrite)
		if err != nil {
			return nil, err
		}
		key := strings.TrimSpace(argStr(args, "key"))
		if key == "" {
			return nil, fmt.Errorf("var_id or id+key required")
		}
		vars, err := b.api.Store.ListEnvVars(ctx, b.teamID, "application", app.ID, false)
		if err != nil {
			return nil, err
		}
		for _, v := range vars {
			if v.Key == key && v.IsPreview == argBool(args, "is_preview") {
				varID = v.ID
				break
			}
		}
		if varID == uuid.Nil {
			return nil, store.ErrNotFound
		}
	}
	typ, rid, err := b.api.Store.EnvVarTarget(ctx, b.teamID, varID)
	if err != nil {
		return nil, err
	}
	if typ != "application" {
		return nil, fmt.Errorf("environment variable does not belong to an application")
	}
	if err := b.mcpAppsAllowManage(ctx, "application", rid); err != nil {
		return nil, err
	}
	if err := b.api.Store.DeleteEnvVar(ctx, b.teamID, varID); err != nil {
		return nil, err
	}
	return map[string]any{"var_id": varID, "application_id": rid, "status": "deleted"}, nil
}

// ---- domains (application FQDN list) ----

func mcpAppsDomainList(app *store.Application) []map[string]any {
	out := []map[string]any{}
	for _, entry := range proxy.SplitDomainEntries(app.FQDN) {
		out = append(out, map[string]any{
			"domain": entry,
			"host":   proxy.HostFromDomainEntry(entry),
		})
	}
	return out
}

func mcpAppsListDomains(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	app, err := b.mcpAppsGetApp(ctx, args, store.ActionRead)
	if err != nil {
		return nil, err
	}
	domains := mcpAppsDomainList(app)
	return map[string]any{"id": app.ID, "fqdn": app.FQDN, "domains": domains, "count": len(domains), "docker_compose_domains": parseComposeDomains(app.DockerComposeDomains)}, nil
}

// mcpAppsSetAppFQDN claims the new FQDN, persists it and rewrites domain env,
// rolling the claim back if the update fails (mirrors handleUpdateApplication).
func (b *mcpBackend) mcpAppsSetAppFQDN(ctx context.Context, app *store.Application, fqdn string) ([]string, error) {
	orig := app.FQDN
	if err := b.api.assertDomainAvailable(mcpAppsRequest(ctx), fqdn, "application", app.ID); err != nil {
		return nil, err
	}
	if err := b.api.claimDomainsErr(ctx, b.teamID, "application", app.ID, fqdn); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, errDomainClaimed
		}
		return nil, err
	}
	app.FQDN = fqdn
	if err := b.api.Store.UpdateApplication(ctx, app); err != nil {
		_ = b.api.claimDomainsErr(ctx, b.teamID, "application", app.ID, orig)
		app.FQDN = orig
		return nil, err
	}
	b.api.rewriteResourceDomainEnv(ctx, b.teamID, "application", app.ID, app.FQDN)
	return b.api.syncApplicationDNS(ctx, app), nil
}

func mcpAppsAddDomain(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	app, err := b.mcpAppsGetApp(ctx, args, store.ActionWrite)
	if err != nil {
		return nil, err
	}
	domain := strings.TrimSpace(argStr(args, "domain"))
	if domain == "" {
		domain = strings.TrimSpace(argStr(args, "fqdn"))
	}
	if domain == "" || len(proxy.SplitDomainEntries(domain)) != 1 || !isValidHostnameList(domain) {
		return nil, fmt.Errorf("invalid domain")
	}
	entry := proxy.NormalizeDomains(domain)
	host := proxy.HostFromDomainEntry(entry)
	unit := strings.TrimSpace(argStr(args, "unit"))
	port := argInt(args, "port", 0)
	if port < 0 || port > 65535 {
		return nil, fmt.Errorf("port out of range")
	}
	if unit != "" {
		domains := parseComposeDomains(app.DockerComposeDomains)
		e := domains[unit]
		// Append to the unit's domain list unless already routed there.
		routed := false
		for _, have := range proxy.HostsFromDomainList(e.Domain) {
			if have == host {
				routed = true
			}
		}
		if !routed {
			if strings.TrimSpace(e.Domain) == "" {
				e.Domain = entry
			} else {
				e.Domain = e.Domain + "," + entry
			}
		}
		if port > 0 {
			e.Port = &port
		}
		domains[unit] = e
		if msg := validateComposeDomains(domains); msg != "" {
			return nil, fmt.Errorf("%s", msg)
		}
		raw, err := json.Marshal(domains)
		if err != nil {
			return nil, err
		}
		app.DockerComposeDomains = raw
	}
	for _, have := range proxy.HostsFromDomainList(app.FQDN) {
		if have == host && unit == "" {
			return map[string]any{"id": app.ID, "fqdn": app.FQDN, "domains": mcpAppsDomainList(app), "status": "already_present"}, nil
		}
	}
	entries := proxy.SplitDomainEntries(app.FQDN)
	present := false
	for _, have := range proxy.HostsFromDomainList(app.FQDN) {
		if have == host {
			present = true
		}
	}
	if !present {
		entries = append(entries, entry)
	}
	warnings, err := b.mcpAppsSetAppFQDN(ctx, app, proxy.NormalizeDomains(strings.Join(entries, ",")))
	if err != nil {
		return nil, err
	}
	out := map[string]any{"id": app.ID, "fqdn": app.FQDN, "domains": mcpAppsDomainList(app), "status": "added", "docker_compose_domains": parseComposeDomains(app.DockerComposeDomains)}
	if len(warnings) > 0 {
		out["dns_warnings"] = warnings
	}
	return out, nil
}

func mcpAppsRemoveDomain(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	app, err := b.mcpAppsGetApp(ctx, args, store.ActionWrite)
	if err != nil {
		return nil, err
	}
	domain := strings.TrimSpace(argStr(args, "domain"))
	if domain == "" {
		domain = strings.TrimSpace(argStr(args, "fqdn"))
	}
	if domain == "" {
		return nil, fmt.Errorf("domain required")
	}
	host := proxy.HostFromDomainEntry(domain)
	var kept []string
	removed := false
	for _, entry := range proxy.SplitDomainEntries(app.FQDN) {
		if proxy.HostFromDomainEntry(entry) == host {
			removed = true
			continue
		}
		kept = append(kept, entry)
	}
	// Also strip the host from the per-unit map, or the next deploy
	// would keep routing it to its unit.
	domains := parseComposeDomains(app.DockerComposeDomains)
	for unit, e := range domains {
		var unitKept []string
		for _, entry := range proxy.SplitDomainEntries(e.Domain) {
			if proxy.HostFromDomainEntry(entry) == host {
				removed = true
				continue
			}
			unitKept = append(unitKept, entry)
		}
		e.Domain = strings.Join(unitKept, ",")
		domains[unit] = e
	}
	if raw, err := json.Marshal(domains); err == nil {
		app.DockerComposeDomains = raw
	}
	if !removed {
		return nil, fmt.Errorf("domain %s is not assigned to this application", host)
	}
	warnings, err := b.mcpAppsSetAppFQDN(ctx, app, proxy.NormalizeDomains(strings.Join(kept, ",")))
	if err != nil {
		return nil, err
	}
	out := map[string]any{"id": app.ID, "fqdn": app.FQDN, "domains": mcpAppsDomainList(app), "status": "removed", "docker_compose_domains": parseComposeDomains(app.DockerComposeDomains)}
	if len(warnings) > 0 {
		out["dns_warnings"] = warnings
	}
	return out, nil
}

func mcpAppsDeleteApplication(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	app, err := b.mcpAppsGetApp(ctx, args, store.ActionDelete)
	if err != nil {
		return nil, err
	}
	if err := mcpAppsBusyErr(app.Status); err != nil {
		return nil, err
	}
	boolPtr := func(key string) *bool {
		if !mcpAppsHas(args, key) {
			return nil // DeleteOptions defaults nil to true
		}
		v := argBool(args, key)
		return &v
	}
	opts := DeleteOptions{
		DeleteVolumes:        boolPtr("delete_volumes"),
		DeleteConfigurations: boolPtr("delete_configurations"),
		DeleteNetworks:       boolPtr("delete_networks"),
		DockerCleanup:        boolPtr("docker_cleanup"),
	}
	job, err := b.api.scheduleDelete(ctx, b.teamID, "application", app.ID, opts, uuid.Nil, 0)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"id": app.ID, "name": app.Name, "job_id": job.ID, "status": "deleting",
		"delete_volumes": opts.volumes(), "delete_configurations": opts.configurations(),
		"delete_networks": opts.networks(), "docker_cleanup": opts.dockerCleanup(),
	}, nil
}
