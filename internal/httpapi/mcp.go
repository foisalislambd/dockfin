package httpapi

import (
	"context"
	"fmt"

	"github.com/dockfin/dockfin/internal/redact"
	"github.com/dockfin/dockfin/internal/sshdial"
	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/worker"
	"github.com/google/uuid"
)

// mcpMaxItems bounds list results so an agent cannot pull an unbounded dump.
const mcpMaxItems = 100

// mcpBackend is the authenticated context one MCP request runs under:
// the team it is bound to, the user it acts as, and the scopes it was
// granted. Tool handlers receive it and must scope every store call to
// teamID (and honour project ACLs via scope/allowResource) — the central
// dispatch enforces scope/confirm/rate-limit/audit, not tenancy.
type mcpBackend struct {
	api    *API
	teamID uuid.UUID
	userID uuid.UUID

	// scopes granted to this request (MCP token scopes, or scopes mapped
	// from a session / REST API token on /api/v1/mcp).
	scopes []string
	// tokenID is the mcp_tokens row id when authenticated by MCP token,
	// uuid.Nil for session/API-token auth.
	tokenID uuid.UUID
	// instanceAdmin is re-checked at auth time; admin scope is stripped
	// when false.
	instanceAdmin bool
	// role is the user's current team role (owner/admin/member).
	role string
	// userEmail is carried for audit rows only.
	userEmail string
}

func (b *mcpBackend) ListServers(ctx context.Context) (any, error) {
	list, err := b.api.Store.ListServers(ctx, b.teamID)
	if err != nil {
		return nil, err
	}
	scope, err := b.scope(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(list))
	for i, s := range list {
		if i >= mcpMaxItems {
			break
		}
		row := map[string]any{
			"id": s.ID, "name": s.Name,
			"is_reachable": s.IsReachable, "is_usable": s.IsUsable,
			"proxy_type": s.ProxyType, "proxy_status": s.ProxyStatus,
		}
		if scope.Unrestricted {
			row["ip"] = s.IP
			row["port"] = s.Port
			row["user"] = s.UserName
		}
		out = append(out, row)
	}
	return map[string]any{"servers": out, "count": len(out)}, nil
}

func (b *mcpBackend) scope(ctx context.Context) (store.AccessScope, error) {
	if b.userID == uuid.Nil || b.teamID == uuid.Nil {
		// Fail closed: no authenticated identity, no access. (Internal
		// ACL helpers treat nil users as unrestricted; MCP must not.)
		return store.AccessScope{}, fmt.Errorf("unauthenticated")
	}
	return b.api.Store.MemberAccess(ctx, b.teamID, b.userID, "")
}

func (b *mcpBackend) ListProjects(ctx context.Context) (any, error) {
	list, err := b.api.Store.ListProjects(ctx, b.teamID)
	if err != nil {
		return nil, err
	}
	scope, err := b.scope(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(list))
	for _, p := range list {
		if !scope.Unrestricted {
			if _, ok := scope.Grants[p.ID]; !ok {
				continue
			}
		}
		if len(out) >= mcpMaxItems {
			break
		}
		out = append(out, map[string]any{"id": p.ID, "name": p.Name, "description": p.Description})
	}
	return map[string]any{"projects": out, "count": len(out)}, nil
}

func (b *mcpBackend) ListApplications(ctx context.Context) (any, error) {
	list, err := b.api.Store.ListApplications(ctx, b.teamID, nil)
	if err != nil {
		return nil, err
	}
	scope, err := b.scope(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(list))
	for _, a := range list {
		if !scope.Unrestricted {
			projectID, ok := scope.EnvProject[a.EnvironmentID]
			if !ok {
				continue
			}
			if _, granted := scope.Grants[projectID]; !granted {
				continue
			}
		}
		if len(out) >= mcpMaxItems {
			break
		}
		out = append(out, map[string]any{"id": a.ID, "name": a.Name, "status": a.Status, "build_pack": a.BuildPack, "fqdn": a.FQDN})
	}
	return map[string]any{"applications": out, "count": len(out)}, nil
}

func (b *mcpBackend) GetApplication(ctx context.Context, id string) (any, error) {
	appID, err := uuid.Parse(id)
	if err != nil {
		return nil, fmt.Errorf("invalid application id")
	}
	app, err := b.api.Store.GetApplication(ctx, b.teamID, appID)
	if err != nil {
		return nil, err
	}
	if err := b.api.allowResource(ctx, b.teamID, b.userID, "application", app.ID, false, false); err != nil {
		return nil, err
	}
	return map[string]any{
		"id": app.ID, "name": app.Name, "status": app.Status, "build_pack": app.BuildPack,
		"git_repository": redact.Secrets(app.GitRepository), "git_branch": app.GitBranch, "fqdn": app.FQDN,
		"environment_id": app.EnvironmentID, "destination_id": app.DestinationID,
	}, nil
}

