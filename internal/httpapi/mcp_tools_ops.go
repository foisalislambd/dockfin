package httpapi

// MCP ops tools (TOOLS-B): databases, services/templates, backups,
// deployments, scheduled tasks, notifications, teams, audit, instance/system.
//
// Contract with the MCP core (implemented in parallel): mcpTool, mcpScope
// consts, arg*/prop*/schemaObj/mcpMask/mcpPage helpers, and mcpBackend with
// api/teamID/userID/scopes/tokenID/instanceAdmin. Scope, confirm, audit and
// rate limiting are enforced centrally; every Destructive tool below carries
// a required "confirm" property in its schema.
//
// Every handler is team-scoped (store lookups take b.teamID) and additionally
// honours project ACLs via allowResource/allowResourceAction (or a manage
// check where the HTTP API requires a manage grant). Secrets are never
// returned: database passwords, compose bodies, notification destinations,
// S3 keys and instance SMTP/Resend secrets are masked or absent.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/backup"
	"github.com/dockfin/dockfin/internal/crypto"
	"github.com/dockfin/dockfin/internal/database"
	"github.com/dockfin/dockfin/internal/notify"
	"github.com/dockfin/dockfin/internal/paneltls"
	"github.com/dockfin/dockfin/internal/proxy"
	"github.com/dockfin/dockfin/internal/redact"
	"github.com/dockfin/dockfin/internal/scheduler"
	"github.com/dockfin/dockfin/internal/services"
	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/terminal"
	"github.com/dockfin/dockfin/internal/version"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

// ---- schema helpers -------------------------------------------------------

func opsSchema(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	return schemaObj(props, required...)
}

// opsDestructiveSchema adds the central confirm gate to a destructive tool.
func opsDestructiveSchema(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	props["confirm"] = propBool("Must be true to confirm this destructive action.")
	return schemaObj(props, append(required, "confirm")...)
}

func opsLimitProp() map[string]any {
	return propInt("Maximum items to return (default 50, max 100).")
}

func opsTailProp() map[string]any {
	return propInt("Log lines to return from the end (default 200, max 1000).")
}

func opsTail(args map[string]any) int {
	n := argInt(args, "tail", 200)
	if n <= 0 {
		n = 200
	}
	if n > 1000 {
		n = 1000
	}
	return n
}

// ---- access helpers -------------------------------------------------------

func opsRole(ctx context.Context, b *mcpBackend) (string, error) {
	if b.userID == uuid.Nil {
		return "", nil
	}
	return b.api.Store.UserRoleOnTeam(ctx, b.userID, b.teamID)
}

func opsRequireTeamAdmin(ctx context.Context, b *mcpBackend) error {
	role, err := opsRole(ctx, b)
	if err != nil {
		return err
	}
	if role != "owner" && role != "admin" {
		return fmt.Errorf("admin or owner role required")
	}
	return nil
}

func opsRequireInstanceAdmin(b *mcpBackend) error {
	if !b.instanceAdmin {
		return fmt.Errorf("instance admin required")
	}
	return nil
}

// opsRequireManage mirrors requireManageAccess (HTTP): team admins and
// unrestricted members pass; project-restricted members need a manage grant.
func opsRequireManage(ctx context.Context, b *mcpBackend, kind string, id uuid.UUID) error {
	if b.userID == uuid.Nil {
		return fmt.Errorf("unauthenticated")
	}
	if role, err := opsRole(ctx, b); err == nil && (role == "owner" || role == "admin") {
		return nil
	}
	scope, err := b.api.Store.MemberAccess(ctx, b.teamID, b.userID, "")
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

// opsEnvVisible reports whether envID is visible under the caller's project
// ACL (unrestricted callers see everything).
func opsEnvFilter(ctx context.Context, b *mcpBackend) (func(uuid.UUID) bool, error) {
	if b.userID == uuid.Nil {
		return nil, fmt.Errorf("unauthenticated")
	}
	scope, err := b.api.Store.MemberAccess(ctx, b.teamID, b.userID, "")
	if err != nil {
		return nil, err
	}
	if scope.Unrestricted {
		return func(uuid.UUID) bool { return true }, nil
	}
	return func(envID uuid.UUID) bool {
		projectID, ok := scope.EnvProject[envID]
		if !ok {
			return false
		}
		_, granted := scope.Grants[projectID]
		return granted
	}, nil
}

func opsOptionalUUID(args map[string]any, key string) (*uuid.UUID, error) {
	s := strings.TrimSpace(argStr(args, key))
	if s == "" {
		return nil, nil
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return nil, fmt.Errorf("invalid %s", key)
	}
	return &id, nil
}

// ---- shared views ---------------------------------------------------------

func opsDBView(db *store.Database) map[string]any {
	return map[string]any{
		"id": db.ID, "name": db.Name, "description": db.Description,
		"engine": db.Engine, "image": db.Image, "status": db.Status,
		"environment_id": db.EnvironmentID, "destination_id": db.DestinationID,
		"is_public": db.IsPublic, "public_port": db.PublicPort,
		"enable_ssl": db.EnableSSL, "created_at": db.CreatedAt,
	}
}

// opsDBConnection describes how to reach a database without its password.
func opsDBConnection(db *store.Database) map[string]any {
	user, dbName, port := "", "", 0
	switch db.Engine {
	case "postgresql":
		user, dbName, port = "postgres", "postgres", 5432
	case "mysql", "mariadb":
		user, port = "root", 3306
	case "mongodb":
		user, dbName, port = "dockfin", "admin", 27017
	case "redis", "keydb", "dragonfly":
		port = 6379
	case "clickhouse":
		user, dbName, port = "default", "default", 8123
	}
	conn := map[string]any{
		"host": database.ContainerName(db.ID.String()), "port": port,
		"user": user, "database": dbName, "password": mcpMask("set"),
		"note": "host is the internal container name (same-environment network); password is never returned by MCP",
	}
	if db.Engine == "sqlite" {
		files, _ := database.SqliteDatabases(db.EngineConfig)
		conn = map[string]any{"sqlite_databases": files, "note": "sqlite is a file database; no host/port/password"}
	}
	if db.IsPublic && db.PublicPort != nil {
		conn["public_port"] = *db.PublicPort
	}
	return conn
}

func opsSvcView(svc *store.Service) map[string]any {
	// Compose bodies are omitted: they routinely embed secrets.
	return map[string]any{
		"id": svc.ID, "name": svc.Name, "description": svc.Description,
		"service_type": svc.ServiceType, "status": svc.Status, "fqdn": svc.FQDN,
		"environment_id": svc.EnvironmentID, "server_id": svc.ServerID,
		"destination_id": svc.DestinationID, "is_force_https": svc.IsForceHTTPS,
		"created_at": svc.CreatedAt,
	}
}

func opsCapLogLines(raw string, tail int) []string {
	raw = strings.TrimRight(raw, "\n")
	if raw == "" {
		return []string{}
	}
	lines := strings.Split(raw, "\n")
	if len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	out := make([]string, 0, len(lines))
	total := 0
	for _, line := range lines {
		line = redact.Secrets(strings.TrimRight(line, "\r"))
		if len(line) > 2000 {
			line = line[:2000] + "…"
		}
		total += len(line)
		if total > 64<<10 {
			out = append(out, "… (log truncated)")
			break
		}
		out = append(out, line)
	}
	return out
}

func opsBusyErr(status string) error {
	switch status {
	case "stopping", "starting", "restarting", "deleting":
		return fmt.Errorf("wait until %s finishes", status)
	}
	return nil
}

// opsPower queues a resource_power job exactly like queueResourcePower (HTTP).
func opsPower(ctx context.Context, b *mcpBackend, kind string, id uuid.UUID, action, interim, statusOnOK string) (any, error) {
	if err := b.api.allowResourceAction(ctx, b.teamID, b.userID, kind, id, store.ActionDeploy); err != nil {
		return nil, err
	}
	status, err := b.api.resourceStatus(ctx, b.teamID, kind, id)
	if err != nil {
		return nil, err
	}
	if err := opsBusyErr(status); err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(map[string]string{
		"resource_type": kind, "resource_id": id.String(),
		"action": action, "status_on_ok": statusOnOK,
	})
	job, err := b.api.Store.EnqueueJob(ctx, b.teamID, "resource_power", payload)
	if err != nil {
		return nil, err
	}
	_ = b.api.setResourceStatus(ctx, kind, id, interim)
	return map[string]any{"id": id, "job_id": job.ID, "status": interim}, nil
}

func opsDeleteOptions(args map[string]any) DeleteOptions {
	var opts DeleteOptions
	set := func(key string, dst **bool) {
		if _, ok := args[key]; ok {
			v := argBool(args, key)
			*dst = &v
		}
	}
	set("delete_volumes", &opts.DeleteVolumes)
	set("delete_configurations", &opts.DeleteConfigurations)
	set("delete_networks", &opts.DeleteNetworks)
	set("docker_cleanup", &opts.DockerCleanup)
	return opts
}

func opsDeleteProps() map[string]any {
	return map[string]any{
		"delete_volumes":        propBool("Delete volumes/data (default true)."),
		"delete_configurations": propBool("Delete stored configuration (default true)."),
		"delete_networks":       propBool("Delete docker networks (default true)."),
		"docker_cleanup":        propBool("Run docker cleanup after deletion (default true)."),
	}
}

// opsScheduleDelete is the shared destructive path for databases/services.
func opsScheduleDelete(ctx context.Context, b *mcpBackend, kind string, id uuid.UUID, status string, args map[string]any) (any, error) {
	if err := b.api.allowResource(ctx, b.teamID, b.userID, kind, id, false, true); err != nil {
		return nil, err
	}
	if err := opsBusyErr(status); err != nil {
		return nil, err
	}
	job, err := b.api.scheduleDelete(ctx, b.teamID, kind, id, opsDeleteOptions(args), uuid.Nil, 0)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "job_id": job.ID, "status": "deleting"}, nil
}

func opsDialServer(ctx context.Context, b *mcpBackend, serverID uuid.UUID) (*ssh.Client, error) {
	return b.api.dialServerTeam(ctx, b.teamID, serverID)
}

// opsDBSSH dials a database's server and resolves its password (never returned).
func opsDBSSH(ctx context.Context, b *mcpBackend, db *store.Database) (*ssh.Client, string, error) {
	if db.DestinationID == nil {
		return nil, "", fmt.Errorf("database has no destination")
	}
	dest, err := b.api.Store.GetDestination(ctx, b.teamID, *db.DestinationID)
	if err != nil {
		return nil, "", err
	}
	client, err := opsDialServer(ctx, b, dest.ServerID)
	if err != nil {
		return nil, "", err
	}
	password := ""
	if enc, err := b.api.Store.GetDatabaseCredentials(ctx, b.teamID, db.ID); err == nil && enc != "" {
		plain, err := b.api.Store.Box.Decrypt(enc)
		if err != nil {
			return nil, "", fmt.Errorf("decrypt credentials")
		}
		var creds map[string]string
		if json.Unmarshal(plain, &creds) == nil {
			password = creds["password"]
		}
	}
	return client, password, nil
}

