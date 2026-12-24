package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/dockfin/dockfin/internal/database"
	"github.com/dockfin/dockfin/internal/deploy"
	"github.com/dockfin/dockfin/internal/proxy"
	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func refuseWhileBusy(w http.ResponseWriter, status string) bool {
	switch status {
	case "stopping", "starting", "restarting", "deleting":
		writeError(w, http.StatusConflict, "wait until "+status+" finishes")
		return true
	default:
		return false
	}
}

func (a *API) scheduleDelete(ctx context.Context, teamID uuid.UUID, kind string, id uuid.UUID, opts DeleteOptions, applicationID uuid.UUID, prID int) (*store.BackgroundJob, error) {
	serverID, err := a.deleteServerID(ctx, teamID, kind, id)
	if err != nil {
		return nil, err
	}
	payload := store.DeletionPayload{
		ResourceType:         kind,
		ResourceID:           id.String(),
		ServerID:             serverID,
		DeleteVolumes:        opts.volumes(),
		DeleteConfigurations: opts.configurations(),
		DeleteNetworks:       opts.networks(),
		DockerCleanup:        opts.dockerCleanup(),
		PullRequestID:        prID,
	}
	if applicationID != uuid.Nil {
		payload.ApplicationID = applicationID.String()
	}
	if was, werr := a.Store.ResourceWasDeployed(ctx, teamID, kind, id); werr == nil {
		payload.WasDeployed = was
	}
	job, err := a.Store.MarkDeleting(ctx, teamID, kind, id, store.MarshalDeletionPayload(payload))
	if err != nil {
		return nil, err
	}
	// Tombstoned resources no longer serve their FQDN (assertDomainAvailable
	// already excludes them): release the atomic claims for reuse.
	a.releaseDomainClaims(ctx, kind, id)
	return job, nil
}

func (a *API) deleteServerID(ctx context.Context, teamID uuid.UUID, kind string, id uuid.UUID) (string, error) {
	switch kind {
	case "application":
		app, err := a.Store.GetApplicationAny(ctx, teamID, id)
		if err != nil || app.DestinationID == nil {
			return "", err
		}
		dest, err := a.Store.GetDestination(ctx, teamID, *app.DestinationID)
		if err != nil {
			return "", err
		}
		return dest.ServerID.String(), nil
	case "service":
		svc, err := a.Store.GetServiceAny(ctx, teamID, id)
		if err != nil {
			return "", err
		}
		serverID, _, err := a.resolveServiceTarget(ctx, teamID, svc)
		if err != nil {
			if svc.ServerID == nil && svc.DestinationID == nil {
				return "", nil
			}
			return "", err
		}
		return serverID.String(), nil
	case "database":
		db, err := a.Store.GetDatabaseAny(ctx, teamID, id)
		if err != nil || db.DestinationID == nil {
			return "", err
		}
		dest, err := a.Store.GetDestination(ctx, teamID, *db.DestinationID)
		if err != nil {
			return "", err
		}
		return dest.ServerID.String(), nil
	case "preview":
		preview, err := a.Store.GetPreviewByID(ctx, teamID, id)
		if err != nil {
			return "", err
		}
		app, err := a.Store.GetApplicationAny(ctx, teamID, preview.ApplicationID)
		if err != nil || app.DestinationID == nil {
			return "", err
		}
		dest, err := a.Store.GetDestination(ctx, teamID, *app.DestinationID)
		if err != nil {
			return "", err
		}
		return dest.ServerID.String(), nil
	default:
		return "", fmt.Errorf("unknown resource type")
	}
}

func (a *API) jobResourceDelete(ctx context.Context, job *store.BackgroundJob) ([]byte, error) {
	var p store.DeletionPayload
	if err := json.Unmarshal(job.Payload, &p); err != nil {
		return nil, err
	}
	id, err := uuid.Parse(p.ResourceID)
	if err != nil {
		return nil, err
	}
	switch p.ResourceType {
	case "application":
		err = a.cleanupApplication(ctx, job.TeamID, id, p)
	case "service":
		err = a.cleanupService(ctx, job.TeamID, id, p)
	case "database":
		err = a.cleanupDatabase(ctx, job.TeamID, id, p)
	case "preview":
		err = a.cleanupPreviewJob(ctx, job.TeamID, id, p)
	default:
		err = fmt.Errorf("unknown resource type")
	}
	if err != nil {
		return nil, err
	}
	a.releaseDomainClaims(ctx, p.ResourceType, id) // backstop; scheduleDelete already released
	return json.Marshal(map[string]string{"status": "deleted", "resource_type": p.ResourceType, "resource_id": id.String()})
}

