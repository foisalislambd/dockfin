package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dockfin/dockfin/internal/config"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/testkit"
	"github.com/google/uuid"
)

func mcpAppsToolByName(t *testing.T, name string) mcpTool {
	t.Helper()
	for _, tool := range mcpToolsApps() {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %s not found", name)
	return mcpTool{}
}

func TestMCPToolsAppsRegistry(t *testing.T) {
	tools := mcpToolsApps()
	if len(tools) != 30 {
		t.Fatalf("expected 30 tools, got %d", len(tools))
	}
	want := map[string]mcpScope{
		"list_servers": scopeRead, "get_server": scopeRead, "add_server": scopeWrite,
		"test_server": scopeWrite, "delete_server": scopeDestructive,
		"list_projects": scopeRead, "get_project": scopeRead, "create_project": scopeWrite,
		"update_project": scopeWrite, "delete_project": scopeDestructive,
		"list_environments": scopeRead, "create_environment": scopeWrite,
		"delete_environment": scopeDestructive,
		"list_applications":  scopeRead, "get_application": scopeRead,
		"create_application": scopeWrite, "update_application": scopeWrite,
		"deploy_application": scopeDeploy, "redeploy_application": scopeDeploy,
		"start_application": scopeDeploy, "stop_application": scopeDeploy,
		"restart_application": scopeDeploy, "application_logs": scopeRead,
		"list_env_vars": scopeRead, "set_env_var": scopeWrite, "delete_env_var": scopeDestructive,
		"list_domains": scopeRead, "add_domain": scopeWrite, "remove_domain": scopeDestructive,
		"delete_application": scopeDestructive,
	}
	seen := map[string]bool{}
	for _, tool := range tools {
		if seen[tool.Name] {
			t.Fatalf("duplicate tool name %s", tool.Name)
		}
		seen[tool.Name] = true
		scope, ok := want[tool.Name]
		if !ok {
			t.Fatalf("unexpected tool %s", tool.Name)
		}
		if tool.Scope != scope {
			t.Errorf("%s scope = %s, want %s", tool.Name, tool.Scope, scope)
		}
		if tool.Description == "" || tool.Handler == nil {
			t.Errorf("%s missing description or handler", tool.Name)
		}
		switch tool.Group {
		case "servers", "projects", "applications":
		default:
			t.Errorf("%s group = %q", tool.Name, tool.Group)
		}
		if tool.InputSchema["type"] != "object" {
			t.Errorf("%s schema type = %v", tool.Name, tool.InputSchema["type"])
		}
		props, _ := tool.InputSchema["properties"].(map[string]any)
		if props == nil {
			t.Fatalf("%s schema has no properties", tool.Name)
		}
		required, _ := tool.InputSchema["required"].([]string)
		for _, req := range required {
			if _, ok := props[req]; !ok {
				t.Errorf("%s required %q not in properties", tool.Name, req)
			}
		}
		if tool.Destructive {
			if tool.Scope != scopeDestructive {
				t.Errorf("%s destructive but scope %s", tool.Name, tool.Scope)
			}
			if _, ok := props["confirm"]; !ok {
				t.Errorf("%s destructive without confirm in schema", tool.Name)
			}
			found := false
			for _, req := range required {
				if req == "confirm" {
					found = true
				}
			}
			if !found {
				t.Errorf("%s confirm not required", tool.Name)
			}
		} else if tool.Scope == scopeDestructive {
			t.Errorf("%s destructive scope but Destructive=false", tool.Name)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("missing tool %s", name)
		}
	}
}

func TestMCPAppsArgParsing(t *testing.T) {
	id := uuid.New()
	got, err := mcpAppsUUID(map[string]any{"application_id": id.String()}, "id", "application_id")
	if err != nil || got != id {
		t.Fatalf("alias uuid: %v %v", got, err)
	}
	if _, err := mcpAppsUUID(map[string]any{}, "id"); err == nil {
		t.Fatal("missing uuid should error")
	}
	if _, err := mcpAppsUUID(map[string]any{"id": "nope"}, "id"); err == nil {
		t.Fatal("invalid uuid should error")
	}
	opt, err := mcpAppsOptUUID(map[string]any{}, "server_id")
	if err != nil || opt != nil {
		t.Fatalf("opt uuid: %v %v", opt, err)
	}
	if !mcpAppsBoolDefault(map[string]any{}, "is_runtime", true) {
		t.Fatal("bool default true")
	}
	if mcpAppsBoolDefault(map[string]any{"is_runtime": false}, "is_runtime", true) {
		t.Fatal("explicit false must win")
	}
	if v := mcpAppsRawStr(map[string]any{"value": "  padded  "}, "value"); v != "  padded  " {
		t.Fatalf("raw str trimmed: %q", v)
	}
	if err := mcpAppsBusyErr("starting"); err == nil {
		t.Fatal("busy status should error")
	}
	if err := mcpAppsBusyErr("running"); err != nil {
		t.Fatal(err)
	}
}

func TestMCPAppsValidation(t *testing.T) {
	for _, host := range []string{"45.33.32.156", "10.0.0.5", "127.0.0.1", "vps.example.com", "localhost", "::1"} {
		if err := mcpAppsValidateServerHost(host); err != nil {
			t.Errorf("host %q should pass: %v", host, err)
		}
	}
	for _, host := range []string{"", "169.254.169.254", "metadata.google.internal", "https://example.com", "exa mple.com", "0.0.0.0", "-oProxyCommand=x", "2852039166"} {
		if err := mcpAppsValidateServerHost(host); err == nil {
			t.Errorf("host %q should fail", host)
		}
	}
	for raw, want := range map[string]string{
		"": "dockerfile", "git": "dockerfile", "compose": "dockercompose",
		"image": "dockerimage", "nixpacks": "railpack", "static": "static",
	} {
		got, err := mcpAppsNormalizeBuildPack(raw)
		if err != nil || got != want {
			t.Errorf("build pack %q = %q, %v; want %q", raw, got, err, want)
		}
	}
	if _, err := mcpAppsNormalizeBuildPack("heroku"); err == nil {
		t.Fatal("unknown build pack should fail")
	}
	if err := mcpAppsValidateGit("https://github.com/acme/app.git", "main"); err != nil {
		t.Fatal(err)
	}
	if err := mcpAppsValidateGit("acme/app", "feature/x"); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"https://169.254.169.254/x.git", "ext::sh -c id", "/etc/passwd", "-oProxyCommand=id"} {
		if err := mcpAppsValidateGit(repo, "main"); err == nil {
			t.Errorf("repo %q should fail", repo)
		}
	}
	if err := mcpAppsValidateGit("acme/app", "-evil"); err == nil {
		t.Fatal("dash branch should fail")
	}
	if err := mcpAppsValidatePorts("3000,8080"); err != nil {
		t.Fatal(err)
	}
	if err := mcpAppsValidatePorts("70000"); err == nil {
		t.Fatal("port out of range should fail")
	}
}

