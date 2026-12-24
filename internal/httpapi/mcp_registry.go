package httpapi

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"
)

// MCP tool registry contract.
//
// Tool groups are defined in mcp_tools_apps.go (mcpToolsApps) and
// mcp_tools_ops.go (mcpToolsOps). This file owns the shared types, argument
// helpers and scope semantics so both groups code against one contract.
// Scope, destructive-confirm, rate-limit and audit enforcement live
// centrally in the tools/call dispatch (mcp.go); handlers only implement
// the operation and must still enforce team scoping / project ACLs through
// the backend (b.teamID, b.userID, b.scope, allowResource, ...).

type mcpScope string

const (
	scopeRead        mcpScope = "read"
	scopeWrite       mcpScope = "write"
	scopeDeploy      mcpScope = "deploy"
	scopeAdmin       mcpScope = "admin"
	scopeDestructive mcpScope = "destructive"
)

// mcpTool is one callable MCP tool. Handler receives decoded JSON arguments
// (numbers are float64) and returns a JSON-serialisable result. Returning
// an error surfaces as an isError tool result, not a protocol error; error
// text must never contain secrets (it is shown to the agent and the audit
// summary is derived from success/failure only, never from arg values).
type mcpTool struct {
	Name        string
	Description string
	Group       string
	Scope       mcpScope
	Destructive bool
	InputSchema map[string]any
	Handler     func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error)
}

// mcpAllTools is the full registry: apps first, then ops, deduplicated by
// name with the first definition winning.
func mcpAllTools() []mcpTool {
	return mcpDedupeTools(append(append(mcpToolsApps(), mcpToolsOps()...), mcpToolsEnv()...))
}

func mcpDedupeTools(tools []mcpTool) []mcpTool {
	seen := make(map[string]bool, len(tools))
	out := make([]mcpTool, 0, len(tools))
	for _, t := range tools {
		if t.Name == "" || t.Handler == nil || seen[t.Name] {
			continue
		}
		seen[t.Name] = true
		out = append(out, t)
	}
	return out
}

// mcpDispatchTools is what tools/list and tools/call actually serve: the
// registry plus the legacy core tools as a fallback, so the original nine
// tools keep working even if a group file does not redefine them. Registry
// definitions win on name collisions. Built once: constructing ~75 tool
// schemas on every call was a needless CPU amplifier for read tokens.
var mcpDispatchToolsOnce = sync.OnceValue(func() []mcpTool {
	return mcpDedupeTools(append(mcpAllTools(), mcpCoreTools()...))
})

func mcpDispatchTools() []mcpTool {
	return mcpDispatchToolsOnce()
}

func mcpFindTool(name string) (mcpTool, bool) {
	for _, t := range mcpDispatchTools() {
		if t.Name == name {
			return t, true
		}
	}
	return mcpTool{}, false
}

// hasScope reports whether the backend's granted scopes satisfy want.
//
//	read:        any granted scope
//	write:       write, admin or destructive
//	deploy:      deploy or admin
//	admin:       admin only
//	destructive: destructive or admin
//
// An empty grant satisfies nothing. Unknown want fails closed.
func (b *mcpBackend) hasScope(want mcpScope) bool {
	if b == nil || len(b.scopes) == 0 {
		return false
	}
	granted := make(map[mcpScope]bool, len(b.scopes))
	for _, s := range b.scopes {
		granted[mcpScope(strings.ToLower(strings.TrimSpace(s)))] = true
	}
	if !b.instanceAdmin {
		// Admin scope is only ever granted to instance admins (stripped at
		// auth time otherwise); ignore it entirely here so a hand-built
		// backend cannot widen itself through the implications below.
		delete(granted, scopeAdmin)
	}
	switch want {
	case scopeRead:
		return granted[scopeRead] || granted[scopeWrite] || granted[scopeDeploy] ||
			granted[scopeAdmin] || granted[scopeDestructive]
	case scopeWrite:
		return granted[scopeWrite] || granted[scopeAdmin] || granted[scopeDestructive]
	case scopeDeploy:
		return granted[scopeDeploy] || granted[scopeAdmin]
	case scopeAdmin:
		return granted[scopeAdmin]
	case scopeDestructive:
		return granted[scopeDestructive] || granted[scopeAdmin]
	default:
		return false
	}
}

// --- argument helpers -------------------------------------------------------