func (a *API) noteDeleteFailure(job *store.BackgroundJob, cause error) {
	var p store.DeletionPayload
	if json.Unmarshal(job.Payload, &p) != nil {
		return
	}
	id, err := uuid.Parse(p.ResourceID)
	if err != nil {
		return
	}
	_ = a.Store.SetDeleteError(context.Background(), job.TeamID, p.ResourceType, id, cause.Error())
}

var composeProjectRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// composeProjectVolumePruneArgs removes unused volumes for one compose
// project. Docker 23+ skips named volumes on `volume prune` unless
// `--all` is set; the project label filter keeps other stacks untouched.
func composeProjectVolumePruneArgs(project string) []string {
	return []string{"docker", "volume", "prune", "-f", "--all",
		"--filter", "label=com.docker.compose.project=" + project}
}

// sweepComposeProject removes every container (and, when asked, volume)
// carrying the compose project label. This is the authoritative cleanup
// for compose-based resources: `docker compose down` needs the compose
// file, and when that file is gone (or was the prepared variant) down
// silently no-ops while containers keep running orphaned.
func sweepComposeProject(ctx context.Context, client *ssh.Client, project string, deleteVolumes bool) error {
	if client == nil || !composeProjectRE.MatchString(project) {
		return nil
	}
	script := fmt.Sprintf(
		`ids=$(docker ps -aq --filter label=com.docker.compose.project=%s); if [ -n "$ids" ]; then docker rm -f $ids >/dev/null; fi`,
		project)
	if err := runChecked(ctx, client, "sh", "-c", script); err != nil {
		return err
	}
	if deleteVolumes {
		if err := runChecked(ctx, client, composeProjectVolumePruneArgs(project)...); err != nil {
			return err
		}
	}
	// Project networks (dockfin-<id8>_default etc.) carry the same label.
	_ = runChecked(ctx, client, "docker", "network", "prune", "-f",
		"--filter", "label=com.docker.compose.project="+project)
	return nil
}

// composeDownFiles runs `docker compose down` for each candidate file
// that exists on the host. Missing files are skipped, not errors; the
// label sweep afterwards catches anything down missed.
func composeDownFiles(ctx context.Context, client *ssh.Client, project string, files []string, deleteVolumes bool) error {
	for _, f := range files {
		args := []string{"docker", "compose", "-p", project, "-f", f, "down", "--remove-orphans"}
		if deleteVolumes {
			args = append(args, "-v")
		}
		if err := runChecked(ctx, client, args...); err != nil {
			return err
		}
	}
	return nil
}

func appComposeFiles(workdir string) []string {
	return []string{
		workdir + "/src/docker-compose.dockfin.yml",
		workdir + "/src/docker-compose.yaml",
		workdir + "/src/docker-compose.yml",
		workdir + "/src/compose.yaml",
		workdir + "/src/compose.yml",
	}
}

// cleanupApplicationRemote removes the app's containers on one server:
// single-container names (uuid/custom/candidate), the compose project
// (down + label sweep), and the per-app BuildKit builder.
func (a *API) cleanupApplicationRemote(ctx context.Context, client *ssh.Client, teamID uuid.UUID, app *store.Application, p store.DeletionPayload) error {
	for _, cname := range deploy.ApplicationContainerNames(app) {
		args := []string{"docker", "rm", "-f"}
		if p.DeleteVolumes {
			args = append(args, "-v")
		}
		args = append(args, cname)
		if err := runChecked(ctx, client, args...); err != nil {
			return err
		}
	}
	project := deploy.ComposeProjectName(app.ID, 0)
	workdir := "/data/dockfin/applications/" + app.ID.String()
	if err := composeDownFiles(ctx, client, project, appComposeFiles(workdir), p.DeleteVolumes); err != nil {
		return err
	}
	if err := sweepComposeProject(ctx, client, project, p.DeleteVolumes); err != nil {
		return err
	}
	// Per-app builder + its cache; missing builder is fine.
	_ = runChecked(ctx, client, "docker", "buildx", "rm", deploy.BuilderName(teamID, app.ID, 0))
	return nil
}

var errNoServerRecorded = errors.New("no server recorded for this resource, but it was deployed before — containers may still exist on the server. Re-add the server/destination and retry cleanup, or use Forget anyway to drop the record and leave containers as they are")

