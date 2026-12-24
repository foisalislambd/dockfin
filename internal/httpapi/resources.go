package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/crypto"
	"github.com/dockfin/dockfin/internal/database"
	"github.com/dockfin/dockfin/internal/git"
	"github.com/dockfin/dockfin/internal/proxy"
	"github.com/dockfin/dockfin/internal/services"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/worker"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) handleListProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := a.Store.ListProjects(r.Context(), currentTeamID(r))
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	scoped := a.scopedProjects(r, projects)
	if scoped == nil {
		scoped = []store.Project{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": scoped})
}

func (a *API) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	if !a.unrestrictedMember(r) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	var body struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Name == "" {
		writeError(w, http.StatusBadRequest, "name required")
		return
	}
	p, env, err := a.Store.CreateProject(r.Context(), currentTeamID(r), body.Name, body.Description)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"project": p, "environment": env})
}

func (a *API) handleGetProject(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "projectID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	p, err := a.Store.GetProject(r.Context(), currentTeamID(r), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (a *API) handleUpdateProject(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "projectID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Name == "" {
		writeError(w, http.StatusBadRequest, "name required")
		return
	}
	p, err := a.Store.UpdateProject(r.Context(), currentTeamID(r), id, body.Name, body.Description)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (a *API) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "projectID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	teamID := currentTeamID(r)
	p, err := a.Store.GetProject(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if _, ok := a.authorizeDestructiveAction(w, r, p.Name, false); !ok {
		return
	}
	// Capture environment ids before the delete cascades them away so
	// their internal networks can be removed from team servers.
	var envIDs []uuid.UUID
	if envs, err := a.Store.ListEnvironments(r.Context(), teamID, id); err == nil {
		for _, env := range envs {
			envIDs = append(envIDs, env.ID)
		}
	}
	if err := a.Store.DeleteProject(r.Context(), teamID, id); err != nil {
		mapStoreErr(w, err)
		return
	}
	a.removeEnvironmentNetworksBestEffort(teamID, envIDs)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *API) handleListEnvironments(w http.ResponseWriter, r *http.Request) {
	pid, err := uuid.Parse(chi.URLParam(r, "projectID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	envs, err := a.Store.ListEnvironments(r.Context(), currentTeamID(r), pid)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"environments": envs})
}

func (a *API) handleCreateEnvironment(w http.ResponseWriter, r *http.Request) {
	pid, err := uuid.Parse(chi.URLParam(r, "projectID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Name == "" {
		writeError(w, http.StatusBadRequest, "name required")
		return
	}
	env, err := a.Store.CreateEnvironment(r.Context(), currentTeamID(r), pid, body.Name, body.Description)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, env)
}

func (a *API) handleGetEnvironment(w http.ResponseWriter, r *http.Request) {
	pid, err := uuid.Parse(chi.URLParam(r, "projectID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	eid, err := uuid.Parse(chi.URLParam(r, "envID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid environment id")
		return
	}
	env, err := a.Store.GetEnvironment(r.Context(), currentTeamID(r), eid)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if env.ProjectID != pid {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, env)
}

func (a *API) handleGetEnvironmentByID(w http.ResponseWriter, r *http.Request) {
	eid, err := uuid.Parse(chi.URLParam(r, "envID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid environment id")
		return
	}
	env, err := a.Store.GetEnvironment(r.Context(), currentTeamID(r), eid)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, env)
}

func (a *API) handleUpdateEnvironment(w http.ResponseWriter, r *http.Request) {
	pid, err := uuid.Parse(chi.URLParam(r, "projectID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	eid, err := uuid.Parse(chi.URLParam(r, "envID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid environment id")
		return
	}
	var body struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Name == "" {
		writeError(w, http.StatusBadRequest, "name required")
		return
	}
	env, err := a.Store.UpdateEnvironment(r.Context(), currentTeamID(r), pid, eid, body.Name, body.Description)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, env)
}

// environmentNetworkName returns the per-environment internal Docker
// network for an environment id, or "" for the nil id (legacy rows /
// fixtures) so callers keep shared-network wiring instead of grouping
// unrelated resources on a nil-uuid network.
func environmentNetworkName(envID uuid.UUID) string {
	if envID == uuid.Nil {
		return ""
	}
	return proxy.EnvironmentNetworkName(envID.String())
}

// removeEnvironmentNetworksBestEffort removes the per-environment
// internal networks of deleted environments from every team server, in
// the background. Environment/project deletion requires the environment
// to be empty, so by then nothing records which servers it had resources
// on; sweeping all team servers is the only way to find the networks.
// Best-effort by design: an unreachable host or a network with containers
// still attached simply leaves an empty bridge behind for operator
// cleanup (docker network prune), so failures never fail the delete.
func (a *API) removeEnvironmentNetworksBestEffort(teamID uuid.UUID, envIDs []uuid.UUID) {
	if a.Store == nil || len(envIDs) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		servers, err := a.Store.ListServers(ctx, teamID)
		if err != nil {
			return
		}
		for _, srv := range servers {
			dialCtx, dialCancel := context.WithTimeout(ctx, 15*time.Second)
			client, err := a.dialServerTeam(dialCtx, teamID, srv.ID)
			dialCancel()
			if err != nil {
				continue
			}
			for _, envID := range envIDs {
				proxy.RemoveEnvironmentNetwork(client, envID.String())
			}
		}
	}()
}

func (a *API) handleDeleteEnvironment(w http.ResponseWriter, r *http.Request) {
	pid, err := uuid.Parse(chi.URLParam(r, "projectID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	eid, err := uuid.Parse(chi.URLParam(r, "envID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid environment id")
		return
	}
	teamID := currentTeamID(r)
	env, err := a.Store.GetEnvironment(r.Context(), teamID, eid)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if env.ProjectID != pid {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if _, ok := a.authorizeDestructiveAction(w, r, env.Name, false); !ok {
		return
	}
	if err := a.Store.DeleteEnvironment(r.Context(), teamID, pid, eid); err != nil {
		mapStoreErr(w, err)
		return
	}
	a.removeEnvironmentNetworksBestEffort(teamID, []uuid.UUID{eid})
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *API) handleListApplications(w http.ResponseWriter, r *http.Request) {
	var envID *uuid.UUID
	if s := r.URL.Query().Get("environment_id"); s != "" {
		id, err := uuid.Parse(s)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid environment_id")
			return
		}
		envID = &id
	}
	apps, err := a.Store.ListApplications(r.Context(), currentTeamID(r), envID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	keep, err := a.envAllowed(r)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	filtered := apps[:0]
	for _, app := range apps {
		if keep(app.EnvironmentID) {
			app.DockerCompose = ""
			filtered = append(filtered, app)
		}
	}
	if filtered == nil {
		filtered = []store.Application{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"applications": filtered})
}

func (a *API) handleCreateApplication(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EnvironmentID           string `json:"environment_id"`
		DestinationID           string `json:"destination_id"`
		Name                    string `json:"name"`
		Description             string `json:"description"`
		FQDN                    string `json:"fqdn"`
		BuildPack               string `json:"build_pack"`
		GitRepository           string `json:"git_repository"`
		GitBranch               string `json:"git_branch"`
		GitSourceID             string `json:"git_source_id"`
		PrivateKeyID            string `json:"private_key_id"`
		Dockerfile              string `json:"dockerfile"`
		DockerfileLocation      string `json:"dockerfile_location"`
		DockerComposeLocation   string `json:"docker_compose_location"`
		BaseDirectory           string `json:"base_directory"`
		DockerRegistryImageName string `json:"docker_registry_image_name"`
		DockerRegistryImageTag  string `json:"docker_registry_image_tag"`
		PortsExposes            string `json:"ports_exposes"`
		ComposePrepare          *bool  `json:"compose_prepare"`
		DockerComposeRaw        string `json:"docker_compose_raw"`
		// When non-nil (including empty), only these env vars are seeded — Dockerfile
		// ENV auto-parse is skipped so the UI can clear vars intentionally.
		EnvironmentVariables *[]struct {
			Key         string `json:"key"`
			Value       string `json:"value"`
			IsRuntime   *bool  `json:"is_runtime"`
			IsBuildtime *bool  `json:"is_buildtime"`
		} `json:"environment_variables"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	envID, err := uuid.Parse(body.EnvironmentID)
	if err != nil || body.Name == "" {
		writeError(w, http.StatusBadRequest, "environment_id and name required")
		return
	}
	if body.BuildPack == "" {
		body.BuildPack = "dockerfile"
	}
	// Nixpacks was removed; map legacy clients to Railpack.
	if body.BuildPack == "nixpacks" {
		body.BuildPack = "railpack"
	}
	if body.GitBranch == "" {
		body.GitBranch = "main"
	}
	if body.DockerfileLocation == "" {
		body.DockerfileLocation = "/Dockerfile"
	}
	body.Dockerfile = strings.TrimSpace(body.Dockerfile)
	// Coolify SimpleDockerfile: inline content, no Git required.
	if body.BuildPack == "dockerfile" && body.Dockerfile != "" {
		body.GitRepository = ""
		if body.PortsExposes == "" {
			if p := services.PortFromDockerfile(body.Dockerfile); p > 0 {
				body.PortsExposes = strconv.Itoa(p)
			}
		}
	}
	body.BaseDirectory = strings.TrimSpace(body.BaseDirectory)
	if body.BaseDirectory == "" {
		body.BaseDirectory = "/"
	}
	if strings.Contains(body.BaseDirectory, "..") {
		writeError(w, http.StatusBadRequest, "invalid base_directory")
		return
	}
	if body.DockerComposeLocation == "" {
		// Empty = auto-detect on deploy / via detect-compose API.
		body.DockerComposeLocation = ""
	} else {
		body.DockerComposeLocation = services.NormalizeComposeLocation(body.DockerComposeLocation)
	}
	if body.PortsExposes == "" && body.BuildPack != "dockercompose" {
		body.PortsExposes = "3000"
	}
	if body.FQDN != "" && !isValidHostnameList(body.FQDN) {
		writeError(w, http.StatusBadRequest, "invalid fqdn")
		return
	}
	body.FQDN = proxy.NormalizeDomains(body.FQDN)
	if !a.checkDomainClaim(w, r, body.FQDN, "application", uuid.Nil) {
		return
	}
	teamID := currentTeamID(r)
	if _, err := a.Store.GetEnvironment(r.Context(), teamID, envID); err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.requireResourceAccess(r, "environment", envID, true, false); err != nil {
		mapStoreErr(w, err)
		return
	}
	app := &store.Application{
		TeamID:                  teamID,
		EnvironmentID:           envID,
		Name:                    body.Name,
		Description:             body.Description,
		FQDN:                    body.FQDN,
		BuildPack:               body.BuildPack,
		GitRepository:           body.GitRepository,
		GitBranch:               body.GitBranch,
		Dockerfile:              body.Dockerfile,
		DockerfileLocation:      body.DockerfileLocation,
		DockerComposeLocation:   body.DockerComposeLocation,
		DockerRegistryImageName: body.DockerRegistryImageName,
		DockerRegistryImageTag:  body.DockerRegistryImageTag,
		PortsExposes:            body.PortsExposes,
		BaseDirectory:           body.BaseDirectory,
		ComposePrepare:          true,
		DockerComposeRaw:        strings.TrimSpace(body.DockerComposeRaw),
	}
	// Empty compose (no Git): pasted raw YAML is enough for dockercompose pack.
	if app.BuildPack == "dockercompose" && app.DockerComposeRaw != "" {
		app.GitRepository = strings.TrimSpace(app.GitRepository)
	}
	if body.ComposePrepare != nil {
		app.ComposePrepare = *body.ComposePrepare
	}
	if body.GitSourceID != "" {
		id, err := uuid.Parse(body.GitSourceID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid git_source_id")
			return
		}
		if _, err := a.Store.GetGitSource(r.Context(), teamID, id); err != nil {
			mapStoreErr(w, err)
			return
		}
		app.GitSourceID = &id
	}
	if body.PrivateKeyID != "" {
		id, err := uuid.Parse(body.PrivateKeyID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid private_key_id")
			return
		}
		if _, err := a.Store.GetPrivateKey(r.Context(), teamID, id); err != nil {
			mapStoreErr(w, err)
			return
		}
		app.PrivateKeyID = &id
	}
	if body.DestinationID != "" {
		id, err := uuid.Parse(body.DestinationID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid destination_id")
			return
		}
		if _, err := a.Store.GetDestination(r.Context(), teamID, id); err != nil {
			mapStoreErr(w, err)
			return
		}
		app.DestinationID = &id
	}
	created, err := a.Store.CreateApplication(r.Context(), app)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	// Atomic domain claim (backstop behind checkDomainClaim). On conflict
	// another resource won the host concurrently: roll back the new app
	// rather than leaving two resources serving the same FQDN.
	if !a.claimDomains(w, r, teamID, "application", created.ID, created.FQDN) {
		_ = a.Store.DeleteApplication(r.Context(), teamID, created.ID)
		return
	}
	if raw := strings.TrimSpace(body.DockerComposeRaw); raw != "" {
		created.DockerComposeRaw = raw
		if err := a.Store.UpdateApplication(r.Context(), created); err != nil {
			mapStoreErr(w, err)
			return
		}
	}
	// Seed env vars. If the client sent environment_variables (even []), honor that
	// list only. Otherwise auto-parse ENV from inline Dockerfile content.
	envSeed := map[string]store.UpsertEnvVarInput{}
	if body.EnvironmentVariables != nil {
		for _, ev := range *body.EnvironmentVariables {
			key := strings.TrimSpace(ev.Key)
			if key == "" {
				continue
			}
			runtime, buildtime := true, isPublicBuildEnvKey(key)
			if ev.IsRuntime != nil {
				runtime = *ev.IsRuntime
			}
			if ev.IsBuildtime != nil {
				buildtime = *ev.IsBuildtime
			}
			envSeed[key] = store.UpsertEnvVarInput{
				Key: key, Value: ev.Value, Runtime: runtime, Buildtime: buildtime,
			}
		}
	} else if created.Dockerfile != "" {
		for k, v := range services.EnvFromDockerfile(created.Dockerfile) {
			envSeed[k] = store.UpsertEnvVarInput{Key: k, Value: v, Runtime: true, Buildtime: isPublicBuildEnvKey(k)}
		}
	}
	for _, in := range envSeed {
		if _, err := a.Store.UpsertEnvVar(r.Context(), teamID, "application", created.ID, in); err != nil {
			// Non-fatal: app exists; user can fix env in UI.
			continue
		}
	}
	// Coolify: dockercompose apps load compose on create so Environment Variables
	// populate from ${VAR} / SERVICE_* without a separate Load click.
	if created.BuildPack == "dockercompose" && strings.TrimSpace(created.GitRepository) != "" {
		if _, err := a.loadApplicationCompose(r, teamID, created); err == nil {
			if fresh, err := a.Store.GetApplication(r.Context(), teamID, created.ID); err == nil {
				created = fresh
			}
		}
		// Non-fatal if clone/load fails (private repo / wrong branch) — user can Load Compose later.
	}
	// Always mint a webhook secret so production webhooks are never open by default.
	webhookSecret := ""
	if secret, err := crypto.RandomToken(24); err == nil {
		if err := a.Store.SetWebhookSecret(r.Context(), teamID, created.ID, secret); err == nil {
			webhookSecret = secret
		}
	}
	// Auto-assign free sslip.io/nip.io domain when FQDN left empty.
	if created.FQDN == "" && created.DestinationID != nil {
		if srv, err := a.resolveServerForDomain(r.Context(), created.TeamID, nil, created.DestinationID); err == nil {
			if fqdn := generateResourceFQDN(created.Name, created.ID, srv); fqdn != "" {
				created.FQDN = proxy.NormalizeDomains(fqdn)
				if err := a.Store.UpdateApplication(r.Context(), created); err != nil {
					mapStoreErr(w, err)
					return
				}
				if err := a.claimDomainsErr(r.Context(), teamID, "application", created.ID, created.FQDN); err != nil {
					// Auto-assigned domain lost a claim race: keep the
					// app, drop the domain instead of failing creation.
					created.FQDN = ""
					_ = a.Store.UpdateApplication(r.Context(), created)
					_ = a.claimDomainsErr(r.Context(), teamID, "application", created.ID, "")
				}
			}
		}
	}
	warnings := a.syncApplicationDNS(r.Context(), created)
	if webhookSecret != "" {
		writeJSON(w, http.StatusCreated, attachDNSWarnings(appWithWebhookSecret(created, webhookSecret), warnings))
		return
	}
	writeJSON(w, http.StatusCreated, attachDNSWarnings(created, warnings))
}

func appWithWebhookSecret(app *store.Application, secret string) map[string]any {
	out := appWithLinks(app)
	out["webhook_secret"] = secret
	return out
}

func (a *API) handleGetApplication(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "appID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	app, err := a.Store.GetApplication(r.Context(), currentTeamID(r), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.requireManageAccess(r, "application", id); err != nil {
		cp := *app
		cp.DockerCompose = ""
		app = &cp
	}
	writeJSON(w, http.StatusOK, appWithLinks(app))
}

func appWithLinks(app *store.Application) map[string]any {
	out := enrichApplicationCompose(app)
	out["links"] = proxy.CollectLinks(app.FQDN, "")
	return out
}

func (a *API) handleDeleteApplication(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "appID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	teamID := currentTeamID(r)
	app, err := a.Store.GetApplication(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	opts, ok := a.authorizeDestructiveAction(w, r, app.Name, true)
	if !ok {
		return
	}
	if refuseWhileBusy(w, app.Status) {
		return
	}
	job, err := a.scheduleDelete(r.Context(), teamID, "application", id, opts, uuid.Nil, 0)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job, "status": "deleting"})
}

func (a *API) handleDeployApplication(w http.ResponseWriter, r *http.Request) {
	appID, err := uuid.Parse(chi.URLParam(r, "appID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body struct {
		ForceRebuild   bool   `json:"force_rebuild"`
		CommitSHA      string `json:"commit_sha"`
		OverrideFreeze bool   `json:"override_freeze"`
	}
	if err := decodeJSONOptional(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	teamID := currentTeamID(r)
	app, err := a.Store.GetApplication(r.Context(), teamID, appID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if refuseWhileBusy(w, app.Status) {
		return
	}
	if a.stopIfFrozen(w, r, app.EnvironmentID, body.OverrideFreeze) {
		return
	}
	if app.DestinationID == nil {
		writeError(w, http.StatusBadRequest, "application has no destination")
		return
	}
	var serverID *uuid.UUID
	dest, err := a.Store.GetDestination(r.Context(), teamID, *app.DestinationID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	serverID = &dest.ServerID
	limit, _ := a.Store.GetDeploymentQueueLimit(r.Context(), dest.ServerID)
	active, _ := a.Store.CountActiveDeployments(r.Context(), dest.ServerID)
	if active >= limit {
		writeError(w, http.StatusTooManyRequests, "server deployment queue limit reached")
		return
	}
	dep, err := a.Store.CreateDeployment(r.Context(), teamID, appID, serverID, body.CommitSHA, "", body.ForceRebuild, false, true, 0)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.Queue.Enqueue(worker.DeployJob{DeploymentID: dep.ID, TeamID: teamID, ForceRebuild: body.ForceRebuild}); err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, dep)
}

func (a *API) handleListDeployments(w http.ResponseWriter, r *http.Request) {
	appID, err := uuid.Parse(chi.URLParam(r, "appID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	deps, err := a.Store.ListDeployments(r.Context(), currentTeamID(r), appID, 50)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deployments": deps})
}

func (a *API) handleGetDeployment(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "deploymentID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	dep, err := a.Store.GetDeployment(r.Context(), currentTeamID(r), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, dep)
}

func (a *API) handleDeploymentLogStream(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "deploymentID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	dep, err := a.Store.GetDeployment(r.Context(), currentTeamID(r), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok || a.Hub == nil {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	for _, payload := range deploymentLogPayloads(dep.Logs) {
		writeSSE(w, flusher, payload)
	}
	snap, _ := json.Marshal(map[string]any{
		"type":   "status",
		"status": dep.Status,
		"stage":  dep.CurrentStage,
		"error":  dep.ErrorMessage,
		"line":   statusLine(dep.Status, dep.ErrorMessage),
	})
	writeSSE(w, flusher, snap)

	ch := a.Hub.Subscribe(id)
	defer a.Hub.Unsubscribe(id, ch)
	notify := r.Context().Done()
	for {
		select {
		case <-notify:
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			writeSSE(w, flusher, msg)
		}
	}
}

func writeSSE(w http.ResponseWriter, flusher http.Flusher, payload []byte) {
	_, _ = w.Write([]byte("data: "))
	_, _ = w.Write(payload)
	_, _ = w.Write([]byte("\n\n"))
	flusher.Flush()
}

func statusLine(status, errMsg string) string {
	if strings.TrimSpace(errMsg) == "" {
		return "status: " + status
	}
	return "status: " + status + " — " + errMsg
}

func deploymentLogPayloads(raw json.RawMessage) [][]byte {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil
	}
	out := make([][]byte, 0, len(entries))
	for _, entry := range entries {
		out = append(out, []byte(entry))
	}
	return out
}

func (a *API) handleGitWebhook(w http.ResponseWriter, r *http.Request) {
	appID, err := uuid.Parse(chi.URLParam(r, "appID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	body, err := git.ReadBody(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "read body")
		return
	}
	if err := a.verifyWebhookAuth(r, appID, body); err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	provider := detectWebhookProvider(r, r.URL.Query().Get("provider"))
	event, err := git.ParseWebhook(provider, r, body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if event.Action == "ping" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "pong"})
		return
	}
	app, err := a.Store.GetApplicationByID(r.Context(), appID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	res := a.processWebhookEvent(r.Context(), app, event)
	status := http.StatusOK
	switch res.Status {
	case "success":
		status = http.StatusAccepted
	case "failed":
		// Queue pressure / store errors — 503 so providers may retry transient failures.
		if strings.Contains(strings.ToLower(res.Message), "queue") {
			status = http.StatusServiceUnavailable
		} else {
			status = http.StatusBadRequest
		}
	}
	out := map[string]any{
		"status":  res.Status,
		"message": res.Message,
		"commit":  res.Commit,
	}
	if res.DeploymentID != nil {
		out["deployment_id"] = *res.DeploymentID
	}
	if res.PreviewID != nil {
		out["preview_id"] = *res.PreviewID
		out["preview_fqdn"] = res.PreviewFQDN
	}
	writeJSON(w, status, out)
}

func (a *API) handleListDatabases(w http.ResponseWriter, r *http.Request) {
	var envID *uuid.UUID
	if s := r.URL.Query().Get("environment_id"); s != "" {
		id, err := uuid.Parse(s)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid environment_id")
			return
		}
		envID = &id
	}
	dbs, err := a.Store.ListDatabases(r.Context(), currentTeamID(r), envID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	keepDB, err := a.envAllowed(r)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	filteredDB := dbs[:0]
	for _, db := range dbs {
		if keepDB(db.EnvironmentID) {
			filteredDB = append(filteredDB, db)
		}
	}
	if filteredDB == nil {
		filteredDB = []store.Database{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"databases": filteredDB})
}

func (a *API) handleCreateDatabase(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EnvironmentID string          `json:"environment_id"`
		DestinationID string          `json:"destination_id"`
		Name          string          `json:"name"`
		Description   string          `json:"description"`
		Engine        string          `json:"engine"`
		Image         string          `json:"image"`
		IsPublic      bool            `json:"is_public"`
		PublicPort    *int            `json:"public_port"`
		EngineConfig  json.RawMessage `json:"engine_config"`
		Password      string          `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	envID, err := uuid.Parse(body.EnvironmentID)
	if err != nil || body.Name == "" || body.Engine == "" {
		writeError(w, http.StatusBadRequest, "environment_id, name, engine required")
		return
	}
	switch body.Engine {
	case "postgresql", "mysql", "mariadb", "mongodb", "redis", "keydb", "dragonfly", "clickhouse", "sqlite":
	default:
		writeError(w, http.StatusBadRequest, "unsupported engine")
		return
	}
	if body.PublicPort != nil && (*body.PublicPort < 1024 || *body.PublicPort > 65535) {
		writeError(w, http.StatusBadRequest, "public_port must be between 1024 and 65535")
		return
	}
	if body.Password != "" && len(body.Password) < 8 {
		writeError(w, http.StatusBadRequest, "password must be at least 8 characters")
		return
	}
	if img := strings.TrimSpace(body.Image); img != "" {
		if len(img) > 255 || strings.ContainsAny(img, " \t\n\r;|&$`\"'<>") {
			writeError(w, http.StatusBadRequest, "invalid image")
			return
		}
		body.Image = img
	}
	teamID := currentTeamID(r)
	if _, err := a.Store.GetEnvironment(r.Context(), teamID, envID); err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.requireResourceAccess(r, "environment", envID, true, false); err != nil {
		mapStoreErr(w, err)
		return
	}
	if body.Engine == "sqlite" {
		if body.IsPublic {
			writeError(w, http.StatusBadRequest, "sqlite is a file and is not published on a port")
			return
		}
		files, err := database.NormalizeSqliteDatabases("")
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if len(body.EngineConfig) > 0 && string(body.EngineConfig) != "null" {
			var cfg struct {
				Databases string `json:"sqlite_databases"`
			}
			if err := json.Unmarshal(body.EngineConfig, &cfg); err != nil {
				writeError(w, http.StatusBadRequest, "invalid engine_config")
				return
			}
			files, err = database.NormalizeSqliteDatabases(cfg.Databases)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		body.EngineConfig, _ = json.Marshal(map[string]string{"sqlite_databases": files})
		body.Password = ""
	} else if body.Password == "" {
		pw, err := crypto.RandomToken(12)
		if err != nil {
			mapStoreErr(w, err)
			return
		}
		body.Password = pw
	}
	creds, _ := json.Marshal(map[string]string{"password": body.Password})
	enc, err := a.Store.Box.Encrypt(creds)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	db := &store.Database{
		TeamID: teamID, EnvironmentID: envID, Name: body.Name, Description: body.Description,
		Engine: body.Engine, Image: body.Image, IsPublic: body.IsPublic, PublicPort: body.PublicPort, EngineConfig: body.EngineConfig,
	}
	if body.DestinationID != "" {
		id, err := uuid.Parse(body.DestinationID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid destination_id")
			return
		}
		if _, err := a.Store.GetDestination(r.Context(), teamID, id); err != nil {
			mapStoreErr(w, err)
			return
		}
		db.DestinationID = &id
	}
	created, err := a.Store.CreateDatabase(r.Context(), db, enc)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	out := map[string]any{"database": created}
	if body.Engine != "sqlite" {
		out["password"] = body.Password
	}
	writeJSON(w, http.StatusCreated, out)
}

func isValidHostnameList(fqdn string) bool {
	for _, part := range proxy.SplitDomainEntries(fqdn) {
		if proxy.NormalizeDomainEntry(part) == "" {
			return false
		}
		h := proxy.HostFromDomainEntry(part)
		if h == "" || strings.ContainsAny(h, "`'\" \t\n\\") || git.BlockedFetchHost(h) {
			return false
		}
		if len(h) > 253 {
			return false
		}
		for _, label := range strings.Split(h, ".") {
			if label == "" || len(label) > 63 {
				return false
			}
			for i, r := range label {
				ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-'
				if !ok || (r == '-' && (i == 0 || i == len(label)-1)) {
					return false
				}
			}
		}
	}
	return len(proxy.SplitDomainEntries(fqdn)) > 0 || strings.TrimSpace(fqdn) == ""
}

func (a *API) handleGetDatabase(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "dbID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	db, err := a.Store.GetDatabase(r.Context(), currentTeamID(r), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, db)
}

func (a *API) handleUpdateDatabase(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "dbID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body struct {
		Name            *string         `json:"name"`
		Description     *string         `json:"description"`
		Image           *string         `json:"image"`
		IsPublic        *bool           `json:"is_public"`
		PublicPort      json.RawMessage `json:"public_port"`
		EnableSSL       *bool           `json:"enable_ssl"`
		DestinationID   *string         `json:"destination_id"`
		SqliteDatabases *string         `json:"sqlite_databases"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	teamID := currentTeamID(r)
	in := store.UpdateDatabaseInput{
		Name:        body.Name,
		Description: body.Description,
		Image:       body.Image,
		IsPublic:    body.IsPublic,
		EnableSSL:   body.EnableSSL,
	}
	if body.PublicPort != nil {
		raw := bytes.TrimSpace(body.PublicPort)
		if string(raw) == "null" {
			var nilPort *int
			in.PublicPort = &nilPort
		} else {
			var p int
			if err := json.Unmarshal(raw, &p); err != nil {
				writeError(w, http.StatusBadRequest, "invalid public_port")
				return
			}
			if p <= 0 || p > 65535 {
				writeError(w, http.StatusBadRequest, "public_port must be 1-65535")
				return
			}
			pp := &p
			in.PublicPort = &pp
		}
	}
	current, err := a.Store.GetDatabase(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if current.Engine == "sqlite" && body.IsPublic != nil && *body.IsPublic {
		writeError(w, http.StatusBadRequest, "sqlite is a file and is not published on a port")
		return
	}
	if body.SqliteDatabases != nil {
		if current.Engine != "sqlite" {
			writeError(w, http.StatusBadRequest, "sqlite_databases is only for sqlite")
			return
		}
		files, err := database.NormalizeSqliteDatabases(*body.SqliteDatabases)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		in.SqliteDatabases = &files
	}
	if body.EnableSSL != nil && *body.EnableSSL {
		current, err := a.Store.GetDatabase(r.Context(), teamID, id)
		if err != nil {
			mapStoreErr(w, err)
			return
		}
		if !database.SSLSupported(current.Engine) {
			writeError(w, http.StatusBadRequest, "ssl is not supported for "+current.Engine)
			return
		}
	}
	if body.DestinationID != nil {
		raw := strings.TrimSpace(*body.DestinationID)
		if raw == "" {
			var nilID *uuid.UUID
			in.DestinationID = &nilID
		} else {
			did, err := uuid.Parse(raw)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid destination_id")
				return
			}
			if _, err := a.Store.GetDestination(r.Context(), teamID, did); err != nil {
				mapStoreErr(w, err)
				return
			}
			ptr := &did
			in.DestinationID = &ptr
		}
	}
	db, err := a.Store.UpdateDatabase(r.Context(), teamID, id, in)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if body.EnableSSL != nil && !*body.EnableSSL {
		_ = a.Store.DeleteResourceCertificate(r.Context(), teamID, "database", id)
	}
	writeJSON(w, http.StatusOK, db)
}

func (a *API) handleStartDatabase(w http.ResponseWriter, r *http.Request) {
	a.queueResourcePower(w, r, "database", "dbID", "start", "starting", "running")
}

func (a *API) databaseEnv(ctx context.Context, teamID uuid.UUID, db *store.Database, serverID uuid.UUID) ([]string, error) {
	var projectID *uuid.UUID
	envID := db.EnvironmentID
	if env, err := a.Store.GetEnvironment(ctx, teamID, db.EnvironmentID); err == nil {
		projectID = &env.ProjectID
	}
	m, err := a.Store.ResolvedEnvMap(ctx, teamID, "database", db.ID, projectID, &envID, &serverID)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	args := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		args = append(args, "-e", k+"="+m[k])
	}
	return args, nil
}

func (a *API) handleStopDatabase(w http.ResponseWriter, r *http.Request) {
	a.queueResourcePower(w, r, "database", "dbID", "stop", "stopping", "exited")
}

func (a *API) handleDeleteDatabase(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "dbID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	teamID := currentTeamID(r)
	db, err := a.Store.GetDatabase(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	opts, ok := a.authorizeDestructiveAction(w, r, db.Name, true)
	if !ok {
		return
	}
	if refuseWhileBusy(w, db.Status) {
		return
	}
	job, err := a.scheduleDelete(r.Context(), teamID, "database", id, opts, uuid.Nil, 0)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job, "status": "deleting"})
}
