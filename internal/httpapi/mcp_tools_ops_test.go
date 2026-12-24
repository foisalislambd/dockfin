package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/testkit"
	"github.com/google/uuid"
)

func opsToolByName(t *testing.T, name string) mcpTool {
	t.Helper()
	for _, tool := range mcpToolsOps() {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("ops tool %q not registered", name)
	return mcpTool{}
}

func TestMCPToolsOpsRegistryShape(t *testing.T) {
	tools := mcpToolsOps()
	if len(tools) < 35 {
		t.Fatalf("ops tools = %d, want at least 35", len(tools))
	}
	validScopes := map[mcpScope]bool{
		scopeRead: true, scopeWrite: true, scopeDeploy: true,
		scopeAdmin: true, scopeDestructive: true,
	}
	seen := map[string]bool{}
	for _, tool := range tools {
		if tool.Name == "" || seen[tool.Name] {
			t.Fatalf("duplicate or empty tool name %q", tool.Name)
		}
		seen[tool.Name] = true
		if tool.Description == "" || tool.Group == "" || tool.Handler == nil {
			t.Fatalf("tool %s missing description/group/handler", tool.Name)
		}
		if !validScopes[tool.Scope] {
			t.Fatalf("tool %s has invalid scope %q", tool.Name, tool.Scope)
		}
		if tool.InputSchema == nil || tool.InputSchema["type"] != "object" {
			t.Fatalf("tool %s schema is not an object schema: %v", tool.Name, tool.InputSchema)
		}
		props, _ := tool.InputSchema["properties"].(map[string]any)
		if props == nil {
			t.Fatalf("tool %s schema has no properties map", tool.Name)
		}
		if req, ok := tool.InputSchema["required"].([]string); ok {
			for _, key := range req {
				if _, ok := props[key]; !ok {
					t.Fatalf("tool %s requires %q but does not declare it", tool.Name, key)
				}
			}
		}
		if tool.Destructive {
			if _, ok := props["confirm"]; !ok {
				t.Fatalf("destructive tool %s lacks confirm in schema", tool.Name)
			}
		}
		// Schema must be JSON-serialisable for tools/list.
		if _, err := json.Marshal(tool.InputSchema); err != nil {
			t.Fatalf("tool %s schema not serialisable: %v", tool.Name, err)
		}
	}
	// Spot-check assigned scopes for the sensitive tools.
	want := map[string]mcpScope{
		"list_databases": scopeRead, "create_database": scopeWrite,
		"start_database": scopeDeploy, "delete_database": scopeDestructive,
		"deploy_template": scopeDeploy, "delete_service": scopeDestructive,
		"create_backup": scopeWrite, "restore_backup": scopeDestructive,
		"delete_backup": scopeDestructive, "cancel_deployment": scopeDeploy,
		"run_scheduled_task_now": scopeDeploy, "test_notification": scopeWrite,
		"list_audit_logs": scopeRead, "get_instance_settings": scopeAdmin,
		"update_instance_settings": scopeAdmin, "update_now": scopeAdmin,
		"renew_panel_https": scopeAdmin, "whoami": scopeRead,
	}
	for name, scope := range want {
		if got := opsToolByName(t, name).Scope; got != scope {
			t.Fatalf("%s scope = %s, want %s", name, got, scope)
		}
	}
	for _, name := range []string{"delete_database", "delete_service", "restore_backup", "delete_backup", "update_instance_settings", "update_now"} {
		if !opsToolByName(t, name).Destructive {
			t.Fatalf("%s must be Destructive", name)
		}
	}
}

func TestMCPToolsOpsMasking(t *testing.T) {
	// Database connection never carries a plaintext password.
	db := &store.Database{ID: uuid.New(), Name: "db", Engine: "postgresql", Status: "running"}
	conn := opsDBConnection(db)
	if conn["host"] == "" || conn["port"] != 5432 || conn["user"] != "postgres" {
		t.Fatalf("connection = %v", conn)
	}
	if pw, _ := conn["password"].(string); pw == "" || !strings.HasPrefix(pw, "****") {
		t.Fatalf("password not masked: %v", conn["password"])
	}
	raw, _ := json.Marshal(opsDBView(db))
	if strings.Contains(string(raw), "password") {
		t.Fatalf("db view leaks password field: %s", raw)
	}

	// Notification destinations/secrets are masked.
	cfg := opsMaskNotificationConfig("discord", `{"webhook_url":"https://discord.example/api/webhooks/123/secret-token","ping_enabled":true}`)
	if v, _ := cfg["webhook_url"].(string); strings.Contains(v, "secret-token") || (v != "" && !strings.HasPrefix(v, "****")) {
		t.Fatalf("webhook_url not masked: %v", cfg["webhook_url"])
	}
	cfg = opsMaskNotificationConfig("email", `{"smtp_password":"hunter2hunter2","recipients":"ops@example.com","smtp_host":"mail.example.com"}`)
	if v, _ := cfg["smtp_password"].(string); strings.Contains(v, "hunter2") {
		t.Fatalf("smtp_password leaked: %v", cfg)
	}
	if v, _ := cfg["recipients"].(string); strings.Contains(v, "ops@example.com") {
		t.Fatalf("recipients not masked: %v", cfg["recipients"])
	}

	// Instance settings: username masked, no password/key fields at all.
	view := opsSettingsView(&store.InstanceSettings{
		InstanceName: "panel", SMTPUsername: "mailer@example.com",
		SMTPPasswordSet: true, ResendAPIKeySet: true,
	})
	if v, _ := view["smtp_username"].(string); strings.Contains(v, "mailer@") {
		t.Fatalf("smtp_username not masked: %v", v)
	}
	for _, key := range []string{"smtp_password", "resend_api_key"} {
		if _, ok := view[key]; ok {
			t.Fatalf("settings view exposes %s", key)
		}
	}

	// Log capping redacts secrets and honours the tail.
	lines := opsCapLogLines("one\npassword=hunter2hunter2\nthree\nfour", 2)
	if len(lines) != 2 || lines[1] != "four" {
		t.Fatalf("tail lines = %v", lines)
	}
	lines = opsCapLogLines("connect postgres://user:hunter2hunter2@db:5432/app", 10)
	if strings.Contains(lines[0], "hunter2") {
		t.Fatalf("log line not redacted: %q", lines[0])
	}
}

func TestMCPToolsOpsNoStoreHandlers(t *testing.T) {
	b := &mcpBackend{api: &API{}, scopes: []string{"read"}}
	out, err := opsToolByName(t, "list_templates").Handler(t.Context(), b, map[string]any{"search": "uptime", "limit": float64(5)})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	if !strings.Contains(strings.ToLower(string(raw)), "uptime") {
		t.Fatalf("templates search = %s", raw)
	}
	out, err = opsToolByName(t, "get_version").Handler(t.Context(), b, nil)
	if err != nil || out.(map[string]any)["version"] == "" {
		t.Fatalf("get_version = %v, %v", out, err)
	}
	out, err = opsToolByName(t, "system_health").Handler(t.Context(), b, nil)
	if err != nil || out.(map[string]any)["status"] == "" {
		t.Fatalf("system_health = %v, %v", out, err)
	}
	out, err = opsToolByName(t, "panel_https_status").Handler(t.Context(), b, nil)
	if err != nil || out.(map[string]any)["state"] != "disabled" {
		t.Fatalf("panel_https_status = %v, %v", out, err)
	}
	// Admin tools refuse non-instance-admins even when called directly.
	if _, err := opsToolByName(t, "get_instance_settings").Handler(t.Context(), b, nil); err == nil {
		t.Fatal("get_instance_settings allowed a non-instance-admin")
	}
	if _, err := opsToolByName(t, "update_instance_settings").Handler(t.Context(), b, map[string]any{"allowed_ips": "1.2.3.4", "confirm": true}); err == nil {
		t.Fatal("update_instance_settings allowed a non-instance-admin / disallowed field")
	}
}

// TestMCPToolsOpsHandlersAgainstStore exercises representative handlers on
// the real store (skips without DOCKFIN_DATABASE_URL, like the other
// integration tests).
func TestMCPToolsOpsHandlersAgainstStore(t *testing.T) {
	st := testkit.OpenStore(t)
	user, team, err := st.CreateUserWithPersonalTeam(t.Context(), "ops@example.com", "Ops", "hash")
	if err != nil {
		t.Fatal(err)
	}
	_, env, err := st.CreateProject(t.Context(), team.ID, "ops", "")
	if err != nil {
		t.Fatal(err)
	}
	db := mustDB(t, st, team.ID, env.ID, "maindb")
	svc := mustService(t, st, team.ID, env.ID, "svc")
	b := &mcpBackend{
		api: &API{Store: st}, teamID: team.ID, userID: user.ID,
		scopes: []string{"read", "write", "deploy", "destructive"}, instanceAdmin: true,
	}
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		out, err := opsToolByName(t, name).Handler(t.Context(), b, args)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		raw, _ := json.Marshal(out)
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("%s result not an object: %s", name, raw)
		}
		return m
	}

	if got := call("whoami", nil); got["team_id"] != team.ID.String() {
		t.Fatalf("whoami = %v", got)
	}
	if got := call("get_current_team", nil); got["id"] != team.ID.String() {
		t.Fatalf("get_current_team = %v", got)
	}
	members := call("list_team_members", nil)
	if members["count"].(float64) != 1 {
		t.Fatalf("members = %v", members)
	}
	// Owner sees emails.
	if !strings.Contains(opsMustJSON(t, members), "ops@example.com") {
		t.Fatalf("owner member list lacks email: %v", members)
	}
	dbs := call("list_databases", map[string]any{"environment_id": env.ID.String()})
	if dbs["count"].(float64) != 1 {
		t.Fatalf("databases = %v", dbs)
	}
	one := call("get_database", map[string]any{"id": db.ID.String()})
	conn, _ := one["connection"].(map[string]any)
	if conn["port"].(float64) != 5432 {
		t.Fatalf("get_database connection = %v", conn)
	}
	svcs := call("list_services", nil)
	if svcs["count"].(float64) != 1 {
		t.Fatalf("services = %v", svcs)
	}
	oneSvc := call("get_service", map[string]any{"id": svc.ID.String()})
	if strings.Contains(opsMustJSON(t, oneSvc), "docker_compose") {
		t.Fatalf("get_service leaks compose: %v", oneSvc)
	}
	// Create + list a scheduled task on the service.
	task := call("create_scheduled_task", map[string]any{
		"resource_type": "service", "resource_id": svc.ID.String(),
		"name": "nightly", "command": "echo hi", "frequency": "0 3 * * *",
	})
	tasks := call("list_scheduled_tasks", map[string]any{"resource_type": "service", "resource_id": svc.ID.String()})
	if tasks["count"].(float64) != 1 {
		t.Fatalf("tasks = %v", tasks)
	}
	call("delete_scheduled_task", map[string]any{"id": task["id"]})
	// Empty-but-working list endpoints.
	for _, name := range []string{"list_backups", "list_backup_destinations", "list_backup_schedules", "list_deployments", "list_notifications", "list_audit_logs"} {
		_ = call(name, nil)
	}
	settings := call("get_instance_settings", nil)
	if _, ok := settings["settings"]; !ok {
		t.Fatalf("settings = %v", settings)
	}
	// Cross-team isolation: another team's backend cannot see the database.
	otherUser, otherTeam, err := st.CreateUserWithPersonalTeam(t.Context(), "other@example.com", "Other", "hash")
	if err != nil {
		t.Fatal(err)
	}
	ob := &mcpBackend{api: &API{Store: st}, teamID: otherTeam.ID, userID: otherUser.ID, scopes: []string{"read"}}
	if _, err := opsToolByName(t, "get_database").Handler(t.Context(), ob, map[string]any{"id": db.ID.String()}); err == nil {
		t.Fatal("cross-team get_database succeeded")
	}
}

func opsMustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
