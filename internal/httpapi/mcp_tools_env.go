package httpapi

// MCP bulk .env import/export. Import mirrors the HTTP API (manage grant,
// overwrite/skip, dry-run preview, values never echoed). Export returns
// plaintext, so it is admin-scoped and confirm-gated like a destructive
// tool; locked variables are excluded exactly as in the HTTP export.

import (
	"context"
	"fmt"
	"strings"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

func mcpToolsEnv() []mcpTool {
	target := map[string]any{
		"resource_type": propStr("application, database, service or shared"),
		"resource_id":   propStr("Resource UUID (not needed for shared)"),
		"scope_type":    propStr("Shared scope: team, project, environment or server (shared only)"),
		"scope_id":      propStr("Shared scope UUID (project/environment/server)"),
	}
	importProps := map[string]any{
		"content":      propStr("Dotenv text (KEY=value lines, max 256 KiB / 500 vars)"),
		"mode":         propStr("overwrite (default) or skip existing keys"),
		"dry_run":      propBool("Preview only: return diff counts/keys, write nothing"),
		"is_preview":   propBool("Preview-deployment variables (applications)"),
		"is_runtime":   propBool("Force runtime flag on imported vars"),
		"is_buildtime": propBool("Force buildtime flag (NEXT_PUBLIC_*/VITE_* are auto-marked buildtime when omitted)"),
	}
	for k, v := range target {
		importProps[k] = v
	}
	exportProps := map[string]any{
		"is_preview": propBool("Preview-deployment variables (applications)"),
		"confirm":    propBool("Must be true: export returns plaintext values"),
	}
	for k, v := range target {
		exportProps[k] = v
	}
	return []mcpTool{
		{Name: "import_env_vars", Group: "environment", Scope: scopeWrite,
			Description: "Bulk-import dotenv text into an application/database/service or shared env vars. Manage grant required. mode=overwrite|skip, dry_run previews the diff (counts + key names only, values never echoed). NEXT_PUBLIC_*/VITE_* keys are marked buildtime automatically; is_buildtime/is_runtime force the flags.",
			InputSchema: schemaObj(importProps, "resource_type", "content"),
			Handler:     mcpImportEnvVars},
		{Name: "export_env_vars", Group: "environment", Scope: scopeAdmin, Destructive: true,
			Description: "Export env vars as dotenv text with plaintext values (admin scope + confirm=true required). Locked variables are excluded.",
			InputSchema: schemaObj(exportProps, "resource_type", "confirm"),
			Handler:     mcpExportEnvVars},
	}
}

// mcpEnvTarget resolves + authorizes the import/export target.
func mcpEnvTarget(ctx context.Context, b *mcpBackend, args map[string]any) (resourceType string, resourceID uuid.UUID, scopeType string, scopeID *uuid.UUID, err error) {
	resourceType = strings.ToLower(argStr(args, "resource_type"))
	switch resourceType {
	case "application", "database", "service":
		resourceID, err = argUUID(args, "resource_id")
		if err != nil {
			return "", uuid.Nil, "", nil, err
		}
		// Existence in this team first, then the manage grant.
		switch resourceType {
		case "application":
			_, err = b.api.Store.GetApplication(ctx, b.teamID, resourceID)
		case "database":
			_, err = b.api.Store.GetDatabase(ctx, b.teamID, resourceID)
		case "service":
			_, err = b.api.Store.GetService(ctx, b.teamID, resourceID)
		}
		if err != nil {
			return "", uuid.Nil, "", nil, err
		}
		if err := b.mcpAppsAllowManage(ctx, resourceType, resourceID); err != nil {
			return "", uuid.Nil, "", nil, err
		}
		return resourceType, resourceID, "", nil, nil
	case "shared":
		scopeType = strings.ToLower(argStr(args, "scope_type"))
		if scopeType == "" {
			scopeType = "team"
		}
		if raw := argStr(args, "scope_id"); raw != "" {
			id, perr := uuid.Parse(raw)
			if perr != nil {
				return "", uuid.Nil, "", nil, fmt.Errorf("scope_id must be a UUID")
			}
			scopeID = &id
		}
		// Mirror authorizeSharedEnv: team/server scopes need an
		// unrestricted member; project/environment need a manage grant.
		switch scopeType {
		case "team":
			if scopeID != nil {
				return "", uuid.Nil, "", nil, store.ErrNotFound
			}
			unrestricted, uerr := b.mcpAppsUnrestricted(ctx)
			if uerr != nil || !unrestricted {
				return "", uuid.Nil, "", nil, store.ErrNotFound
			}
		case "server":
			if scopeID == nil {
				return "", uuid.Nil, "", nil, store.ErrNotFound
			}
			if _, gerr := b.api.Store.GetServer(ctx, b.teamID, *scopeID); gerr != nil {
				return "", uuid.Nil, "", nil, gerr
			}
			unrestricted, uerr := b.mcpAppsUnrestricted(ctx)
			if uerr != nil || !unrestricted {
				return "", uuid.Nil, "", nil, store.ErrNotFound
			}
		case "project", "environment":
			if scopeID == nil {
				return "", uuid.Nil, "", nil, store.ErrNotFound
			}
			if err := b.mcpAppsAllowManage(ctx, scopeType, *scopeID); err != nil {
				return "", uuid.Nil, "", nil, err
			}
		default:
			return "", uuid.Nil, "", nil, store.ErrNotFound
		}
		return resourceType, uuid.Nil, scopeType, scopeID, nil
	default:
		return "", uuid.Nil, "", nil, fmt.Errorf("resource_type must be application, database, service or shared")
	}
}

func mcpImportEnvVars(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	resourceType, resourceID, scopeType, scopeID, err := mcpEnvTarget(ctx, b, args)
	if err != nil {
		return nil, err
	}
	content := mcpAppsRawStr(args, "content")
	if content == "" {
		return nil, fmt.Errorf("content required")
	}
	if len(content) > maxEnvImportBytes {
		return nil, fmt.Errorf("env content too large (max %d KiB)", maxEnvImportBytes>>10)
	}
	var opts envImportOptions
	if mcpAppsHas(args, "is_runtime") {
		v := argBool(args, "is_runtime")
		opts.Runtime = &v
	}
	if mcpAppsHas(args, "is_buildtime") {
		v := argBool(args, "is_buildtime")
		opts.Buildtime = &v
	}
	if resourceType == "shared" {
		return b.api.importSharedEnvVars(ctx, b.teamID, scopeType, scopeID, content, argStr(args, "mode"), argBool(args, "dry_run"))
	}
	return b.api.importEnvVars(ctx, b.teamID, resourceType, resourceID, content, argStr(args, "mode"),
		argBool(args, "dry_run"), argBool(args, "is_preview"), opts)
}

func mcpExportEnvVars(ctx context.Context, b *mcpBackend, args map[string]any) (any, error) {
	resourceType, resourceID, scopeType, scopeID, err := mcpEnvTarget(ctx, b, args)
	if err != nil {
		return nil, err
	}
	if resourceType == "shared" {
		content, count, err := b.api.exportSharedEnvVars(ctx, b.teamID, scopeType, scopeID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"content": content, "count": count, "locked_skipped": 0}, nil
	}
	content, count, locked, err := b.api.exportEnvVars(ctx, b.teamID, resourceType, resourceID, argBool(args, "is_preview"))
	if err != nil {
		return nil, err
	}
	return map[string]any{"content": content, "count": count, "locked_skipped": locked}, nil
}