func argStr(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	if s, ok := args[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func argBool(args map[string]any, key string) bool {
	if args == nil {
		return false
	}
	b, _ := args[key].(bool)
	return b
}

func argInt(args map[string]any, key string, def int) int {
	if args == nil {
		return def
	}
	switch v := args[key].(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return def
		}
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return def
}

// argUUID parses a required UUID argument. The error names the argument but
// never echoes its value.
func argUUID(args map[string]any, key string) (uuid.UUID, error) {
	raw := argStr(args, key)
	if raw == "" {
		return uuid.Nil, fmt.Errorf("%s is required", key)
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%s must be a UUID", key)
	}
	return id, nil
}

// mcpPage returns the requested page size from args["limit"], defaulting to
// 50 and capped at 100 so an agent cannot pull an unbounded dump.
func mcpPage(args map[string]any) int {
	limit := argInt(args, "limit", 50)
	if limit <= 0 {
		return 50
	}
	if limit > mcpMaxItems {
		return mcpMaxItems
	}
	return limit
}

// mcpMask hides all but the last four characters of a secret-ish string.
// Short values are fully masked.
func mcpMask(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 4 {
		return "****"
	}
	return "****" + s[len(s)-4:]
}

// --- schema helpers ---------------------------------------------------------

func schemaObj(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func propStr(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func propBool(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func propInt(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

// mcpToolDescriptor is the tools/list / catalog shape for one tool,
// including the non-standard annotations clients and the UI use to group
// and warn (scope, group, destructive).
func mcpToolDescriptor(t mcpTool) map[string]any {
	schema := t.InputSchema
	if schema == nil {
		schema = schemaObj(nil)
	}
	if t.Destructive {
		// Advertise the centrally enforced confirm flag so agents know to
		// send it; copy the schema so the registry entry is never mutated.
		props := map[string]any{}
		if existing, ok := schema["properties"].(map[string]any); ok {
			for k, v := range existing {
				props[k] = v
			}
		}
		if _, ok := props["confirm"]; !ok {
			props["confirm"] = propBool("Must be true to run this destructive tool")
		}
		next := map[string]any{"type": "object", "properties": props}
		if req, ok := schema["required"]; ok {
			next["required"] = req
		}
		schema = next
	}
	return map[string]any{
		"name":        t.Name,
		"description": t.Description,
		// Top-level mirrors of the annotations: the dashboard catalog
		// contract reads scope/group/destructive directly.
		"scope":       string(t.Scope),
		"group":       t.Group,
		"destructive": t.Destructive,
		"inputSchema": schema,
		"annotations": map[string]any{
			"scope":           string(t.Scope),
			"group":           t.Group,
			"destructive":     t.Destructive,
			"readOnlyHint":    t.Scope == scopeRead && !t.Destructive,
			"destructiveHint": t.Destructive,
		},
	}
}

// mcpCoreTools migrates the original nine tools into registry shape. They
// are only a fallback: same-named registry tools win (see mcpDispatchTools).
func mcpCoreTools() []mcpTool {
	return []mcpTool{
		{
			Name: "list_servers", Group: "core", Scope: scopeRead,
			Description: "List servers registered in the current team.",
			InputSchema: schemaObj(nil),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				return b.ListServers(ctx)
			},
		},
		{
			Name: "list_projects", Group: "core", Scope: scopeRead,
			Description: "List projects in the current team.",
			InputSchema: schemaObj(nil),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				return b.ListProjects(ctx)
			},
		},
		{
			Name: "list_applications", Group: "core", Scope: scopeRead,
			Description: "List applications in the current team.",
			InputSchema: schemaObj(nil),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				return b.ListApplications(ctx)
			},
		},
		{
			Name: "get_application", Group: "core", Scope: scopeRead,
			Description: "Get a single application by UUID.",
			InputSchema: schemaObj(map[string]any{"id": propStr("Application UUID")}, "id"),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				id, err := argUUID(args, "id")
				if err != nil {
					return nil, err
				}
				return b.GetApplication(ctx, id.String())
			},
		},
		{
			Name: "deploy_application", Group: "core", Scope: scopeDeploy,
			Description: "Queue a deployment for an application.",
			InputSchema: schemaObj(map[string]any{
				"id":            propStr("Application UUID"),
				"force_rebuild": propBool("Rebuild without cache"),
			}, "id"),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				id, err := argUUID(args, "id")
				if err != nil {
					return nil, err
				}
				return b.DeployApplication(ctx, id.String(), argBool(args, "force_rebuild"))
			},
		},
		{
			Name: "stop_application", Group: "core", Scope: scopeDeploy,
			Description: "Stop a running application.",
			InputSchema: schemaObj(map[string]any{"id": propStr("Application UUID")}, "id"),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				id, err := argUUID(args, "id")
				if err != nil {
					return nil, err
				}
				return b.StopApplication(ctx, id.String())
			},
		},
		{
			Name: "list_databases", Group: "core", Scope: scopeRead,
			Description: "List databases in the current team, optionally filtered by environment.",
			InputSchema: schemaObj(map[string]any{"environment_id": propStr("Environment UUID (optional)")}),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				return b.ListDatabases(ctx, argStr(args, "environment_id"))
			},
		},
		{
			Name: "list_services", Group: "core", Scope: scopeRead,
			Description: "List one-click / compose services in the current team.",
			InputSchema: schemaObj(nil),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				return b.ListServices(ctx)
			},
		},
		{
			Name: "deploy_service", Group: "core", Scope: scopeDeploy,
			Description: "Queue a deployment for a compose service.",
			InputSchema: schemaObj(map[string]any{"id": propStr("Service UUID")}, "id"),
			Handler: func(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
				id, err := argUUID(args, "id")
				if err != nil {
					return nil, err
				}
				return b.DeployService(ctx, id.String())
			},
		},
	}
}