func TestMCPAppsEnvSeedParsing(t *testing.T) {
	seed, err := mcpAppsParseEnvSeed(map[string]any{
		"env_vars": map[string]any{"A": "1"},
		"environment_variables": []any{
			map[string]any{"key": "B", "value": " 2 ", "is_runtime": false},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if seed["A"].Value != "1" || !seed["A"].Runtime || seed["A"].Buildtime {
		t.Fatalf("env_vars seed: %+v", seed["A"])
	}
	if seed["B"].Value != " 2 " || seed["B"].Runtime || seed["B"].Buildtime {
		t.Fatalf("environment_variables seed: %+v", seed["B"])
	}
	if _, err := mcpAppsParseEnvSeed(map[string]any{
		"env_vars": map[string]any{"bad-key!": "x"},
	}); err == nil {
		t.Fatal("invalid env key should fail")
	}
}

func TestMCPAppsMaskingAndViews(t *testing.T) {
	if mcpAppsMaskedValue(true) != "********" || mcpAppsMaskedValue(false) != "" {
		t.Fatal("masked value")
	}
	view := mcpAppsEnvVarView(store.EnvVar{Key: "SECRET", Value: "hunter2", HasValue: true})
	if view["value"] != "********" || view["has_value"] != true {
		t.Fatalf("env view leaks: %v", view)
	}
	srv := store.Server{Name: "vps", IP: "203.0.113.9", Port: 22, UserName: "root"}
	restricted := mcpAppsServerView(srv, false)
	if _, ok := restricted["ip"]; ok {
		t.Fatal("restricted server view must hide ip")
	}
	if _, ok := restricted["user"]; ok {
		t.Fatal("restricted server view must hide user")
	}
	open := mcpAppsServerView(srv, true)
	if open["ip"] != "203.0.113.9" {
		t.Fatal("unrestricted server view should show ip")
	}
	app := &store.Application{
		Name: "web", BuildPack: "dockerfile",
		GitRepository: "https://user:s3cr3tpass@github.com/acme/app.git",
		Dockerfile:    "FROM x\nENV TOKEN=abc\n",
	}
	av := mcpAppsAppView(app)
	raw, _ := json.Marshal(av)
	if strings.Contains(string(raw), "s3cr3tpass") || strings.Contains(string(raw), "TOKEN=abc") {
		t.Fatalf("app view leaks secrets: %s", raw)
	}
	if av["has_dockerfile"] != true {
		t.Fatal("has_dockerfile")
	}
	log := mcpAppsRedactLog("boot token=mysecretvalue Authorization: Bearer abcdefghijklmnop", []string{"mysecretvalue"})
	if strings.Contains(log, "mysecretvalue") || strings.Contains(log, "abcdefghijklmnop") {
		t.Fatalf("log not redacted: %s", log)
	}
}

// TestMCPAppsHandlersIntegration exercises representative handlers against a
// real store (skips without DOCKFIN_DATABASE_URL, like mcp_http_test.go).
func TestMCPAppsHandlersIntegration(t *testing.T) {
	t.Chdir(t.TempDir())
	st := testkit.OpenStore(t)
	api := &API{
		Cfg: &config.Config{
			Env: "development", PublicURL: "http://127.0.0.1:8000",
			MasterKey: "test-master-key-for-integration-32b!", SessionTTL: time.Hour,
		},
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(api.Router())
	t.Cleanup(srv.Close)
	_ = registerOwner(t, srv.Client(), srv.URL)
	team := mustTeam(t, st, "owner@example.com")
	owner := userByEmail(t, st, "owner@example.com")
	b := &mcpBackend{api: api, teamID: team, userID: owner.ID}
	ctx := t.Context()

	call := func(name string, args map[string]any) (map[string]any, error) {
		t.Helper()
		res, err := mcpAppsToolByName(t, name).Handler(ctx, b, args)
		if err != nil {
			return nil, err
		}
		out, ok := res.(map[string]any)
		if !ok {
			t.Fatalf("%s returned %T", name, res)
		}
		return out, nil
	}
	mustCall := func(name string, args map[string]any) map[string]any {
		t.Helper()
		out, err := call(name, args)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return out
	}

	proj := mustCall("create_project", map[string]any{"name": "shop"})["project"].(map[string]any)
	projectID := proj["id"].(uuid.UUID)
	envs := mustCall("list_environments", map[string]any{"project_id": projectID.String()})
	envID := envs["environments"].([]map[string]any)[0]["id"].(uuid.UUID)
	staging := mustCall("create_environment", map[string]any{"project_id": projectID.String(), "name": "staging"})
	if staging["name"] != "staging" {
		t.Fatalf("staging env: %v", staging)
	}
	mustCall("delete_environment", map[string]any{
		"project_id": projectID.String(), "id": staging["id"].(uuid.UUID).String(), "confirm": true,
	})
	if got := mustCall("list_projects", map[string]any{}); got["count"] != 1 {
		t.Fatalf("projects: %v", got)
	}
	mustCall("update_project", map[string]any{"id": projectID.String(), "description": "storefront"})

	server := mustCall("add_server", map[string]any{"name": "vps1", "ip": "10.20.30.40"})
	serverID := server["id"].(uuid.UUID)
	if server["ip"] != "10.20.30.40" || server["port"] != 22 {
		t.Fatalf("server view: %v", server)
	}
	if _, err := call("add_server", map[string]any{"name": "bad", "ip": "169.254.169.254"}); err == nil {
		t.Fatal("metadata server ip must be refused")
	}
	if got := mustCall("list_servers", map[string]any{}); got["count"] != 1 {
		t.Fatalf("servers: %v", got)
	}

	app := mustCall("create_application", map[string]any{
		"environment_id": envID.String(), "name": "web", "build_pack": "image",
		"docker_registry_image_name": "nginx", "docker_registry_image_tag": "alpine",
		"server_id": serverID.String(), "ports_exposes": "80",
		"env_vars": map[string]any{"API_KEY": "topsecretvalue"},
	})
	appID := app["id"].(uuid.UUID)
	if app["destination_id"] == nil {
		t.Fatalf("app destination: %v", app)
	}
	if raw, _ := json.Marshal(app); strings.Contains(string(raw), "topsecretvalue") {
		t.Fatalf("create app leaks env value: %s", raw)
	}
	if _, err := call("create_application", map[string]any{
		"environment_id": envID.String(), "name": "evil", "build_pack": "dockerfile",
		"git_repository": "https://169.254.169.254/x.git",
	}); err == nil {
		t.Fatal("metadata git repo must be refused")
	}
	if got := mustCall("list_applications", map[string]any{"environment_id": envID.String()}); got["count"] != 1 {
		t.Fatalf("apps: %v", got)
	}
	mustCall("update_application", map[string]any{"id": appID.String(), "description": "frontend"})

	vars := mustCall("list_env_vars", map[string]any{"id": appID.String()})
	rawVars, _ := json.Marshal(vars)
	if strings.Contains(string(rawVars), "topsecretvalue") || !strings.Contains(string(rawVars), "********") {
		t.Fatalf("env vars not masked: %s", rawVars)
	}
	set := mustCall("set_env_var", map[string]any{"id": appID.String(), "key": "FEATURE", "value": "on"})
	if set["value"] != "********" {
		t.Fatalf("set env echoes: %v", set)
	}
	mustCall("delete_env_var", map[string]any{"id": appID.String(), "key": "FEATURE"})

	mustCall("add_domain", map[string]any{"id": appID.String(), "domain": "shop.example.com"})
	domains := mustCall("list_domains", map[string]any{"id": appID.String()})
	if domains["count"] != 2 { // magic sslip domain + added domain
		t.Fatalf("domains: %v", domains)
	}
	mustCall("remove_domain", map[string]any{"id": appID.String(), "domain": "shop.example.com"})
	if _, err := call("remove_domain", map[string]any{"id": appID.String(), "domain": "shop.example.com"}); err == nil {
		t.Fatal("removing absent domain must error")
	}

	// Deploy needs the worker queue, which this harness does not run.
	if _, err := call("deploy_application", map[string]any{"id": appID.String()}); err == nil ||
		!strings.Contains(err.Error(), "queue") {
		t.Fatalf("deploy without queue: %v", err)
	}
	started := mustCall("start_application", map[string]any{"id": appID.String()})
	if started["status"] != "starting" {
		t.Fatalf("start: %v", started)
	}
	if _, err := call("delete_application", map[string]any{"id": appID.String(), "confirm": true}); err == nil {
		t.Fatal("delete while starting must be refused")
	}
	if err := st.UpdateApplicationStatus(ctx, appID, "exited"); err != nil {
		t.Fatal(err)
	}
	if _, err := call("delete_server", map[string]any{"id": serverID.String(), "confirm": true}); err == nil {
		t.Fatal("delete server with resources must be refused")
	}
	if _, err := call("delete_project", map[string]any{"id": projectID.String(), "confirm": true}); err == nil {
		t.Fatal("delete non-empty project must be refused")
	}
	deleted := mustCall("delete_application", map[string]any{"id": appID.String(), "confirm": true})
	if deleted["status"] != "deleting" || deleted["delete_volumes"] != true {
		t.Fatalf("delete app: %v", deleted)
	}

	// Cross-team isolation: another team's backend cannot see the project.
	other := &mcpBackend{api: api, teamID: uuid.New(), userID: owner.ID}
	if _, err := mcpAppsToolByName(t, "get_project").Handler(ctx, other,
		map[string]any{"id": projectID.String()}); err == nil {
		t.Fatal("cross-team get_project must fail")
	}

	// Empty project/server delete cleanly.
	empty := mustCall("create_project", map[string]any{"name": "empty"})["project"].(map[string]any)
	mustCall("delete_project", map[string]any{"id": empty["id"].(uuid.UUID).String(), "confirm": true})
	spare := mustCall("add_server", map[string]any{"name": "spare", "ip": "10.20.30.41"})
	mustCall("delete_server", map[string]any{"id": spare["id"].(uuid.UUID).String(), "confirm": true})
}

func TestMCPUpdateApplicationPreviewNetworkField(t *testing.T) {
	tool := mcpAppsToolByName(t, "update_application")
	props, _ := tool.InputSchema["properties"].(map[string]any)
	prop, _ := props["preview_can_access_production_network"].(map[string]any)
	if prop == nil || prop["type"] != "boolean" {
		t.Fatalf("update_application must expose preview_can_access_production_network bool, got %v", props["preview_can_access_production_network"])
	}
	if !strings.Contains(tool.Description, "preview_can_access_production_network") {
		t.Fatal("update_application description must document the preview network field")
	}
}