func opsDockerLogs(ctx context.Context, client *ssh.Client, container string, tail int) ([]string, error) {
	stdout, stderr, err := sshx.RunArgsContext(ctx, client, "docker", "logs", "--tail", fmt.Sprint(tail), container)
	combined := stdout
	if stderr != "" {
		if combined != "" && !strings.HasSuffix(combined, "\n") {
			combined += "\n"
		}
		combined += stderr
	}
	if err != nil && strings.TrimSpace(combined) == "" {
		return nil, fmt.Errorf("docker logs: %s", redact.Secrets(err.Error()))
	}
	return opsCapLogLines(combined, tail), nil
}

// ---- databases ------------------------------------------------------------

func opsListDatabases(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	envID, err := opsOptionalUUID(args, "environment_id")
	if err != nil {
		return nil, err
	}
	list, err := b.api.Store.ListDatabases(ctx, b.teamID, envID)
	if err != nil {
		return nil, err
	}
	keep, err := opsEnvFilter(ctx, b)
	if err != nil {
		return nil, err
	}
	limit := mcpPage(args)
	out := make([]map[string]any, 0, len(list))
	for i := range list {
		if !keep(list[i].EnvironmentID) {
			continue
		}
		if len(out) >= limit {
			break
		}
		out = append(out, opsDBView(&list[i]))
	}
	return map[string]any{"databases": out, "count": len(out)}, nil
}