func (a *API) cleanupApplication(ctx context.Context, teamID, id uuid.UUID, p store.DeletionPayload) error {
	app, err := a.Store.GetApplicationAny(ctx, teamID, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	client, err := a.dialPayloadServer(ctx, teamID, p.ServerID)
	if err != nil {
		return err
	}
	if client == nil && p.WasDeployed {
		return errNoServerRecorded
	}
	if client != nil {
		if err := a.cleanupApplicationRemote(ctx, client, teamID, app, p); err != nil {
			return err
		}
		// Fan-out copies on additional destinations live on other
		// servers; clean those too or they keep serving orphaned.
		if destIDs, derr := a.Store.ListAdditionalDestinations(ctx, teamID, id); derr == nil {
			for _, destID := range destIDs {
				dest, derr := a.Store.GetDestination(ctx, teamID, destID)
				if derr != nil {
					return fmt.Errorf("additional destination: %w", derr)
				}
				if dest.ServerID.String() == p.ServerID {
					continue
				}
				extra, derr := a.dialServerTeam(ctx, teamID, dest.ServerID)
				if derr != nil {
					return fmt.Errorf("additional destination server: %w", derr)
				}
				if err := a.cleanupApplicationRemote(ctx, extra, teamID, app, p); err != nil {
					return err
				}
			}
		}
		if p.DeleteConfigurations {
			if err := runChecked(ctx, client, "rm", "-rf", "/data/dockfin/applications/"+id.String()); err != nil {
				return err
			}
		}
		if p.DeleteNetworks {
			if err := removeResourceNetwork(ctx, client, id.String()); err != nil {
				return err
			}
		}
		previews, _ := a.Store.ListPreviewsIncludingDeleted(ctx, teamID, id)
		for _, preview := range previews {
			if err := a.cleanupPreviewRemoteChecked(ctx, client, app, preview.PullRequestID, p); err != nil {
				return err
			}
			_ = a.syncManagedDNS(ctx, teamID, "application_preview", preview.ID, nil, nil)
		}
		if p.DockerCleanup {
			_ = runChecked(ctx, client, "docker", "image", "prune", "-f")
			_ = runChecked(ctx, client, "docker", "builder", "prune", "-f")
		}
	}
	_ = a.syncManagedDNS(ctx, teamID, "application", id, nil, nil)
	if err := a.Store.DeleteApplication(ctx, teamID, id); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

func (a *API) cleanupService(ctx context.Context, teamID, id uuid.UUID, p store.DeletionPayload) error {
	if _, err := a.Store.GetServiceAny(ctx, teamID, id); errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	client, err := a.dialPayloadServer(ctx, teamID, p.ServerID)
	if err != nil {
		return err
	}
	if client == nil && p.WasDeployed {
		return errNoServerRecorded
	}
	if client != nil {
		remoteDir := "/data/dockfin/services/" + id.String()
		composePath := remoteDir + "/docker-compose.yml"
		project := "dockfin-svc-" + id.String()[:8]
		args := []string{"docker", "compose", "-p", project, "-f", composePath, "down", "--remove-orphans"}
		if p.DeleteVolumes {
			args = append(args, "-v")
		}
		if err := runChecked(ctx, client, args...); err != nil {
			return err
		}
		// Compose file may be gone while containers remain; label sweep
		// is authoritative.
		if err := sweepComposeProject(ctx, client, project, p.DeleteVolumes); err != nil {
			return err
		}
		if p.DeleteConfigurations {
			if err := runChecked(ctx, client, "rm", "-rf", remoteDir); err != nil {
				return err
			}
		}
		if p.DeleteNetworks {
			if err := removeResourceNetwork(ctx, client, id.String()); err != nil {
				return err
			}
		}
		if p.DockerCleanup {
			_ = runChecked(ctx, client, "docker", "image", "prune", "-f")
			_ = runChecked(ctx, client, "docker", "builder", "prune", "-f")
		}
	}
	_ = a.syncManagedDNS(ctx, teamID, "service", id, nil, nil)
	if err := a.Store.DeleteService(ctx, teamID, id); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

func (a *API) cleanupDatabase(ctx context.Context, teamID, id uuid.UUID, p store.DeletionPayload) error {
	if _, err := a.Store.GetDatabaseAny(ctx, teamID, id); errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	client, err := a.dialPayloadServer(ctx, teamID, p.ServerID)
	if err != nil {
		return err
	}
	if client == nil && p.WasDeployed {
		return errNoServerRecorded
	}
	if client != nil {
		if err := runChecked(ctx, client, "docker", "rm", "-f", database.ContainerName(id.String())); err != nil {
			return err
		}
		if p.DeleteVolumes {
			if err := database.RemoveData(client, id.String()); err != nil && !dockerMissingOK(err.Error()) {
				return err
			}
		}
		if p.DeleteConfigurations {
			_ = database.RemoveTLS(client, id.String())
			_ = database.RemoveInit(client, id.String())
		}
		if p.DeleteNetworks {
			if err := removeResourceNetwork(ctx, client, id.String()); err != nil {
				return err
			}
		}
		if p.DockerCleanup {
			_ = runChecked(ctx, client, "docker", "image", "prune", "-f")
			_ = runChecked(ctx, client, "docker", "builder", "prune", "-f")
		}
	}
	if err := a.Store.DeleteDatabase(ctx, teamID, id); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

func (a *API) cleanupPreviewJob(ctx context.Context, teamID, id uuid.UUID, p store.DeletionPayload) error {
	preview, err := a.Store.GetPreviewByID(ctx, teamID, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	app, err := a.Store.GetApplicationAny(ctx, teamID, preview.ApplicationID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	client, err := a.dialPayloadServer(ctx, teamID, p.ServerID)
	if err != nil {
		return err
	}
	if client == nil && p.WasDeployed {
		return errNoServerRecorded
	}
	if client != nil && app != nil {
		if err := a.cleanupPreviewRemoteChecked(ctx, client, app, preview.PullRequestID, p); err != nil {
			return err
		}
	}
	_ = a.syncManagedDNS(ctx, teamID, "application_preview", preview.ID, nil, nil)
	if err := a.Store.DeletePreview(ctx, teamID, preview.ApplicationID, preview.PullRequestID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

func (a *API) cleanupPreviewRemoteChecked(ctx context.Context, client *ssh.Client, app *store.Application, prID int, p store.DeletionPayload) error {
	cname := fmt.Sprintf("dockfin-%s-pr-%d", app.ID.String(), prID)
	if err := runChecked(ctx, client, "docker", "rm", "-f", cname); err != nil {
		return err
	}
	project := deploy.ComposeProjectName(app.ID, prID)
	workdir := fmt.Sprintf("/data/dockfin/applications/%s-pr-%d", app.ID.String(), prID)
	if err := composeDownFiles(ctx, client, project, appComposeFiles(workdir), p.DeleteVolumes); err != nil {
		return err
	}
	if err := sweepComposeProject(ctx, client, project, p.DeleteVolumes); err != nil {
		return err
	}
	_ = runChecked(ctx, client, "docker", "buildx", "rm", deploy.BuilderName(app.TeamID, app.ID, prID))
	// Remove the preview's isolated network (disconnects the proxy
	// first). Best-effort: if a container is still attached the network
	// stays until it is gone; it carries no other tenant's traffic.
	proxy.RemovePreviewNetwork(client, app.ID.String(), prID)
	if p.DeleteConfigurations {
		if err := runChecked(ctx, client, "rm", "-rf", workdir); err != nil {
			return err
		}
	}
	return nil
}

func (a *API) dialPayloadServer(ctx context.Context, teamID uuid.UUID, serverID string) (*ssh.Client, error) {
	if strings.TrimSpace(serverID) == "" {
		return nil, nil
	}
	id, err := uuid.Parse(serverID)
	if err != nil {
		return nil, err
	}
	return a.dialServerTeam(ctx, teamID, id)
}

func runChecked(ctx context.Context, client *ssh.Client, args ...string) error {
	if client == nil {
		return nil
	}
	_, errOut, err := sshx.RunArgsContext(ctx, client, args...)
	if err == nil || dockerMissingOK(errOut) || (err != nil && dockerMissingOK(err.Error()+" "+errOut)) {
		return nil
	}
	msg := strings.TrimSpace(errOut)
	if msg == "" {
		return err
	}
	return fmt.Errorf("%s", msg)
}

func removeResourceNetwork(ctx context.Context, client *ssh.Client, resourceID string) error {
	name := strings.TrimSpace(resourceID)
	if name == "" {
		return nil
	}
	if _, protected := protectedNetworks[name]; protected {
		return nil
	}
	_ = runChecked(ctx, client, "docker", "network", "disconnect", name, "dockfin-proxy")
	return runChecked(ctx, client, "docker", "network", "rm", name)
}

func (a *API) handleListDeletions(w http.ResponseWriter, r *http.Request) {
	list, err := a.Store.ListPendingDeletions(r.Context(), currentTeamID(r))
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if !isTeamAdmin(r) {
		scope, err := a.Store.MemberAccess(r.Context(), currentTeamID(r), currentUser(r).ID, "")
		if err != nil {
			mapStoreErr(w, err)
			return
		}
		if !scope.Unrestricted {
			filtered := list[:0]
			for _, d := range list {
				if d.ProjectID != nil {
					if _, ok := scope.Grants[*d.ProjectID]; ok {
						filtered = append(filtered, d)
					}
				}
			}
			list = filtered
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"deletions": list})
}

// requirePendingDeletion gates retry/forget: team admin only, and the
// resource must already be tombstoned. Without the tombstone check these
// endpoints deleted live resources, bypassing the admin + confirmation
// requirements on the DELETE routes.
func (a *API) requirePendingDeletion(w http.ResponseWriter, r *http.Request, kind string, id uuid.UUID) bool {
	if !requireTeamAdmin(w, r) {
		return false
	}
	list, err := a.Store.ListPendingDeletions(r.Context(), currentTeamID(r))
	if err != nil {
		mapStoreErr(w, err)
		return false
	}
	for _, d := range list {
		if d.ResourceType == kind && d.ResourceID == id {
			return true
		}
	}
	writeError(w, http.StatusNotFound, "not found")
	return false
}

func (a *API) handleRetryDeletion(w http.ResponseWriter, r *http.Request) {
	if !requireTeamAdmin(w, r) {
		return
	}
	kind, id, ok := deletionTarget(w, r)
	if !ok {
		return
	}
	if !a.requirePendingDeletion(w, r, kind, id) {
		return
	}
	teamID := currentTeamID(r)
	active, err := a.Store.DeleteJobActive(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if active {
		writeError(w, http.StatusConflict, "cleanup is still running")
		return
	}
	payload, err := a.Store.LatestDeletePayload(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if len(payload) == 0 {
		payload = store.MarshalDeletionPayload(store.DeletionPayload{
			ResourceType: kind, ResourceID: id.String(),
			DeleteVolumes: true, DeleteConfigurations: true, DeleteNetworks: true, DockerCleanup: true,
		})
	}
	job, err := a.Store.MarkDeleting(r.Context(), teamID, kind, id, payload)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job, "status": "deleting"})
}

func (a *API) handleForgetDeletion(w http.ResponseWriter, r *http.Request) {
	if !requireTeamAdmin(w, r) {
		return
	}
	kind, id, ok := deletionTarget(w, r)
	if !ok {
		return
	}
	if !a.requirePendingDeletion(w, r, kind, id) {
		return
	}
	teamID := currentTeamID(r)
	active, err := a.Store.DeleteJobActive(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if active {
		writeError(w, http.StatusConflict, "cleanup is still running")
		return
	}
	if err := a.Store.CancelQueuedDeleteJobs(r.Context(), teamID, id); err != nil {
		mapStoreErr(w, err)
		return
	}
	switch kind {
	case "application":
		err = a.Store.DeleteApplication(r.Context(), teamID, id)
	case "service":
		err = a.Store.DeleteService(r.Context(), teamID, id)
	case "database":
		err = a.Store.DeleteDatabase(r.Context(), teamID, id)
	case "preview":
		preview, e := a.Store.GetPreviewByID(r.Context(), teamID, id)
		if e != nil {
			err = e
			break
		}
		err = a.Store.DeletePreview(r.Context(), teamID, preview.ApplicationID, preview.PullRequestID)
	default:
		writeError(w, http.StatusBadRequest, "unknown resource type")
		return
	}
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	a.releaseDomainClaims(r.Context(), kind, id)
	writeJSON(w, http.StatusOK, map[string]string{"status": "forgotten"})
}

func deletionTarget(w http.ResponseWriter, r *http.Request) (string, uuid.UUID, bool) {
	var body struct {
		ResourceType string `json:"resource_type"`
		ResourceID   string `json:"resource_id"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return "", uuid.Nil, false
	}
	id, err := uuid.Parse(body.ResourceID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid resource")
		return "", uuid.Nil, false
	}
	switch body.ResourceType {
	case "application", "service", "database", "preview":
		return body.ResourceType, id, true
	default:
		writeError(w, http.StatusBadRequest, "unknown resource type")
		return "", uuid.Nil, false
	}
}