func (b *mcpBackend) DeployApplication(ctx context.Context, id string, forceRebuild bool) (any, error) {
	appID, err := uuid.Parse(id)
	if err != nil {
		return nil, fmt.Errorf("invalid application id")
	}
	app, err := b.api.Store.GetApplication(ctx, b.teamID, appID)
	if err != nil {
		return nil, err
	}
	if err := b.api.allowResourceAction(ctx, b.teamID, b.userID, "application", app.ID, store.ActionDeploy); err != nil {
		return nil, err
	}
	if app.DestinationID == nil {
		return nil, fmt.Errorf("application has no destination")
	}
	dest, err := b.api.Store.GetDestination(ctx, b.teamID, *app.DestinationID)
	if err != nil {
		return nil, err
	}
	if b.api.Queue == nil {
		return nil, fmt.Errorf("deploy queue unavailable")
	}
	if msg, err := b.api.frozenDeployMessage(ctx, b.teamID, app.EnvironmentID); err != nil {
		return nil, err
	} else if msg != "" {
		return nil, fmt.Errorf("%s", msg)
	}
	limit, _ := b.api.Store.GetDeploymentQueueLimit(ctx, dest.ServerID)
	active, _ := b.api.Store.CountActiveDeployments(ctx, dest.ServerID)
	if active >= limit {
		return nil, fmt.Errorf("server deployment queue limit reached")
	}
	serverID := dest.ServerID
	dep, err := b.api.Store.CreateDeployment(ctx, b.teamID, appID, &serverID, "", "", forceRebuild, false, true, 0)
	if err != nil {
		return nil, err
	}
	if err := b.api.Queue.Enqueue(worker.DeployJob{DeploymentID: dep.ID, TeamID: b.teamID, ForceRebuild: forceRebuild}); err != nil {
		return nil, err
	}
	return map[string]any{"deployment_id": dep.ID, "application_id": appID, "status": "queued"}, nil
}

func (b *mcpBackend) StopApplication(ctx context.Context, id string) (any, error) {
	appID, err := uuid.Parse(id)
	if err != nil {
		return nil, fmt.Errorf("invalid application id")
	}
	app, err := b.api.Store.GetApplication(ctx, b.teamID, appID)
	if err != nil {
		return nil, err
	}
	if err := b.api.allowResourceAction(ctx, b.teamID, b.userID, "application", app.ID, store.ActionDeploy); err != nil {
		return nil, err
	}
	if app.DestinationID == nil {
		return nil, fmt.Errorf("application has no destination")
	}
	dest, err := b.api.Store.GetDestination(ctx, b.teamID, *app.DestinationID)
	if err != nil {
		return nil, err
	}
	if b.api.Queue == nil || b.api.Queue.SSH == nil {
		return nil, fmt.Errorf("ssh pool unavailable")
	}
	client, err := sshdial.DialClient(ctx, b.api.Store, b.api.Queue.SSH, b.teamID, dest.ServerID)
	if err != nil {
		return nil, err
	}
	cname := "dockfin-" + app.ID.String()
	_, _, _ = sshx.RunArgs(client, "docker", "stop", cname)
	_ = b.api.Store.UpdateApplicationStatus(ctx, app.ID, "exited")
	return map[string]any{"id": app.ID, "status": "exited"}, nil
}

func (b *mcpBackend) ListServices(ctx context.Context) (any, error) {
	list, err := b.api.Store.ListServices(ctx, b.teamID, nil)
	if err != nil {
		return nil, err
	}
	scope, err := b.scope(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(list))
	for _, s := range list {
		if !scope.Unrestricted {
			projectID, ok := scope.EnvProject[s.EnvironmentID]
			if !ok {
				continue
			}
			if _, granted := scope.Grants[projectID]; !granted {
				continue
			}
		}
		if len(out) >= mcpMaxItems {
			break
		}
		out = append(out, map[string]any{"id": s.ID, "name": s.Name, "status": s.Status, "service_type": s.ServiceType, "fqdn": s.FQDN})
	}
	return map[string]any{"services": out, "count": len(out)}, nil
}

func (b *mcpBackend) DeployService(ctx context.Context, id string) (any, error) {
	svcID, err := uuid.Parse(id)
	if err != nil {
		return nil, fmt.Errorf("invalid service id")
	}
	svc, err := b.api.Store.GetService(ctx, b.teamID, svcID)
	if err != nil {
		return nil, err
	}
	if err := b.api.allowResourceAction(ctx, b.teamID, b.userID, "service", svc.ID, store.ActionDeploy); err != nil {
		return nil, err
	}
	serverID, _, err := b.api.resolveServiceTarget(ctx, b.teamID, svc)
	if err != nil {
		return nil, err
	}
	if b.api.Queue == nil {
		return nil, fmt.Errorf("deploy queue unavailable")
	}
	if msg, err := b.api.frozenDeployMessage(ctx, b.teamID, svc.EnvironmentID); err != nil {
		return nil, err
	} else if msg != "" {
		return nil, fmt.Errorf("%s", msg)
	}
	sid := serverID
	dep, err := b.api.Store.CreateServiceDeployment(ctx, b.teamID, svcID, &sid, false, false, true)
	if err != nil {
		return nil, err
	}
	if err := b.api.Queue.Enqueue(worker.DeployJob{DeploymentID: dep.ID, TeamID: b.teamID}); err != nil {
		return nil, err
	}
	return map[string]any{"deployment_id": dep.ID, "service_id": svcID, "status": "queued"}, nil
}

func (b *mcpBackend) ListDatabases(ctx context.Context, environmentID string) (any, error) {
	var envID *uuid.UUID
	if environmentID != "" {
		id, err := uuid.Parse(environmentID)
		if err != nil {
			return nil, fmt.Errorf("invalid environment_id")
		}
		envID = &id
	}
	list, err := b.api.Store.ListDatabases(ctx, b.teamID, envID)
	if err != nil {
		return nil, err
	}
	scope, err := b.scope(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(list))
	for _, d := range list {
		if !scope.Unrestricted {
			projectID, ok := scope.EnvProject[d.EnvironmentID]
			if !ok {
				continue
			}
			if _, granted := scope.Grants[projectID]; !granted {
				continue
			}
		}
		if len(out) >= mcpMaxItems {
			break
		}
		out = append(out, map[string]any{
			"id": d.ID, "name": d.Name, "engine": d.Engine, "status": d.Status,
			"environment_id": d.EnvironmentID,
		})
	}
	return map[string]any{"databases": out, "count": len(out)}, nil
}