func opsGetDatabase(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	id, err := argUUID(args, "id")
	if err != nil {
		return nil, err
	}
	db, err := b.api.Store.GetDatabase(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	if err := b.api.allowResource(ctx, b.teamID, b.userID, "database", db.ID, false, false); err != nil {
		return nil, err
	}
	view := opsDBView(db)
	conn := opsDBConnection(db)
	if enc, err := b.api.Store.GetDatabaseCredentials(ctx, b.teamID, db.ID); err == nil && enc == "" {
		delete(conn, "password")
	}
	if db.IsPublic && db.DestinationID != nil {
		if dest, err := b.api.Store.GetDestination(ctx, b.teamID, *db.DestinationID); err == nil {
			if srv, err := b.api.Store.GetServer(ctx, b.teamID, dest.ServerID); err == nil {
				host := srv.PublicIP
				if host == "" {
					host = srv.IP
				}
				conn["public_host"] = host
			}
		}
	}
	view["connection"] = conn
	return view, nil
}

var opsDBEngines = map[string]bool{
	"postgresql": true, "mysql": true, "mariadb": true, "mongodb": true,
	"redis": true, "keydb": true, "dragonfly": true, "clickhouse": true, "sqlite": true,
}

func opsCreateDatabase(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	envID, err := argUUID(args, "environment_id")
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(argStr(args, "name"))
	engine := strings.ToLower(strings.TrimSpace(argStr(args, "engine")))
	if name == "" || engine == "" {
		return nil, fmt.Errorf("environment_id, name and engine are required")
	}
	if !opsDBEngines[engine] {
		return nil, fmt.Errorf("unsupported engine %q", engine)
	}
	if _, err := b.api.Store.GetEnvironment(ctx, b.teamID, envID); err != nil {
		return nil, err
	}
	if err := b.api.allowResource(ctx, b.teamID, b.userID, "environment", envID, true, false); err != nil {
		return nil, err
	}
	isPublic := argBool(args, "is_public")
	var publicPort *int
	if _, ok := args["public_port"]; ok {
		p := argInt(args, "public_port", 0)
		if p < 1024 || p > 65535 {
			return nil, fmt.Errorf("public_port must be between 1024 and 65535")
		}
		publicPort = &p
	}
	if len(name) > 255 || len(argStr(args, "description")) > 2000 {
		return nil, fmt.Errorf("name or description too large")
	}
	image := strings.TrimSpace(argStr(args, "image"))
	if image != "" && (len(image) > 255 || strings.HasPrefix(image, "-") || strings.ContainsAny(image, " \t\n\r;|&$`\"'<>")) {
		return nil, fmt.Errorf("invalid image")
	}
	password := argStr(args, "password")
	if password != "" && len(password) < 8 {
		return nil, fmt.Errorf("password must be at least 8 characters")
	}
	var engineConfig json.RawMessage
	if engine == "sqlite" {
		if isPublic {
			return nil, fmt.Errorf("sqlite is a file and is not published on a port")
		}
		files, err := database.NormalizeSqliteDatabases(argStr(args, "sqlite_databases"))
		if err != nil {
			return nil, err
		}
		engineConfig, _ = json.Marshal(map[string]string{"sqlite_databases": files})
		password = ""
	} else if password == "" {
		pw, err := crypto.RandomToken(12)
		if err != nil {
			return nil, err
		}
		password = pw
	}
	creds, _ := json.Marshal(map[string]string{"password": password})
	enc, err := b.api.Store.Box.Encrypt(creds)
	if err != nil {
		return nil, err
	}
	db := &store.Database{
		TeamID: b.teamID, EnvironmentID: envID, Name: name,
		Description: argStr(args, "description"), Engine: engine, Image: image,
		IsPublic: isPublic, PublicPort: publicPort, EngineConfig: engineConfig,
	}
	destID, err := opsOptionalUUID(args, "destination_id")
	if err != nil {
		return nil, err
	}
	if destID != nil {
		if _, err := b.api.Store.GetDestination(ctx, b.teamID, *destID); err != nil {
			return nil, err
		}
		db.DestinationID = destID
	}
	created, err := b.api.Store.CreateDatabase(ctx, db, enc)
	if err != nil {
		return nil, err
	}
	view := opsDBView(created)
	view["connection"] = opsDBConnection(created)
	view["note"] = "password was generated/stored encrypted and is not returned by MCP; start_database deploys it"
	return view, nil
}

func opsDatabaseLogs(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	id, err := argUUID(args, "id")
	if err != nil {
		return nil, err
	}
	db, err := b.api.Store.GetDatabase(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	if err := b.api.allowResource(ctx, b.teamID, b.userID, "database", db.ID, false, false); err != nil {
		return nil, err
	}
	if db.DestinationID == nil {
		return map[string]any{"id": db.ID, "logs": []string{}, "note": "database has no destination; no container logs available"}, nil
	}
	dest, err := b.api.Store.GetDestination(ctx, b.teamID, *db.DestinationID)
	if err != nil {
		return nil, err
	}
	client, err := opsDialServer(ctx, b, dest.ServerID)
	if err != nil {
		return nil, err
	}
	container := database.ContainerName(db.ID.String())
	lines, err := opsDockerLogs(ctx, client, container, opsTail(args))
	if err != nil {
		return map[string]any{"id": db.ID, "container": container, "logs": []string{}, "note": redact.Secrets(err.Error())}, nil
	}
	return map[string]any{"id": db.ID, "container": container, "logs": lines}, nil
}

// ---- services & templates -------------------------------------------------

func opsListServices(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	envID, err := opsOptionalUUID(args, "environment_id")
	if err != nil {
		return nil, err
	}
	list, err := b.api.Store.ListServices(ctx, b.teamID, envID)
	if err != nil {
		return nil, err
	}
	keep, err := opsEnvFilter(ctx, b)
	if err != nil {
		return nil, err
	}
	limit := mcpPage(args)
	out := make([]map[string]any, 0, len(list))
	for i := range list {
		if !keep(list[i].EnvironmentID) {
			continue
		}
		if len(out) >= limit {
			break
		}
		out = append(out, opsSvcView(&list[i]))
	}
	return map[string]any{"services": out, "count": len(out)}, nil
}

func opsGetService(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	id, err := argUUID(args, "id")
	if err != nil {
		return nil, err
	}
	svc, err := b.api.Store.GetService(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	if err := b.api.allowResource(ctx, b.teamID, b.userID, "service", svc.ID, false, false); err != nil {
		return nil, err
	}
	view := opsSvcView(svc)
	compose := svc.DockerCompose
	if compose == "" {
		compose = svc.DockerComposeRaw
	}
	units := make([]map[string]any, 0)
	for _, u := range services.ParseComposeUnits(compose) {
		units = append(units, map[string]any{"name": u.Name, "image": u.Image, "status": svc.Status})
	}
	view["units"] = units
	return view, nil
}

func opsListTemplates(_ context.Context, _ *mcpBackend, args map[string]any) (any, error) {
	search := strings.ToLower(strings.TrimSpace(argStr(args, "search")))
	category := strings.ToLower(strings.TrimSpace(argStr(args, "category")))
	limit := mcpPage(args)
	out := make([]map[string]any, 0)
	for _, t := range services.ListTemplates() {
		if category != "" && !strings.EqualFold(t.Category, category) {
			continue
		}
		if search != "" {
			hay := strings.ToLower(t.Type + " " + t.Name + " " + t.Description + " " + t.Category)
			if !strings.Contains(hay, search) {
				continue
			}
		}
		if len(out) >= limit {
			break
		}
		out = append(out, map[string]any{
			"slug": t.Type, "name": t.Name, "description": t.Description, "category": t.Category,
		})
	}
	return map[string]any{"templates": out, "count": len(out)}, nil
}

func opsFindTemplate(slugOrName string) (services.Template, error) {
	key := strings.TrimSpace(slugOrName)
	if key == "" {
		return services.Template{}, fmt.Errorf("template slug or name is required")
	}
	if tpl, err := services.GetTemplate(key); err == nil {
		return tpl, nil
	}
	for _, t := range services.ListTemplates() {
		if strings.EqualFold(t.Type, key) || strings.EqualFold(t.Name, key) {
			return services.GetTemplate(t.Type)
		}
	}
	return services.Template{}, fmt.Errorf("unknown template %q (use list_templates)", key)
}

// opsDeployTemplate mirrors handleCreateService's one-click template path,
// then queues a deployment via the existing DeployService backend method
// (unless deploy=false). A deploy failure after creation is reported in
// deploy_error instead of hiding the created service.
func opsDeployTemplate(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	// Creating a service is a write, not just a deploy: a deploy-only
	// token must not mint new resources (with public domains) .
	if !b.hasScope(scopeWrite) {
		return nil, fmt.Errorf("insufficient scope: deploy_template requires the write and deploy scopes")
	}
	envID, err := argUUID(args, "environment_id")
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(argStr(args, "name"))
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	tpl, err := opsFindTemplate(argStr(args, "template"))
	if err != nil {
		return nil, err
	}
	if _, err := b.api.Store.GetEnvironment(ctx, b.teamID, envID); err != nil {
		return nil, err
	}
	if err := b.api.allowResource(ctx, b.teamID, b.userID, "environment", envID, true, false); err != nil {
		return nil, err
	}
	svc := &store.Service{
		TeamID: b.teamID, EnvironmentID: envID, Name: name,
		Description: argStr(args, "description"), ServiceType: tpl.Type,
		DockerComposeRaw: tpl.Compose, FQDN: strings.TrimSpace(argStr(args, "fqdn")),
	}
	serverID, err := opsOptionalUUID(args, "server_id")
	if err != nil {
		return nil, err
	}
	if serverID != nil {
		if _, err := b.api.Store.GetServer(ctx, b.teamID, *serverID); err != nil {
			return nil, err
		}
		svc.ServerID = serverID
	}
	destID, err := opsOptionalUUID(args, "destination_id")
	if err != nil {
		return nil, err
	}
	if destID != nil {
		if _, err := b.api.Store.GetDestination(ctx, b.teamID, *destID); err != nil {
			return nil, err
		}
		svc.DestinationID = destID
	}
	if svc.FQDN != "" && !isValidHostnameList(svc.FQDN) {
		return nil, fmt.Errorf("invalid fqdn — use hostnames like example.com")
	}
	svc.FQDN = proxy.NormalizeDomains(svc.FQDN)
	opts := services.PrepareOpts{BaseURL: "http://127.0.0.1", InternalNetwork: environmentNetworkName(envID)}
	if svc.DestinationID != nil {
		if dest, err := b.api.Store.GetDestination(ctx, b.teamID, *svc.DestinationID); err == nil {
			opts.Network = dest.Network
		}
	}
	if srv, err := b.api.resolveServerForDomain(ctx, b.teamID, svc.ServerID, svc.DestinationID); err == nil {
		opts.ProxyType = srv.ProxyType
		svc.ID = uuid.New()
		if svc.FQDN == "" {
			svc.FQDN = proxy.NormalizeDomains(generateResourceFQDN(svc.Name, svc.ID, srv))
		}
		if svc.FQDN != "" {
			opts.BaseURL = proxy.AutoPublicURL(svc.FQDN)
			opts.FQDN = svc.FQDN
			opts.RouterName = svc.Name + "-" + svc.ID.String()[:8]
			opts.ServiceID = svc.ID.String()
		}
	} else if svc.FQDN != "" {
		opts.BaseURL = proxy.AutoPublicURL(svc.FQDN)
		opts.FQDN = svc.FQDN
	}
	prepared, fullEnv, err := services.PrepareCompose(tpl.Compose, opts)
	if err != nil {
		return nil, fmt.Errorf("invalid compose: %v", err)
	}
	svc.DockerCompose = prepared
	created, err := b.api.Store.CreateService(ctx, svc)
	if err != nil {
		return nil, err
	}
	if err := b.api.claimDomainsErr(ctx, b.teamID, "service", created.ID, created.FQDN); err != nil {
		_ = b.api.Store.DeleteService(ctx, b.teamID, created.ID)
		return nil, err
	}
	b.api.syncServiceCoolifyEnv(ctx, b.teamID, created.ID, tpl.Compose, prepared, fullEnv)
	b.api.syncResourceComposeEnvRefs(ctx, b.teamID, "service", created.ID, tpl.Compose)
	view := opsSvcView(created)
	view["template"] = tpl.Type
	deploy := true
	if _, ok := args["deploy"]; ok {
		deploy = argBool(args, "deploy")
	}
	if deploy {
		dep, err := b.DeployService(ctx, created.ID.String())
		if err != nil {
			view["deploy_error"] = redact.Secrets(err.Error())
			view["note"] = "service created but deployment was not queued; set server_id/destination_id and call start_service"
		} else {
			view["deployment"] = dep
		}
	}
	return view, nil
}

func opsServiceLogs(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	id, err := argUUID(args, "id")
	if err != nil {
		return nil, err
	}
	svc, err := b.api.Store.GetService(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	if err := b.api.allowResource(ctx, b.teamID, b.userID, "service", svc.ID, false, false); err != nil {
		return nil, err
	}
	serverID, _, err := b.api.resolveServiceTarget(ctx, b.teamID, svc)
	if err != nil {
		return map[string]any{"id": svc.ID, "logs": []string{}, "note": redact.Secrets(err.Error())}, nil
	}
	client, err := opsDialServer(ctx, b, serverID)
	if err != nil {
		return nil, err
	}
	compose := svc.DockerCompose
	if compose == "" {
		compose = svc.DockerComposeRaw
	}
	names := listServiceContainerNames(client, svc.ID, compose)
	container := strings.TrimSpace(argStr(args, "container"))
	if container != "" && !containsName(names, container) {
		container = serviceContainerName(svc.ID, container)
	}
	if container == "" && len(names) > 0 {
		container = names[0]
	}
	if container == "" || !containsName(names, container) || reservedContainer(container) || !terminal.ValidContainerName(container) {
		return nil, fmt.Errorf("container is not part of this service (containers: %s)", strings.Join(names, ", "))
	}
	lines, err := opsDockerLogs(ctx, client, container, opsTail(args))
	if err != nil {
		return map[string]any{"id": svc.ID, "container": container, "logs": []string{}, "note": redact.Secrets(err.Error())}, nil
	}
	return map[string]any{"id": svc.ID, "container": container, "containers": names, "logs": lines}, nil
}

// ---- backups --------------------------------------------------------------

func opsBackupView(x *store.BackupExecution) map[string]any {
	return map[string]any{
		"id": x.ID, "resource_type": x.ResourceType, "resource_id": x.ResourceID,
		"scheduled_backup_id": x.ScheduledBackupID, "status": x.Status,
		"size_bytes": x.SizeBytes, "filename": x.Filename,
		"s3_uploaded": x.S3Uploaded, "error_message": redact.Secrets(x.ErrorMessage),
		"started_at": x.StartedAt, "finished_at": x.FinishedAt,
	}
}

func opsBackupResourceType(args map[string]any) (string, error) {
	kind := strings.ToLower(strings.TrimSpace(argStr(args, "resource_type")))
	switch kind {
	case "database", "service", "application":
		return kind, nil
	case "app":
		return "application", nil
	default:
		return "", fmt.Errorf("resource_type must be database, service or application")
	}
}

// opsCheckBackupResource verifies the resource exists on this team.
func opsCheckBackupResource(ctx context.Context, b *mcpBackend, kind string, id uuid.UUID) error {
	var err error
	switch kind {
	case "database":
		_, err = b.api.Store.GetDatabase(ctx, b.teamID, id)
	case "service":
		_, err = b.api.Store.GetService(ctx, b.teamID, id)
	case "application":
		_, err = b.api.Store.GetApplication(ctx, b.teamID, id)
	default:
		err = fmt.Errorf("unsupported resource_type %q", kind)
	}
	return err
}

func opsListBackups(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	limit := mcpPage(args)
	resID, err := opsOptionalUUID(args, "resource_id")
	if err != nil {
		return nil, err
	}
	var list []store.BackupExecution
	if resID != nil {
		kind, err := opsBackupResourceType(args)
		if err != nil {
			return nil, err
		}
		if err := opsCheckBackupResource(ctx, b, kind, *resID); err != nil {
			return nil, err
		}
		if err := b.api.allowResource(ctx, b.teamID, b.userID, kind, *resID, false, false); err != nil {
			return nil, err
		}
		list, err = b.api.Store.ListBackupExecutions(ctx, b.teamID, kind, *resID)
		if err != nil {
			return nil, err
		}
	} else {
		// Team-wide listing: no store helper exists, so query the same
		// columns ListBackupExecutions uses, team-scoped and capped.
		rows, err := b.api.Store.Pool.Query(ctx, `
			SELECT id, team_id, scheduled_backup_id, resource_type, resource_id, status, size_bytes, filename, s3_uploaded, s3_key, error_message, started_at, finished_at
			FROM backup_executions WHERE team_id=$1 ORDER BY started_at DESC LIMIT $2`, b.teamID, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var x store.BackupExecution
			if err := rows.Scan(&x.ID, &x.TeamID, &x.ScheduledBackupID, &x.ResourceType, &x.ResourceID, &x.Status, &x.SizeBytes, &x.Filename, &x.S3Uploaded, &x.S3Key, &x.ErrorMessage, &x.StartedAt, &x.FinishedAt); err != nil {
				return nil, err
			}
			list = append(list, x)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	out := make([]map[string]any, 0, len(list))
	for i := range list {
		if resID == nil {
			// Hide executions for resources outside the caller's ACL
			// (instance backups have no project and stay hidden here).
			if err := b.api.allowResource(ctx, b.teamID, b.userID, list[i].ResourceType, list[i].ResourceID, false, false); err != nil {
				continue
			}
		}
		if len(out) >= limit {
			break
		}
		out = append(out, opsBackupView(&list[i]))
	}
	return map[string]any{"backups": out, "count": len(out)}, nil
}

// opsCreateBackup mirrors the per-resource manual backup handlers
// (database dump / service volume tar / application volume tar).
func opsCreateBackup(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	kind, err := opsBackupResourceType(args)
	if err != nil {
		return nil, err
	}
	id, err := argUUID(args, "resource_id")
	if err != nil {
		return nil, err
	}
	if err := opsRequireManage(ctx, b, kind, id); err != nil {
		return nil, err
	}
	finish := func(exec *store.BackupExecution, size int64, client *ssh.Client, path string) (any, error) {
		if err := b.api.Store.FinishBackupExecution(ctx, exec.ID, "finished", size, ""); err != nil {
			return nil, err
		}
		// Manual backups replicate to the resource's scheduled S3
		// destinations, like the REST manual-backup handlers.
		if dests, derr := b.api.manualBackupDestinations(ctx, b.teamID, exec.ResourceType, exec.ResourceID, nil); derr == nil {
			b.api.replicateBackupToS3(ctx, client, b.teamID, exec.ID, path, backupObjectKey(exec.ResourceType, exec.ResourceID, exec.Filename), dests)
		}
		out, err := b.api.Store.GetBackupExecution(ctx, b.teamID, exec.ID)
		if err != nil {
			return nil, err
		}
		return opsBackupView(out), nil
	}
	fail := func(exec *store.BackupExecution, err error) (any, error) {
		// Redact before persisting: the stored message is shown in the
		// panel and may embed dump credentials/connection strings.
		_ = b.api.Store.FinishBackupExecution(ctx, exec.ID, "failed", 0, redact.Secrets(err.Error()))
		return nil, fmt.Errorf("%s", redact.Secrets(err.Error()))
	}
	switch kind {
	case "database":
		db, err := b.api.Store.GetDatabase(ctx, b.teamID, id)
		if err != nil {
			return nil, err
		}
		if !backup.DumpSupported(db.Engine) {
			return nil, fmt.Errorf("manual backup does not support engine %s", db.Engine)
		}
		client, password, err := opsDBSSH(ctx, b, db)
		if err != nil {
			return nil, err
		}
		filename := backup.DefaultFilename(db.Engine, id.String())
		path := backup.DumpPath(filename)
		exec, err := b.api.Store.CreateBackupExecution(ctx, b.teamID, "database", id, filename)
		if err != nil {
			return nil, err
		}
		if err := backup.DumpDatabase(client, db.Engine, database.ContainerName(id.String()), password, path); err != nil {
			return fail(exec, err)
		}
		size := backup.FileSize(client, path)
		_ = backup.EnforceRemoteRetention(client, db.Engine, id.String(), 14)
		return finish(exec, size, client, path)
	case "service":
		svc, err := b.api.Store.GetService(ctx, b.teamID, id)
		if err != nil {
			return nil, err
		}
		serverID, _, err := b.api.resolveServiceTarget(ctx, b.teamID, svc)
		if err != nil {
			return nil, err
		}
		client, err := opsDialServer(ctx, b, serverID)
		if err != nil {
			return nil, err
		}
		filename := backup.DefaultServiceBackupFilename(id.String())
		path := backup.ServiceVolumeArchivePath(id.String(), filename)
		exec, err := b.api.Store.CreateBackupExecution(ctx, b.teamID, "service", id, filename)
		if err != nil {
			return nil, err
		}
		if _, err := createServiceVolumeBackup(client, svc, path); err != nil {
			return fail(exec, err)
		}
		_ = backup.EnforceServiceBackupRetention(client, id.String(), 14)
		return finish(exec, backup.FileSize(client, path), client, path)
	default: // application
		app, err := b.api.Store.GetApplication(ctx, b.teamID, id)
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
		client, err := opsDialServer(ctx, b, dest.ServerID)
		if err != nil {
			return nil, err
		}
		if has, err := appHasBackupVolumes(client, app); err != nil {
			return nil, err
		} else if !has {
			return nil, errNoAppVolumes
		}
		filename := backup.DefaultAppBackupFilename(id.String())
		path := backup.AppVolumeArchivePath(id.String(), filename)
		exec, err := b.api.Store.CreateBackupExecution(ctx, b.teamID, "application", id, filename)
		if err != nil {
			return nil, err
		}
		if _, err := createAppVolumeBackup(client, app, path); err != nil {
			return fail(exec, err)
		}
		return finish(exec, backup.FileSize(client, path), client, path)
	}
}

// opsRestoreBackup mirrors the per-resource restore handlers. The execution
// (preferred) determines the resource; filename-only needs resource_type/id.
func opsRestoreBackup(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	filename := strings.TrimSpace(argStr(args, "filename"))
	var kind string
	var id uuid.UUID
	if execID, err := opsOptionalUUID(args, "execution_id"); err != nil {
		return nil, err
	} else if execID != nil {
		ex, err := b.api.Store.GetBackupExecution(ctx, b.teamID, *execID)
		if err != nil {
			return nil, err
		}
		if ex.Status != "finished" {
			return nil, fmt.Errorf("only finished backups can be restored")
		}
		kind, id, filename = ex.ResourceType, ex.ResourceID, ex.Filename
	} else {
		var err error
		kind, err = opsBackupResourceType(args)
		if err != nil {
			return nil, err
		}
		id, err = argUUID(args, "resource_id")
		if err != nil {
			return nil, err
		}
	}
	if !safeBackupFilename(filename) {
		return nil, fmt.Errorf("execution_id or a safe filename is required")
	}
	if _, hasExec := args["execution_id"]; !hasExec || argStr(args, "execution_id") == "" {
		// Filename-only restore must name a finished execution OF THIS
		// resource. Database dumps share one directory, so an unbound
		// filename could restore another resource's (or team's, via a
		// guessed name on a shared server) dump over this one.
		execs, err := b.api.Store.ListBackupExecutions(ctx, b.teamID, kind, id)
		if err != nil {
			return nil, err
		}
		found := false
		for _, ex := range execs {
			if ex.Filename == filename && ex.Status == "finished" {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("no finished backup with that filename for this resource; use execution_id from list_backups")
		}
	}
	if err := opsRequireManage(ctx, b, kind, id); err != nil {
		return nil, err
	}
	switch kind {
	case "database":
		db, err := b.api.Store.GetDatabase(ctx, b.teamID, id)
		if err != nil {
			return nil, err
		}
		if !backup.RestoreSupported(db.Engine) {
			return nil, fmt.Errorf("restore does not support engine %s", db.Engine)
		}
		client, password, err := opsDBSSH(ctx, b, db)
		if err != nil {
			return nil, err
		}
		if err := backup.RestoreDatabase(client, db.Engine, database.ContainerName(id.String()), password, backup.DumpPath(filename)); err != nil {
			return nil, fmt.Errorf("%s", redact.Secrets(err.Error()))
		}
	case "service":
		svc, err := b.api.Store.GetService(ctx, b.teamID, id)
		if err != nil {
			return nil, err
		}
		serverID, _, err := b.api.resolveServiceTarget(ctx, b.teamID, svc)
		if err != nil {
			return nil, err
		}
		client, err := opsDialServer(ctx, b, serverID)
		if err != nil {
			return nil, err
		}
		if _, err := b.api.restoreServiceVolumeArchive(ctx, client, svc, backup.ServiceVolumeArchivePath(id.String(), filename), argStr(args, "target_volume")); err != nil {
			return nil, fmt.Errorf("%s", redact.Secrets(err.Error()))
		}
	case "application":
		app, err := b.api.Store.GetApplication(ctx, b.teamID, id)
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
		client, err := opsDialServer(ctx, b, dest.ServerID)
		if err != nil {
			return nil, err
		}
		if _, err := b.api.restoreAppVolumeArchive(ctx, client, app, backup.AppVolumeArchivePath(id.String(), filename), argStr(args, "target_volume")); err != nil {
			return nil, fmt.Errorf("%s", redact.Secrets(err.Error()))
		}
	default:
		return nil, fmt.Errorf("unsupported resource_type %q", kind)
	}
	return map[string]any{"status": "restored", "resource_type": kind, "resource_id": id, "filename": filename}, nil
}

// opsDeleteBackup removes a backup execution record (S3 replica rows cascade)
// and best-effort deletes the remote file. There is no HTTP equivalent;
// S3 objects themselves are not deleted (noted in the result).
func opsDeleteBackup(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	execID, err := argUUID(args, "execution_id")
	if err != nil {
		// Accept "id" as an alias.
		if execID, err = argUUID(args, "id"); err != nil {
			return nil, fmt.Errorf("execution_id is required")
		}
	}
	ex, err := b.api.Store.GetBackupExecution(ctx, b.teamID, execID)
	if err != nil {
		return nil, err
	}
	switch ex.ResourceType {
	case "database", "service", "application":
	default:
		return nil, fmt.Errorf("backups of type %q cannot be deleted via MCP", ex.ResourceType)
	}
	if err := opsRequireManage(ctx, b, ex.ResourceType, ex.ResourceID); err != nil {
		return nil, err
	}
	remoteDeleted := false
	if safeBackupFilename(ex.Filename) {
		var client *ssh.Client
		var path string
		switch ex.ResourceType {
		case "database":
			if db, err := b.api.Store.GetDatabase(ctx, b.teamID, ex.ResourceID); err == nil {
				client, _, _ = opsDBSSH(ctx, b, db)
				path = backup.DumpPath(ex.Filename)
			}
		case "service":
			if svc, err := b.api.Store.GetService(ctx, b.teamID, ex.ResourceID); err == nil {
				if serverID, _, err := b.api.resolveServiceTarget(ctx, b.teamID, svc); err == nil {
					client, _ = opsDialServer(ctx, b, serverID)
					path = backup.ServiceVolumeArchivePath(ex.ResourceID.String(), ex.Filename)
				}
			}
		case "application":
			if app, err := b.api.Store.GetApplication(ctx, b.teamID, ex.ResourceID); err == nil && app.DestinationID != nil {
				if dest, err := b.api.Store.GetDestination(ctx, b.teamID, *app.DestinationID); err == nil {
					client, _ = opsDialServer(ctx, b, dest.ServerID)
					path = backup.AppVolumeArchivePath(ex.ResourceID.String(), ex.Filename)
				}
			}
		}
		if client != nil && path != "" {
			if _, _, err := sshx.RunArgsContext(ctx, client, "rm", "-f", path); err == nil {
				remoteDeleted = true
			}
		}
	}
	tag, err := b.api.Store.Pool.Exec(ctx, `DELETE FROM backup_executions WHERE id=$1 AND team_id=$2`, execID, b.teamID)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, store.ErrNotFound
	}
	return map[string]any{
		"status": "deleted", "execution_id": execID, "remote_file_deleted": remoteDeleted,
		"note": "backup record removed; any S3 copies are not deleted by this tool",
	}, nil
}

func opsListBackupDestinations(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	list, err := b.api.Store.ListS3Storages(ctx, b.teamID)
	if err != nil {
		return nil, err
	}
	limit := mcpPage(args)
	out := make([]map[string]any, 0, len(list))
	for _, st := range list {
		if len(out) >= limit {
			break
		}
		// S3Storage carries no keys; endpoint is still redacted defensively.
		out = append(out, map[string]any{
			"id": st.ID, "name": st.Name, "endpoint": redact.Secrets(st.Endpoint),
			"bucket": st.Bucket, "region": st.Region, "path_style": st.PathStyle,
			"created_at": st.CreatedAt,
		})
	}
	return map[string]any{"destinations": out, "count": len(out)}, nil
}

func opsListBackupSchedules(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	list, err := b.api.Store.ListScheduledBackups(ctx, b.teamID)
	if err != nil {
		return nil, err
	}
	limit := mcpPage(args)
	out := make([]map[string]any, 0, len(list))
	for _, s := range list {
		if err := b.api.allowResource(ctx, b.teamID, b.userID, s.ResourceType, s.ResourceID, false, false); err != nil {
			continue
		}
		if len(out) >= limit {
			break
		}
		out = append(out, map[string]any{
			"id": s.ID, "resource_type": s.ResourceType, "resource_id": s.ResourceID,
			"s3_storage_ids": s.S3StorageIDs, "volume_id": s.VolumeID,
			"frequency": s.Frequency, "enabled": s.Enabled, "retention": s.Retention,
			"created_at": s.CreatedAt,
		})
	}
	return map[string]any{"backup_schedules": out, "count": len(out)}, nil
}

// ---- deployments ----------------------------------------------------------

func opsDeploymentView(d *store.Deployment) map[string]any {
	return map[string]any{
		"id": d.ID, "application_id": d.ApplicationID, "service_id": d.ServiceID,
		"server_id": d.ServerID, "status": d.Status, "commit_sha": d.CommitSHA,
		"commit_message": redact.Secrets(d.CommitMessage), "pull_request_id": d.PullRequestID,
		"current_stage": d.CurrentStage, "error_message": redact.Secrets(d.ErrorMessage),
		"started_at": d.StartedAt, "finished_at": d.FinishedAt, "created_at": d.CreatedAt,
	}
}

func opsListDeployments(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	limit := mcpPage(args)
	status := strings.ToLower(strings.TrimSpace(argStr(args, "status")))
	appID, err := opsOptionalUUID(args, "application_id")
	if err != nil {
		return nil, err
	}
	svcID, err := opsOptionalUUID(args, "service_id")
	if err != nil {
		return nil, err
	}
	var list []store.Deployment
	switch {
	case appID != nil:
		if err := b.api.allowResource(ctx, b.teamID, b.userID, "application", *appID, false, false); err != nil {
			return nil, err
		}
		list, err = b.api.Store.ListDeployments(ctx, b.teamID, *appID, limit)
	case svcID != nil:
		if err := b.api.allowResource(ctx, b.teamID, b.userID, "service", *svcID, false, false); err != nil {
			return nil, err
		}
		list, err = b.api.Store.ListServiceDeployments(ctx, b.teamID, *svcID, limit)
	default:
		// Team-wide: no store helper; same list columns, team-scoped.
		rows, qerr := b.api.Store.Pool.Query(ctx, `
			SELECT id, team_id, application_id, service_id, server_id, status, commit_sha, commit_message, pull_request_id, current_stage, error_message, started_at, finished_at, created_at
			FROM deployments WHERE team_id=$1 AND ($2='' OR status=$2)
			ORDER BY created_at DESC LIMIT $3`, b.teamID, status, limit)
		if qerr != nil {
			return nil, qerr
		}
		defer rows.Close()
		for rows.Next() {
			var d store.Deployment
			if err := rows.Scan(&d.ID, &d.TeamID, &d.ApplicationID, &d.ServiceID, &d.ServerID, &d.Status, &d.CommitSHA, &d.CommitMessage, &d.PullRequestID, &d.CurrentStage, &d.ErrorMessage, &d.StartedAt, &d.FinishedAt, &d.CreatedAt); err != nil {
				return nil, err
			}
			list = append(list, d)
		}
		err = rows.Err()
	}
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(list))
	for i := range list {
		if status != "" && list[i].Status != status {
			continue
		}
		if appID == nil && svcID == nil {
			if err := b.api.allowResource(ctx, b.teamID, b.userID, "deployment", list[i].ID, false, false); err != nil {
				continue
			}
		}
		if len(out) >= limit {
			break
		}
		out = append(out, opsDeploymentView(&list[i]))
	}
	return map[string]any{"deployments": out, "count": len(out)}, nil
}

func opsGetDeployment(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	id, err := argUUID(args, "id")
	if err != nil {
		return nil, err
	}
	dep, err := b.api.Store.GetDeployment(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	if err := b.api.allowResource(ctx, b.teamID, b.userID, "deployment", dep.ID, false, false); err != nil {
		return nil, err
	}
	view := opsDeploymentView(dep)
	// Build logs routinely echo env values; redact this resource's own
	// env values (fetched only for redaction) like application_logs.
	var secretValues []string
	if dep.ApplicationID != nil {
		if vars, err := b.api.Store.ListEnvVars(ctx, b.teamID, "application", *dep.ApplicationID, true); err == nil {
			for _, v := range vars {
				secretValues = append(secretValues, v.Value)
			}
		}
	}
	var entries []map[string]any
	if len(dep.Logs) > 0 {
		_ = json.Unmarshal(dep.Logs, &entries)
	}
	tail := opsTail(args)
	if len(entries) > tail {
		entries = entries[len(entries)-tail:]
	}
	logs := make([]map[string]any, 0, len(entries))
	total := 0
	for _, e := range entries {
		line, _ := e["line"].(string)
		stage, _ := e["stage"].(string)
		line = mcpAppsRedactLog(line, secretValues)
		if len(line) > 2000 {
			line = line[:2000] + "…"
		}
		total += len(line)
		if total > 64<<10 {
			logs = append(logs, map[string]any{"stage": "mcp", "line": "… (logs truncated)"})
			break
		}
		logs = append(logs, map[string]any{"stage": stage, "line": line})
	}
	view["logs"] = logs
	return view, nil
}

func opsCancelDeployment(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	id, err := argUUID(args, "id")
	if err != nil {
		return nil, err
	}
	if _, err := b.api.Store.GetDeployment(ctx, b.teamID, id); err != nil {
		return nil, err
	}
	// HTTP cancel is a deploy-grant action (see requireResourceAccess).
	if err := b.api.allowResourceAction(ctx, b.teamID, b.userID, "deployment", id, store.ActionDeploy); err != nil {
		return nil, err
	}
	if err := b.api.Store.CancelDeployment(ctx, b.teamID, id); err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "status": "cancelled"}, nil
}

// ---- scheduled tasks ------------------------------------------------------

func opsTaskView(t *store.ScheduledTask) map[string]any {
	return map[string]any{
		"id": t.ID, "resource_type": t.ResourceType, "resource_id": t.ResourceID,
		"name": t.Name, "command": redact.Secrets(t.Command), "frequency": t.Frequency,
		"container_name": t.Container, "enabled": t.Enabled,
		"created_at": t.CreatedAt, "updated_at": t.UpdatedAt,
	}
}

func opsListScheduledTasks(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	resID, err := opsOptionalUUID(args, "resource_id")
	if err != nil {
		return nil, err
	}
	kind := strings.ToLower(strings.TrimSpace(argStr(args, "resource_type")))
	switch kind {
	case "", "application", "database", "service":
	default:
		return nil, fmt.Errorf("unsupported resource_type %q", kind)
	}
	if resID != nil {
		if kind == "" {
			kind = "application"
		}
		if err := b.api.allowResource(ctx, b.teamID, b.userID, kind, *resID, false, false); err != nil {
			return nil, err
		}
	}
	list, err := b.api.Store.ListScheduledTasks(ctx, b.teamID, kind, resID)
	if err != nil {
		return nil, err
	}
	limit := mcpPage(args)
	out := make([]map[string]any, 0, len(list))
	for i := range list {
		if resID == nil {
			if err := b.api.allowResource(ctx, b.teamID, b.userID, list[i].ResourceType, list[i].ResourceID, false, false); err != nil {
				continue
			}
		}
		if len(out) >= limit {
			break
		}
		out = append(out, opsTaskView(&list[i]))
	}
	return map[string]any{"scheduled_tasks": out, "count": len(out)}, nil
}

func opsCreateScheduledTask(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	// A cron command executes inside the container on schedule, so
	// creating one is code execution: require deploy as well as write.
	if !b.hasScope(scopeDeploy) {
		return nil, fmt.Errorf("insufficient scope: create_scheduled_task requires the write and deploy scopes")
	}
	kind := strings.ToLower(strings.TrimSpace(argStr(args, "resource_type")))
	if kind == "" {
		kind = "application"
	}
	rid, err := argUUID(args, "resource_id")
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(argStr(args, "name"))
	command := argStr(args, "command")
	frequency := strings.TrimSpace(argStr(args, "frequency"))
	container := strings.TrimSpace(argStr(args, "container_name"))
	if name == "" || command == "" || frequency == "" {
		return nil, fmt.Errorf("resource_id, name, command and frequency are required")
	}
	if len(name) > 255 || len(command) > 8192 || len(frequency) > 128 {
		return nil, fmt.Errorf("name, command or frequency too large")
	}
	switch kind {
	case "application", "database", "service":
	default:
		return nil, fmt.Errorf("unsupported resource_type %q", kind)
	}
	if err := opsCheckBackupResource(ctx, b, kind, rid); err != nil {
		return nil, err
	}
	if container != "" && !terminal.ValidContainerName(container) {
		return nil, fmt.Errorf("invalid container_name")
	}
	if len(strings.Fields(frequency)) != 5 {
		return nil, fmt.Errorf("frequency must be a 5-field cron expression (e.g. \"0 3 * * *\" for daily 03:00; \"daily\" is not accepted)")
	}
	if err := opsRequireManage(ctx, b, kind, rid); err != nil {
		return nil, err
	}
	task, err := b.api.Store.CreateScheduledTask(ctx, b.teamID, kind, rid, name, command, frequency, container)
	if err != nil {
		return nil, err
	}
	return opsTaskView(task), nil
}

func opsDeleteScheduledTask(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	id, err := argUUID(args, "id")
	if err != nil {
		return nil, err
	}
	task, err := b.api.Store.GetScheduledTask(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	if err := opsRequireManage(ctx, b, task.ResourceType, task.ResourceID); err != nil {
		return nil, err
	}
	if err := b.api.Store.DeleteScheduledTask(ctx, b.teamID, id); err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "status": "deleted"}, nil
}

func opsRunScheduledTask(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	id, err := argUUID(args, "id")
	if err != nil {
		return nil, err
	}
	task, err := b.api.Store.GetScheduledTask(ctx, b.teamID, id)
	if err != nil {
		return nil, err
	}
	if err := opsRequireManage(ctx, b, task.ResourceType, task.ResourceID); err != nil {
		return nil, err
	}
	execID, err := b.api.Store.CreateTaskExecution(ctx, b.teamID, task.ID)
	if err != nil {
		return nil, err
	}
	if b.api.TaskRunner == nil {
		_ = b.api.Store.FinishTaskExecution(ctx, execID, "failed", "scheduler not configured")
		return nil, fmt.Errorf("scheduler not configured")
	}
	row := store.ScheduledTaskRow{
		ID: task.ID, TeamID: task.TeamID, ResourceType: task.ResourceType,
		ResourceID: task.ResourceID, Name: task.Name, Command: task.Command,
		Frequency: task.Frequency, Container: task.Container, Enabled: task.Enabled,
	}
	go b.api.TaskRunner.ExecuteTaskNow(context.Background(), row, execID)
	return map[string]any{"id": id, "execution_id": execID, "status": "running"}, nil
}

// ---- notifications --------------------------------------------------------

// opsMaskNotificationConfig redacts secrets (existing helper) and masks
// destination-identifying values (recipients, chat ids, usernames, URLs).
func opsMaskNotificationConfig(channel, cfgJSON string) map[string]any {
	var m map[string]any
	if err := json.Unmarshal([]byte(redactNotificationConfig(channel, cfgJSON)), &m); err != nil {
		return map[string]any{}
	}
	var mask func(m map[string]any)
	mask = func(m map[string]any) {
		for k, v := range m {
			switch val := v.(type) {
			case map[string]any:
				mask(val)
				continue
			case []any:
				for i, item := range val {
					if sub, ok := item.(map[string]any); ok {
						mask(sub)
						val[i] = sub
					}
				}
				continue
			}
			s, ok := v.(string)
			if !ok || s == "" {
				continue
			}
			lk := strings.ToLower(k)
			switch {
			case strings.Contains(lk, "password"), strings.Contains(lk, "token"),
				strings.Contains(lk, "secret"), strings.Contains(lk, "api_key"),
				strings.Contains(lk, "user_key"), strings.Contains(lk, "webhook"),
				strings.Contains(lk, "credential"), strings.Contains(lk, "auth"),
				lk == "url", lk == "server_url", lk == "recipients", lk == "chat_id", lk == "channel_id",
				lk == "guild_id", lk == "phone", lk == "device", lk == "topic",
				lk == "from", lk == "to", lk == "host", lk == "smtp_host",
				strings.Contains(lk, "username"), strings.Contains(lk, "from_address"):
				m[k] = mcpMask(s)
			}
		}
	}
	mask(m)
	if _, ok := m["headers"]; ok {
		m["headers"] = map[string]any{}
	}
	if _, ok := m["thread_ids"]; ok {
		m["thread_ids"] = map[string]any{}
	}
	return m
}

func opsListNotifications(ctx context.Context, b *mcpBackend, _ map[string]any) (any, error) {
	// Same gate as the HTTP API: configs hold destinations/identities.
	if err := opsRequireTeamAdmin(ctx, b); err != nil {
		return nil, err
	}
	existing, err := b.api.Store.ListNotificationSettings(ctx, b.teamID)
	if err != nil {
		return nil, err
	}
	byCh := map[string]store.NotificationSetting{}
	for _, n := range existing {
		byCh[n.Channel] = n
	}
	out := make([]map[string]any, 0, len(notificationChannels))
	for _, ch := range notificationChannels {
		row := map[string]any{
			"channel": ch, "enabled": false, "events": notify.DefaultEvents(),
			"config": opsMaskNotificationConfig(ch, defaultNotificationConfig(ch)),
		}
		if n, ok := byCh[ch]; ok {
			cfg := defaultNotificationConfig(ch)
			if n.ConfigEnc != "" {
				if plain, err := b.api.Store.Box.DecryptString(n.ConfigEnc); err == nil && plain != "" {
					cfg = plain
				}
			}
			row["id"] = n.ID
			row["enabled"] = n.Enabled
			row["events"] = notify.NormalizeEvents(n.Events)
			row["config"] = opsMaskNotificationConfig(ch, cfg)
		}
		out = append(out, row)
	}
	return map[string]any{"notifications": out, "count": len(out)}, nil
}

func opsTestNotification(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	if err := opsRequireTeamAdmin(ctx, b); err != nil {
		return nil, err
	}
	channel := strings.ToLower(strings.TrimSpace(argStr(args, "channel")))
	if !validNotificationChannel(channel) {
		return nil, fmt.Errorf("channel must be one of %s", strings.Join(notificationChannels, ", "))
	}
	// Same per-team+channel cap as the HTTP test endpoint.
	if ok, _ := b.api.requestLimiter().allow("notify-test:"+b.teamID.String()+":"+channel, 10, time.Minute); !ok {
		return nil, fmt.Errorf("test notification rate limit reached; try again in a minute")
	}
	n, err := b.api.Store.GetNotificationSetting(ctx, b.teamID, channel)
	if err != nil {
		return nil, fmt.Errorf("save and enable this channel before sending a test")
	}
	if !n.Enabled {
		return nil, fmt.Errorf("channel is disabled")
	}
	cfgJSON, err := b.api.Store.Box.DecryptString(n.ConfigEnc)
	if err != nil || cfgJSON == "" {
		cfgJSON = "{}"
	}
	if channel == "email" {
		if email := strings.TrimSpace(argStr(args, "email")); email != "" {
			// Single bare address only: the override must not turn the
			// panel's SMTP identity into a multi-recipient mail relay.
			addr, err := mail.ParseAddress(email)
			if err != nil || addr.Address != email || len(email) > 254 {
				return nil, fmt.Errorf("email must be a single valid address")
			}
			var cfg notify.EmailConfig
			_ = json.Unmarshal([]byte(cfgJSON), &cfg)
			cfg.Recipients = email
			raw, _ := json.Marshal(cfg)
			cfgJSON = string(raw)
		}
	}
	ev := notify.Event{
		Type: "test", Title: "Test Notification",
		Message:  "If you are seeing this, it means that your " + channel + " settings are correct.",
		Critical: true,
	}
	disp := &notify.Dispatcher{Store: b.api.Store}
	if err := disp.SendChannel(ctx, b.teamID, channel, cfgJSON, ev); err != nil {
		return nil, fmt.Errorf("%s", redact.Secrets(err.Error()))
	}
	return map[string]any{"channel": channel, "status": "sent"}, nil
}

// ---- teams / identity -----------------------------------------------------

func opsCurrentTeam(ctx context.Context, b *mcpBackend) (map[string]any, error) {
	role, _ := opsRole(ctx, b)
	if b.userID != uuid.Nil {
		teams, err := b.api.Store.ListTeamsForUser(ctx, b.userID)
		if err != nil {
			return nil, err
		}
		for _, t := range teams {
			if t.ID == b.teamID {
				return map[string]any{
					"id": t.ID, "name": t.Name, "description": t.Description,
					"personal": t.Personal, "role": t.Role, "created_at": t.CreatedAt,
				}, nil
			}
		}
		return nil, store.ErrNotFound
	}
	return map[string]any{"id": b.teamID, "role": role}, nil
}

func opsListTeamMembers(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	role, err := opsRole(ctx, b)
	if err != nil {
		return nil, err
	}
	admin := role == "owner" || role == "admin"
	list, err := b.api.Store.ListTeamMembers(ctx, b.teamID)
	if err != nil {
		return nil, err
	}
	limit := mcpPage(args)
	out := make([]map[string]any, 0, len(list))
	for _, m := range list {
		if len(out) >= limit {
			break
		}
		row := map[string]any{
			"user_id": m.UserID, "name": m.Name, "role": m.Role, "created_at": m.CreatedAt,
		}
		if admin {
			row["email"] = m.Email
			row["access_scope"] = m.AccessScope
		}
		out = append(out, row)
	}
	return map[string]any{"members": out, "count": len(out)}, nil
}

func opsWhoami(ctx context.Context, b *mcpBackend, _ map[string]any) (any, error) {
	out := map[string]any{
		"team_id": b.teamID, "user_id": b.userID,
		"scopes": b.scopes, "token_id": b.tokenID,
		"instance_admin": b.instanceAdmin,
	}
	if role, err := opsRole(ctx, b); err == nil {
		out["role"] = role
	}
	if b.userID != uuid.Nil {
		if user, err := b.api.Store.GetUserByID(ctx, b.userID); err == nil {
			out["user"] = map[string]any{
				"id": user.ID, "name": user.Name, "email": user.Email,
				"email_verified": user.EmailVerified, "is_instance_admin": user.IsInstanceAdmin,
			}
		}
	}
	if team, err := opsCurrentTeam(ctx, b); err == nil {
		out["team"] = team
	}
	return out, nil
}

// ---- audit ----------------------------------------------------------------

func opsListAuditLogs(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	// Same gate as the HTTP API: team admin/owner only.
	if err := opsRequireTeamAdmin(ctx, b); err != nil {
		return nil, err
	}
	page, err := b.api.Store.QueryAuditLogs(ctx, store.AuditQuery{
		TeamID:       b.teamID,
		Action:       strings.TrimSpace(argStr(args, "action")),
		Category:     strings.TrimSpace(argStr(args, "category")),
		ResourceType: strings.TrimSpace(argStr(args, "resource_type")),
		Query:        strings.TrimSpace(argStr(args, "q")),
		Limit:        mcpPage(args),
		Offset:       min(max(argInt(args, "offset", 0), 0), 100000),
		// Unscoped auth rows are never widened into a team (store enforces).
		IncludeUnscopedAuth: false,
	})
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(page.Logs))
	for _, l := range page.Logs {
		out = append(out, map[string]any{
			"id": l.ID, "user_id": l.UserID, "actor_email": l.ActorEmail,
			"method": l.Method, "path": redact.Secrets(l.Path), "action": l.Action,
			"category": l.Category, "summary": redact.Secrets(l.Summary),
			"resource_type": l.ResourceType, "resource_id": l.ResourceID,
			"status_code": l.StatusCode, "created_at": l.CreatedAt,
		})
	}
	return map[string]any{
		"audit_logs": out, "count": len(out), "total": page.Total,
		"limit": page.Limit, "offset": page.Offset,
	}, nil
}

// ---- instance / system ----------------------------------------------------

func opsSettingsView(st *store.InstanceSettings) map[string]any {
	// SMTP password / Resend key are only ever exposed as *_set booleans by
	// the store; the SMTP username is masked here as well.
	return map[string]any{
		"public_url": st.PublicURL, "instance_name": st.InstanceName,
		"instance_timezone": st.InstanceTimezone, "public_ipv4": st.PublicIPv4,
		"public_ipv6": st.PublicIPv6, "is_registration_enabled": st.IsRegistrationEnabled,
		"do_not_track": st.DoNotTrack, "is_dns_validation_enabled": st.IsDNSValidationEnabled,
		"custom_dns_servers": st.CustomDNSServers, "is_api_enabled": st.IsAPIEnabled,
		"allowed_ips": st.AllowedIPs, "webhook_allowed_internal_hosts": st.WebhookAllowedInternalHosts,
		"webhook_allow_localhost": st.WebhookAllowLocalhost, "is_mcp_server_enabled": st.IsMCPServerEnabled,
		"disable_two_step_confirmation": st.DisableTwoStepConfirmation,
		"is_sponsorship_popup_enabled":  st.IsSponsorshipPopupEnabled,
		"update_channel":                st.UpdateChannel, "is_auto_update_enabled": st.IsAutoUpdateEnabled,
		"auto_update_frequency": st.AutoUpdateFrequency, "update_check_frequency": st.UpdateCheckFrequency,
		"docker_registry_url": st.DockerRegistryURL,
		"smtp_enabled":        st.SMTPEnabled, "smtp_from_name": st.SMTPFromName,
		"smtp_from_address": st.SMTPFromAddress, "smtp_host": st.SMTPHost,
		"smtp_port": st.SMTPPort, "smtp_encryption": st.SMTPEncryption,
		"smtp_username": mcpMask(st.SMTPUsername), "smtp_password_set": st.SMTPPasswordSet,
		"smtp_timeout": st.SMTPTimeout, "resend_enabled": st.ResendEnabled,
		"resend_api_key_set":  st.ResendAPIKeySet,
		"auto_update_last_at": st.AutoUpdateLastAt, "auto_update_last_status": st.AutoUpdateLastStatus,
		"auto_update_last_message": redact.Secrets(st.AutoUpdateLastMessage),
		"oidc_allow_register":      st.OIDCAllowRegister, "oidc_auto_join_root": st.OIDCAutoJoinRoot,
		"updated_at": st.UpdatedAt,
	}
}

func opsGetInstanceSettings(ctx context.Context, b *mcpBackend, _ map[string]any) (any, error) {
	if err := opsRequireInstanceAdmin(b); err != nil {
		return nil, err
	}
	st, err := b.api.Store.GetInstanceSettings(ctx)
	if err != nil {
		return nil, err
	}
	if st.PublicURL == "" && b.api.Cfg != nil {
		st.PublicURL = b.api.Cfg.PublicURL
	}
	return map[string]any{"settings": opsSettingsView(st)}, nil
}

// opsUpdateInstanceSettings only accepts a safe allowlist. Security-relevant
// fields (allowed IPs, webhook egress, API/MCP toggles, two-step
// confirmation, SMTP/Resend secrets, registry, OIDC) stay panel-only.
func opsUpdateInstanceSettings(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	if err := opsRequireInstanceAdmin(b); err != nil {
		return nil, err
	}
	var patch store.InstanceSettingsPatch
	strField := func(key string, dst **string) error {
		v, ok := args[key]
		if !ok {
			return nil
		}
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s must be a string", key)
		}
		*dst = &s
		return nil
	}
	boolField := func(key string, dst **bool) error {
		if _, ok := args[key]; !ok {
			return nil
		}
		v := argBool(args, key)
		*dst = &v
		return nil
	}
	allowed := map[string]bool{"confirm": true}
	for key, dst := range map[string]**string{
		"instance_name": &patch.InstanceName, "instance_timezone": &patch.InstanceTimezone,
		"public_url": &patch.PublicURL, "public_ipv4": &patch.PublicIPv4,
		"public_ipv6": &patch.PublicIPv6, "update_channel": &patch.UpdateChannel,
		"auto_update_frequency": &patch.AutoUpdateFrequency, "update_check_frequency": &patch.UpdateCheckFrequency,
	} {
		allowed[key] = true
		if err := strField(key, dst); err != nil {
			return nil, err
		}
	}
	for key, dst := range map[string]**bool{
		"is_registration_enabled": &patch.IsRegistrationEnabled, "do_not_track": &patch.DoNotTrack,
		"is_dns_validation_enabled":    &patch.IsDNSValidationEnabled,
		"is_sponsorship_popup_enabled": &patch.IsSponsorshipPopupEnabled,
		"is_auto_update_enabled":       &patch.IsAutoUpdateEnabled,
	} {
		allowed[key] = true
		if err := boolField(key, dst); err != nil {
			return nil, err
		}
	}
	for key := range args {
		if !allowed[key] {
			return nil, fmt.Errorf("field %q is not updatable via MCP (safe allowlist only; use the panel)", key)
		}
	}
	if err := opsValidateSettingsPatch(&patch); err != nil {
		return nil, err
	}
	prev, _ := b.api.Store.GetInstanceSettings(ctx)
	st, err := b.api.Store.UpdateInstanceSettings(ctx, patch)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"settings": opsSettingsView(st)}
	if patch.PublicURL != nil && (prev == nil || prev.PublicURL != st.PublicURL) {
		b.api.rememberCORSOrigin(st.PublicURL)
		if syncErr := b.api.syncPanelRoute(ctx, b.teamID, st.PublicURL); syncErr != nil {
			out["panel_route_warning"] = redact.Secrets(syncErr.Error())
		}
	}
	return out, nil
}

// opsValidateSettingsPatch validates allowlisted fields. public_url in
// particular feeds the CORS/MCP Origin allowlists and the panel route,
// so it must be a clean http(s) origin — no userinfo, query or fragment.
func opsValidateSettingsPatch(patch *store.InstanceSettingsPatch) error {
	if patch.PublicURL != nil && *patch.PublicURL != "" {
		u, err := url.Parse(strings.TrimSpace(*patch.PublicURL))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
			u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(*patch.PublicURL) > 512 {
			return fmt.Errorf("public_url must be an http(s) URL without credentials")
		}
	}
	if patch.InstanceName != nil && len(*patch.InstanceName) > 255 {
		return fmt.Errorf("instance_name too long")
	}
	if patch.InstanceTimezone != nil && *patch.InstanceTimezone != "" {
		if _, err := time.LoadLocation(*patch.InstanceTimezone); err != nil {
			return fmt.Errorf("instance_timezone must be an IANA timezone")
		}
	}
	if patch.PublicIPv4 != nil && *patch.PublicIPv4 != "" {
		if ip := net.ParseIP(*patch.PublicIPv4); ip == nil || ip.To4() == nil {
			return fmt.Errorf("public_ipv4 must be an IPv4 address")
		}
	}
	if patch.PublicIPv6 != nil && *patch.PublicIPv6 != "" {
		if ip := net.ParseIP(*patch.PublicIPv6); ip == nil || ip.To4() != nil {
			return fmt.Errorf("public_ipv6 must be an IPv6 address")
		}
	}
	if patch.UpdateChannel != nil {
		switch *patch.UpdateChannel {
		case "stable", "next", "nightly":
		default:
			return fmt.Errorf("update_channel must be stable, next or nightly")
		}
	}
	for _, f := range []*string{patch.AutoUpdateFrequency, patch.UpdateCheckFrequency} {
		if f != nil && (len(*f) > 128 || strings.ContainsAny(*f, "\r\n;|&$`")) {
			return fmt.Errorf("invalid update frequency")
		}
	}
	return nil
}

func opsSystemHealth(ctx context.Context, b *mcpBackend, _ map[string]any) (any, error) {
	code, body := handleHealthStatus(b.api, ctx)
	body["http_status"] = code
	body["mcp_enabled"] = b.api != nil && b.api.Store != nil && b.api.mcpEnabled(ctx)
	return body, nil
}

func opsUpdaterStatus(ctx context.Context, _ *mcpBackend, _ map[string]any) (any, error) {
	return map[string]any{"updater": scheduler.ProbeUpdater(ctx)}, nil
}

func opsUpdateNow(ctx context.Context, b *mcpBackend, _ map[string]any) (any, error) {
	if err := opsRequireInstanceAdmin(b); err != nil {
		return nil, err
	}
	image, err := scheduler.TriggerManualUpdate(ctx, b.api.Store)
	if errors.Is(err, scheduler.ErrUpdateBusy) {
		return nil, fmt.Errorf("an update is already in progress")
	}
	if err != nil {
		return nil, fmt.Errorf("%s", redact.Secrets(err.Error()))
	}
	return map[string]any{"status": "running", "image": image}, nil
}

func opsPanelHTTPSStatus(_ context.Context, b *mcpBackend, _ map[string]any) (any, error) {
	if b.api.PanelTLS == nil {
		return map[string]any{"enabled": false, "state": "disabled"}, nil
	}
	return b.api.PanelTLS.Status(), nil
}

func opsRenewPanelHTTPS(_ context.Context, b *mcpBackend, _ map[string]any) (any, error) {
	if err := opsRequireInstanceAdmin(b); err != nil {
		return nil, err
	}
	if b.api.PanelTLS == nil {
		return nil, fmt.Errorf("panel HTTPS is not configured")
	}
	go func() {
		if err := b.api.PanelTLS.Ensure(context.Background(), true); err != nil &&
			!errors.Is(err, paneltls.ErrBusy) && b.api.Logger != nil {
			b.api.Logger.Warn("panel HTTPS renew (mcp)", "err", err)
		}
	}()
	return b.api.PanelTLS.Status(), nil
}

// ---- tool registry --------------------------------------------------------

// mcpToolsOps returns the TOOLS-B tool set. Scopes: read/write/deploy/admin/
// destructive as assigned; Destructive=true tools require confirm (central).
func mcpToolsOps() []mcpTool {
	idProp := func(what string) map[string]any { return propStr(what + " ID (UUID).") }
	return []mcpTool{
		// Databases
		{Name: "list_databases", Group: "databases", Scope: scopeRead,
			Description: "List databases on this team (optionally one environment). Passwords are never returned.",
			InputSchema: opsSchema(map[string]any{
				"environment_id": propStr("Only databases in this environment (UUID)."), "limit": opsLimitProp(),
			}),
			Handler: opsListDatabases},
		{Name: "get_database", Group: "databases", Scope: scopeRead,
			Description: "Get one database with connection host/port/user/database; the password is masked/absent.",
			InputSchema: opsSchema(map[string]any{"id": idProp("Database")}, "id"),
			Handler:     opsGetDatabase},
		{Name: "create_database", Group: "databases", Scope: scopeWrite,
			Description: "Create a database (postgresql, mysql, mariadb, mongodb, redis, keydb, dragonfly, clickhouse, sqlite). A password is generated if omitted and is never returned; call start_database to deploy it.",
			InputSchema: opsSchema(map[string]any{
				"environment_id": idProp("Environment"), "name": propStr("Database name."),
				"engine":      propStr("Engine: postgresql|mysql|mariadb|mongodb|redis|keydb|dragonfly|clickhouse|sqlite."),
				"description": propStr("Optional description."), "image": propStr("Optional custom image."),
				"destination_id": propStr("Destination (UUID) to deploy on."),
				"is_public":      propBool("Publish on a public port."), "public_port": propInt("Public port (1024-65535)."),
				"password":         propStr("Optional password (>=8 chars); stored encrypted, never echoed."),
				"sqlite_databases": propStr("sqlite only: comma-separated database file names."),
			}, "environment_id", "name", "engine"),
			Handler: opsCreateDatabase},
		{Name: "start_database", Group: "databases", Scope: scopeDeploy,
			Description: "Start (deploy/recreate) a database container.",
			InputSchema: opsSchema(map[string]any{"id": idProp("Database")}, "id"),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				id, err := argUUID(args, "id")
				if err != nil {
					return nil, err
				}
				return opsPower(ctx, b, "database", id, "start", "starting", "running")
			}},
		{Name: "stop_database", Group: "databases", Scope: scopeDeploy,
			Description: "Stop a database container (data is kept).",
			InputSchema: opsSchema(map[string]any{"id": idProp("Database")}, "id"),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				id, err := argUUID(args, "id")
				if err != nil {
					return nil, err
				}
				return opsPower(ctx, b, "database", id, "stop", "stopping", "exited")
			}},
		{Name: "restart_database", Group: "databases", Scope: scopeDeploy,
			Description: "Restart a database by recreating its container (data volume is kept).",
			InputSchema: opsSchema(map[string]any{"id": idProp("Database")}, "id"),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				id, err := argUUID(args, "id")
				if err != nil {
					return nil, err
				}
				return opsPower(ctx, b, "database", id, "restart", "restarting", "running")
			}},
		{Name: "delete_database", Group: "databases", Scope: scopeDestructive, Destructive: true,
			Description: "Delete a database and (by default) its data. Requires confirm=true.",
			InputSchema: func() map[string]any {
				p := opsDeleteProps()
				p["id"] = idProp("Database")
				return opsDestructiveSchema(p, "id")
			}(),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				id, err := argUUID(args, "id")
				if err != nil {
					return nil, err
				}
				db, err := b.api.Store.GetDatabase(ctx, b.teamID, id)
				if err != nil {
					return nil, err
				}
				return opsScheduleDelete(ctx, b, "database", id, db.Status, args)
			}},
		{Name: "database_logs", Group: "databases", Scope: scopeRead,
			Description: "Recent container logs for a database (capped, secrets redacted).",
			InputSchema: opsSchema(map[string]any{"id": idProp("Database"), "tail": opsTailProp()}, "id"),
			Handler:     opsDatabaseLogs},

		// Services & templates
		{Name: "list_services", Group: "services", Scope: scopeRead,
			Description: "List one-click/custom services on this team. Compose bodies are not returned.",
			InputSchema: opsSchema(map[string]any{
				"environment_id": propStr("Only services in this environment (UUID)."), "limit": opsLimitProp(),
			}),
			Handler: opsListServices},
		{Name: "get_service", Group: "services", Scope: scopeRead,
			Description: "Get one service with its compose units (name/image). Compose content/secrets are not returned.",
			InputSchema: opsSchema(map[string]any{"id": idProp("Service")}, "id"),
			Handler:     opsGetService},
		{Name: "list_templates", Group: "services", Scope: scopeRead,
			Description: "Search the one-click service template catalog by text and/or category.",
			InputSchema: opsSchema(map[string]any{
				"search":   propStr("Free-text search over slug/name/description/category."),
				"category": propStr("Exact category filter."), "limit": opsLimitProp(),
			}),
			Handler: opsListTemplates},
		{Name: "deploy_template", Group: "services", Scope: scopeDeploy,
			Description: "Create a service from a one-click template (slug or name) in an environment and queue its deployment (deploy=false to only create).",
			InputSchema: opsSchema(map[string]any{
				"template":       propStr("Template slug or name (see list_templates)."),
				"environment_id": idProp("Environment"), "name": propStr("Service name."),
				"description": propStr("Optional description."), "fqdn": propStr("Optional public domain."),
				"server_id": propStr("Server (UUID) to deploy on."), "destination_id": propStr("Destination (UUID) to deploy on."),
				"deploy": propBool("Queue deployment after creation (default true)."),
			}, "template", "environment_id", "name"),
			Handler: opsDeployTemplate},
		{Name: "start_service", Group: "services", Scope: scopeDeploy,
			Description: "Deploy/start a service (queues a service deployment).",
			InputSchema: opsSchema(map[string]any{"id": idProp("Service")}, "id"),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				id, err := argUUID(args, "id")
				if err != nil {
					return nil, err
				}
				return b.DeployService(ctx, id.String())
			}},
		{Name: "stop_service", Group: "services", Scope: scopeDeploy,
			Description: "Stop a service's containers (data is kept).",
			InputSchema: opsSchema(map[string]any{"id": idProp("Service")}, "id"),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				id, err := argUUID(args, "id")
				if err != nil {
					return nil, err
				}
				return opsPower(ctx, b, "service", id, "stop", "stopping", "exited")
			}},
		{Name: "restart_service", Group: "services", Scope: scopeDeploy,
			Description: "Restart a deployed service's containers.",
			InputSchema: opsSchema(map[string]any{"id": idProp("Service")}, "id"),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				id, err := argUUID(args, "id")
				if err != nil {
					return nil, err
				}
				return opsPower(ctx, b, "service", id, "restart", "restarting", "running")
			}},
		{Name: "service_logs", Group: "services", Scope: scopeRead,
			Description: "Recent logs for a service container (capped, secrets redacted).",
			InputSchema: opsSchema(map[string]any{
				"id": idProp("Service"), "container": propStr("Container or compose unit name (default: first unit)."),
				"tail": opsTailProp(),
			}, "id"),
			Handler: opsServiceLogs},
		{Name: "delete_service", Group: "services", Scope: scopeDestructive, Destructive: true,
			Description: "Delete a service and (by default) its volumes/configuration. Requires confirm=true.",
			InputSchema: func() map[string]any {
				p := opsDeleteProps()
				p["id"] = idProp("Service")
				return opsDestructiveSchema(p, "id")
			}(),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				id, err := argUUID(args, "id")
				if err != nil {
					return nil, err
				}
				svc, err := b.api.Store.GetService(ctx, b.teamID, id)
				if err != nil {
					return nil, err
				}
				return opsScheduleDelete(ctx, b, "service", id, svc.Status, args)
			}},

		// Backups
		{Name: "list_backups", Group: "backups", Scope: scopeRead,
			Description: "List backup executions, optionally for one resource (resource_type + resource_id).",
			InputSchema: opsSchema(map[string]any{
				"resource_type": propStr("database|service|application."), "resource_id": propStr("Resource ID (UUID)."),
				"limit": opsLimitProp(),
			}),
			Handler: opsListBackups},
		{Name: "create_backup", Group: "backups", Scope: scopeWrite,
			Description: "Run a manual backup now for a database, service or application (manage grant required).",
			InputSchema: opsSchema(map[string]any{
				"resource_type": propStr("database|service|application."), "resource_id": propStr("Resource ID (UUID)."),
			}, "resource_type", "resource_id"),
			Handler: opsCreateBackup},
		{Name: "restore_backup", Group: "backups", Scope: scopeDestructive, Destructive: true,
			Description: "Restore a finished backup over the live resource (manage grant required). Requires confirm=true.",
			InputSchema: opsDestructiveSchema(map[string]any{
				"execution_id":  propStr("Backup execution ID (UUID) from list_backups."),
				"resource_type": propStr("database|service|application (filename-only restore)."),
				"resource_id":   propStr("Resource ID (UUID, filename-only restore)."),
				"filename":      propStr("Backup filename (filename-only restore)."),
			}),
			Handler: opsRestoreBackup},
		{Name: "delete_backup", Group: "backups", Scope: scopeDestructive, Destructive: true,
			Description: "Delete a backup execution record and its remote file (S3 copies are kept). Requires confirm=true.",
			InputSchema: opsDestructiveSchema(map[string]any{
				"execution_id": propStr("Backup execution ID (UUID)."),
			}, "execution_id"),
			Handler: opsDeleteBackup},
		{Name: "list_backup_destinations", Group: "backups", Scope: scopeRead,
			Description: "List S3 backup destinations. Access/secret keys are never returned.",
			InputSchema: opsSchema(map[string]any{"limit": opsLimitProp()}),
			Handler:     opsListBackupDestinations},
		{Name: "list_backup_schedules", Group: "backups", Scope: scopeRead,
			Description: "List scheduled backup configurations visible to the caller.",
			InputSchema: opsSchema(map[string]any{"limit": opsLimitProp()}),
			Handler:     opsListBackupSchedules},

		// Deployments
		{Name: "list_deployments", Group: "deployments", Scope: scopeRead,
			Description: "List deployments, optionally filtered by application_id, service_id and/or status.",
			InputSchema: opsSchema(map[string]any{
				"application_id": propStr("Application ID (UUID)."), "service_id": propStr("Service ID (UUID)."),
				"status": propStr("queued|in_progress|finished|failed|cancelled."), "limit": opsLimitProp(),
			}),
			Handler: opsListDeployments},
		{Name: "get_deployment", Group: "deployments", Scope: scopeRead,
			Description: "Get one deployment with its recent logs (capped, secrets redacted).",
			InputSchema: opsSchema(map[string]any{"id": idProp("Deployment"), "tail": opsTailProp()}, "id"),
			Handler:     opsGetDeployment},
		{Name: "cancel_deployment", Group: "deployments", Scope: scopeDeploy,
			Description: "Cancel a queued or in-progress deployment.",
			InputSchema: opsSchema(map[string]any{"id": idProp("Deployment")}, "id"),
			Handler:     opsCancelDeployment},

		// Scheduled tasks
		{Name: "list_scheduled_tasks", Group: "scheduled_tasks", Scope: scopeRead,
			Description: "List scheduled (cron) tasks, optionally for one resource.",
			InputSchema: opsSchema(map[string]any{
				"resource_type": propStr("application|database|service."), "resource_id": propStr("Resource ID (UUID)."),
				"limit": opsLimitProp(),
			}),
			Handler: opsListScheduledTasks},
		{Name: "create_scheduled_task", Group: "scheduled_tasks", Scope: scopeWrite,
			Description: "Create a cron task running a command in a resource's container (manage grant required).",
			InputSchema: opsSchema(map[string]any{
				"resource_type": propStr("application|database|service (default application)."),
				"resource_id":   propStr("Resource ID (UUID)."), "name": propStr("Task name."),
				"command": propStr("Shell command to run."), "frequency": propStr("5-field cron expression."),
				"container_name": propStr("Optional container name."),
			}, "resource_id", "name", "command", "frequency"),
			Handler: opsCreateScheduledTask},
		{Name: "delete_scheduled_task", Group: "scheduled_tasks", Scope: scopeDestructive, Destructive: true,
			Description: "Delete a scheduled task (manage grant required). Requires confirm=true.",
			InputSchema: opsDestructiveSchema(map[string]any{"id": idProp("Scheduled task")}, "id"),
			Handler:     opsDeleteScheduledTask},
		{Name: "run_scheduled_task_now", Group: "scheduled_tasks", Scope: scopeDeploy,
			Description: "Run a scheduled task immediately (manage grant required).",
			InputSchema: opsSchema(map[string]any{"id": idProp("Scheduled task")}, "id"),
			Handler:     opsRunScheduledTask},

		// Notifications
		{Name: "list_notifications", Group: "notifications", Scope: scopeRead,
			Description: "List notification channels (team admin/owner only, like the API); destinations and secrets are masked.",
			InputSchema: opsSchema(nil),
			Handler:     opsListNotifications},
		{Name: "test_notification", Group: "notifications", Scope: scopeWrite,
			Description: "Send a test message on an enabled notification channel (team admin/owner only).",
			InputSchema: opsSchema(map[string]any{
				"channel": propStr("email|discord|telegram|slack|pushover|webhook."),
				"email":   propStr("Email channel only: override recipient for this test."),
			}, "channel"),
			Handler: opsTestNotification},

		// Teams / identity
		{Name: "list_team_members", Group: "teams", Scope: scopeRead,
			Description: "List team members; emails are included only for team admins/owners.",
			InputSchema: opsSchema(map[string]any{"limit": opsLimitProp()}),
			Handler:     opsListTeamMembers},
		{Name: "get_current_team", Group: "teams", Scope: scopeRead,
			Description: "Get the team this MCP session is bound to, with the caller's role.",
			InputSchema: opsSchema(nil),
			Handler: func(ctx context.Context, b *mcpBackend, _ map[string]any) (any, error) {
				return opsCurrentTeam(ctx, b)
			}},
		{Name: "whoami", Group: "teams", Scope: scopeRead,
			Description: "Who this MCP session acts as: user, team, role, granted scopes and instance-admin flag.",
			InputSchema: opsSchema(nil),
			Handler:     opsWhoami},

		// Audit
		{Name: "list_audit_logs", Group: "audit", Scope: scopeRead,
			Description: "List this team's audit logs (team admin/owner only, like the API; capped).",
			InputSchema: opsSchema(map[string]any{
				"action": propStr("Filter by action."), "category": propStr("Filter by category."),
				"resource_type": propStr("Filter by resource type."), "q": propStr("Free-text search."),
				"limit": opsLimitProp(), "offset": propInt("Pagination offset."),
			}),
			Handler: opsListAuditLogs},

		// Instance / system
		{Name: "get_instance_settings", Group: "system", Scope: scopeAdmin,
			Description: "Get instance settings (instance admin only); SMTP username masked, passwords/keys absent (only *_set flags).",
			InputSchema: opsSchema(nil),
			Handler:     opsGetInstanceSettings},
		{Name: "update_instance_settings", Group: "system", Scope: scopeAdmin, Destructive: true,
			Description: "Update safe instance settings only (name, timezone, public URL/IPs, registration, tracking, DNS validation, sponsorship popup, update channel/frequencies, auto-update). Security fields stay panel-only. Requires confirm=true.",
			InputSchema: opsDestructiveSchema(map[string]any{
				"instance_name": propStr("Instance display name."), "instance_timezone": propStr("IANA timezone."),
				"public_url": propStr("Panel public URL."), "public_ipv4": propStr("Public IPv4."),
				"public_ipv6": propStr("Public IPv6."), "update_channel": propStr("Update channel."),
				"auto_update_frequency":        propStr("Auto-update cron frequency."),
				"update_check_frequency":       propStr("Update-check cron frequency."),
				"is_registration_enabled":      propBool("Allow new registrations."),
				"do_not_track":                 propBool("Disable telemetry."),
				"is_dns_validation_enabled":    propBool("Validate DNS for domains."),
				"is_sponsorship_popup_enabled": propBool("Show sponsorship popup."),
				"is_auto_update_enabled":       propBool("Enable automatic updates."),
			}),
			Handler: opsUpdateInstanceSettings},
		{Name: "system_health", Group: "system", Scope: scopeRead,
			Description: "Panel health: status, version and whether the MCP server is enabled.",
			InputSchema: opsSchema(nil),
			Handler:     opsSystemHealth},
		{Name: "get_version", Group: "system", Scope: scopeRead,
			Description: "Dockfin version of this panel.",
			InputSchema: opsSchema(nil),
			Handler: func(_ context.Context, _ *mcpBackend, _ map[string]any) (any, error) {
				return map[string]any{"name": "Dockfin", "version": version.Version, "license": "MIT"}, nil
			}},
		{Name: "updater_status", Group: "system", Scope: scopeAdmin,
			Description: "Status of the dockfin-updater helper (instance admin only, like the API; no tokens are exposed).",
			InputSchema: opsSchema(nil),
			Handler:     opsUpdaterStatus},
		{Name: "update_now", Group: "system", Scope: scopeAdmin, Destructive: true,
			Description: "Start a panel update now via the updater helper (instance admin only). Requires confirm=true.",
			InputSchema: opsDestructiveSchema(nil),
			Handler:     opsUpdateNow},
		{Name: "panel_https_status", Group: "system", Scope: scopeAdmin,
			Description: "Panel HTTPS certificate status (instance admin only, like the API; enabled/state/expiry).",
			InputSchema: opsSchema(nil),
			Handler:     opsPanelHTTPSStatus},
		{Name: "renew_panel_https", Group: "system", Scope: scopeAdmin, Destructive: true,
			Description: "Force panel HTTPS certificate renewal in the background (instance admin only); poll panel_https_status. Requires confirm=true.",
			InputSchema: opsDestructiveSchema(nil),
			Handler:     opsRenewPanelHTTPS},
	}
}
