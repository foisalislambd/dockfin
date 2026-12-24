package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/imagescan"
	"github.com/dockfin/dockfin/internal/notify"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/worker"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) handleImageScanPolicy(w http.ResponseWriter, r *http.Request) {
	p, err := a.Store.ImageScanPolicy(r.Context())
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (a *API) handlePutImageScanPolicy(w http.ResponseWriter, r *http.Request) {
	if !a.requireInstanceAdmin(w, r) {
		return
	}
	var body struct {
		Enabled bool   `json:"enabled"`
		Gate    string `json:"gate"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if err := a.Store.SetImageScanPolicy(r.Context(), body.Enabled, body.Gate); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, store.ImageScanPolicy{Enabled: body.Enabled, Gate: body.Gate})
}

func (a *API) scanAllowed(r *http.Request, sc *store.ImageScan) bool {
	return a.requireResourceAccess(r, sc.ResourceType, sc.ResourceID, false, false) == nil
}

func (a *API) handleListImageScans(w http.ResponseWriter, r *http.Request) {
	list, err := a.Store.ListImageScans(r.Context(), currentTeamID(r), 50)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	filtered := make([]store.ImageScan, 0, len(list))
	for i := range list {
		if a.scanAllowed(r, &list[i]) {
			filtered = append(filtered, list[i])
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"scans": filtered})
}

func (a *API) handleGetImageScan(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "scanID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid scan")
		return
	}
	sc, err := a.Store.GetImageScan(r.Context(), currentTeamID(r), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if !a.scanAllowed(r, sc) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, sc)
}

func (a *API) handleIgnoreVuln(w http.ResponseWriter, r *http.Request) {
	if !isTeamAdmin(r) {
		writeError(w, http.StatusForbidden, "admin or owner role required")
		return
	}
	var body struct {
		VulnID string `json:"vuln_id"`
		Reason string `json:"reason"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.VulnID) == "" {
		writeError(w, http.StatusBadRequest, "vuln_id required")
		return
	}
	if err := a.Store.IgnoreImageVuln(r.Context(), currentTeamID(r), strings.TrimSpace(body.VulnID), body.Reason); err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ignored"})
}

func (a *API) handleDeleteVulnIgnore(w http.ResponseWriter, r *http.Request) {
	if !isTeamAdmin(r) {
		writeError(w, http.StatusForbidden, "admin or owner role required")
		return
	}
	id := chi.URLParam(r, "vulnID")
	if err := a.Store.DeleteImageVulnIgnore(r.Context(), currentTeamID(r), id); err != nil {
		mapStoreErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleScanApplication(w http.ResponseWriter, r *http.Request) {
	appID, err := uuid.Parse(chi.URLParam(r, "appID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid application")
		return
	}
	app, err := a.Store.GetApplication(r.Context(), currentTeamID(r), appID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	var body struct {
		Image string `json:"image"`
	}
	_ = decodeJSON(r, &body)
	ref := strings.TrimSpace(body.Image)
	if ref != "" && !isTeamAdmin(r) {
		// Scanning an arbitrary image pulls it onto the server; members scan
		// the application's own image only.
		ref = ""
	}
	if ref == "" {
		ref = imagescan.ApplicationImage(app)
	}
	if ref == "" && app.DockerComposeRaw != "" {
		refs := imagescan.ComposeImages(app.DockerComposeRaw)
		if len(refs) > 0 {
			ref = refs[0]
		}
	}
	if app.DestinationID == nil {
		writeError(w, http.StatusBadRequest, "application has no destination")
		return
	}
	dest, err := a.Store.GetDestination(r.Context(), currentTeamID(r), *app.DestinationID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	job, err := a.enqueueImageScan(r.Context(), currentTeamID(r), dest.ServerID, "application", app.ID, ref)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (a *API) handleScanService(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "serviceID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid service")
		return
	}
	svc, err := a.Store.GetService(r.Context(), currentTeamID(r), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	refs := imagescan.ServiceImages(svc)
	if len(refs) == 0 {
		writeError(w, http.StatusBadRequest, "service compose has no image")
		return
	}
	var serverID uuid.UUID
	switch {
	case svc.ServerID != nil:
		serverID = *svc.ServerID
	case svc.DestinationID != nil:
		dest, err := a.Store.GetDestination(r.Context(), currentTeamID(r), *svc.DestinationID)
		if err != nil {
			mapStoreErr(w, err)
			return
		}
		serverID = dest.ServerID
	default:
		writeError(w, http.StatusBadRequest, "service has no server")
		return
	}
	var last *store.BackgroundJob
	for _, ref := range refs {
		job, err := a.enqueueImageScan(r.Context(), currentTeamID(r), serverID, "service", svc.ID, ref)
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		last = job
	}
	writeJSON(w, http.StatusAccepted, last)
}

func (a *API) enqueueImageScan(ctx context.Context, teamID, serverID uuid.UUID, kind string, resourceID uuid.UUID, imageRef string) (*store.BackgroundJob, error) {
	if !imagescan.ValidImageRef(imageRef) {
		return nil, errors.New("invalid image reference")
	}
	payload, _ := json.Marshal(map[string]string{
		"server_id": serverID.String(), "resource_type": kind, "resource_id": resourceID.String(), "image": imageRef,
	})
	return a.Store.EnqueueJob(ctx, teamID, "image_scan", payload)
}

func (a *API) scanOnServer(r *http.Request, serverID uuid.UUID, kind string, resourceID uuid.UUID, imageRef string) (*store.ImageScan, error) {
	return a.scanImage(r.Context(), currentTeamID(r), serverID, kind, resourceID, imageRef)
}

func (a *API) scanImage(ctx context.Context, teamID, serverID uuid.UUID, kind string, resourceID uuid.UUID, imageRef string) (*store.ImageScan, error) {
	return a.scanImageForDeployment(ctx, teamID, serverID, kind, resourceID, nil, imageRef)
}

func (a *API) scanImageForDeployment(ctx context.Context, teamID, serverID uuid.UUID, kind string, resourceID uuid.UUID, deploymentID *uuid.UUID, imageRef string) (*store.ImageScan, error) {
	if !imagescan.ValidImageRef(imageRef) {
		return nil, errors.New("invalid image reference")
	}
	client, err := a.dialServerTeam(ctx, teamID, serverID)
	if err != nil {
		return nil, err
	}
	ignored, err := a.Store.ImageScanIgnores(ctx, teamID)
	if err != nil {
		return nil, err
	}
	raw, runErr := imagescan.Run(client, imageRef)
	scan := store.ImageScan{
		TeamID: teamID, ResourceType: kind, ResourceID: resourceID, DeploymentID: deploymentID,
		ServerID: &serverID, ImageRef: imageRef, Status: "completed", Findings: []byte("[]"),
	}
	if runErr != nil {
		scan.Status = "failed"
		scan.Error = runErr.Error()
	} else {
		sum, err := imagescan.ParseGrype(raw, ignored)
		if err != nil {
			scan.Status = "failed"
			scan.Error = err.Error()
		} else {
			scan.Critical, scan.High, scan.Medium, scan.Low, scan.Unknown = sum.Critical, sum.High, sum.Medium, sum.Low, sum.Unknown
			b, _ := json.Marshal(sum.Findings)
			scan.Findings = b
		}
	}
	saved, err := a.Store.InsertImageScan(ctx, scan)
	if err != nil {
		return nil, err
	}
	if runErr != nil {
		return saved, runErr
	}
	return saved, nil
}

func (a *API) handleExportBundle(w http.ResponseWriter, r *http.Request) {
	if !requireStepUpForSession(w, r) {
		return
	}
	if !isTeamAdmin(r) {
		writeError(w, http.StatusForbidden, "admin or owner role required")
		return
	}
	serverID, err := uuid.Parse(chi.URLParam(r, "serverID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid server")
		return
	}
	var body struct {
		Passphrase string `json:"passphrase"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	sealed, err := a.Store.ExportSecretBundle(r.Context(), currentTeamID(r), serverID, body.Passphrase)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"bundle": sealed})
}

func (a *API) handleImportBundle(w http.ResponseWriter, r *http.Request) {
	if !requireStepUpForSession(w, r) {
		return
	}
	if !isTeamAdmin(r) {
		writeError(w, http.StatusForbidden, "admin or owner role required")
		return
	}
	var body struct {
		Passphrase string `json:"passphrase"`
		Bundle     string `json:"bundle"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	res, err := a.Store.ImportSecretBundle(r.Context(), currentTeamID(r), body.Passphrase, body.Bundle)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

const candidateNote = "These tags have not been scanned. Deploying one does not prove a CVE is gone until the next scan. A higher major is listed for information and is not applied."

type candidateReport struct {
	Image      string            `json:"image"`
	CurrentTag string            `json:"current_tag"`
	Patch      string            `json:"patch,omitempty"`
	Line       string            `json:"line,omitempty"`
	Major      string            `json:"major,omitempty"`
	Floating   bool              `json:"floating"`
	Digests    map[string]string `json:"digests,omitempty"`
	Note       string            `json:"note"`
}

func (a *API) handleImageCandidates(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "scanID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid scan")
		return
	}
	sc, err := a.Store.GetImageScan(r.Context(), currentTeamID(r), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if !a.scanAllowed(r, sc) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	report, err := lookupCandidates(r.Context(), sc.ImageRef)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	raw, _ := json.Marshal(report)
	if err := a.Store.SetImageScanCandidates(r.Context(), currentTeamID(r), sc.ID, raw); err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func lookupCandidates(ctx context.Context, imageRef string) (candidateReport, error) {
	_, tag, ok := imagescan.ImageName(imageRef)
	if !ok {
		return candidateReport{}, errors.New("this image is not a registry reference")
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	client := notify.Client(notify.URLPolicy{})
	tags, err := imagescan.ListTags(ctx, client, imageRef)
	if err != nil {
		return candidateReport{}, err
	}
	choice := imagescan.SelectTags(tag, tags)
	want := []string{tag}
	if choice.Patch != "" {
		want = append(want, choice.Patch)
	}
	if choice.Line != "" && choice.Line != choice.Patch {
		want = append(want, choice.Line)
	}
	return candidateReport{
		Image: imageRef, CurrentTag: tag,
		Patch: choice.Patch, Line: choice.Line, Major: choice.Major, Floating: choice.Floating,
		Digests: imagescan.TagDigests(ctx, client, imageRef, want),
		Note:    candidateNote,
	}, nil
}

func (a *API) handleImageUpgrade(w http.ResponseWriter, r *http.Request) {
	if !isTeamAdmin(r) {
		writeError(w, http.StatusForbidden, "admin or owner role required")
		return
	}
	appID, err := uuid.Parse(chi.URLParam(r, "appID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid application")
		return
	}
	var body struct {
		Tag     string `json:"tag"`
		Confirm string `json:"confirm"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	teamID := currentTeamID(r)
	app, err := a.Store.GetApplication(r.Context(), teamID, appID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if a.stopIfFrozen(w, r, app.EnvironmentID, false) {
		return
	}
	force := false
	switch body.Confirm {
	case "REBUILD":
		force = true
	case "UPGRADE":
		tag := strings.TrimSpace(body.Tag)
		ref := imagescan.ApplicationImage(app)
		if ref == "" {
			writeError(w, http.StatusBadRequest, "this application has no registry image to upgrade")
			return
		}
		report, err := lookupCandidates(r.Context(), ref)
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		if tag == "" || (tag != report.Patch && tag != report.Line) {
			writeError(w, http.StatusBadRequest, "tag must be the patch or line candidate")
			return
		}
		if err := a.Store.SetApplicationImageTag(r.Context(), teamID, appID, tag); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "type UPGRADE to change the image tag, or REBUILD to redeploy the current image")
		return
	}
	if app.DestinationID == nil {
		writeError(w, http.StatusBadRequest, "application has no destination")
		return
	}
	dest, err := a.Store.GetDestination(r.Context(), teamID, *app.DestinationID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	limit, _ := a.Store.GetDeploymentQueueLimit(r.Context(), dest.ServerID)
	active, _ := a.Store.CountActiveDeployments(r.Context(), dest.ServerID)
	if active >= limit {
		writeError(w, http.StatusTooManyRequests, "server deployment queue limit reached")
		return
	}
	serverID := dest.ServerID
	dep, err := a.Store.CreateDeployment(r.Context(), teamID, appID, &serverID, "", "", force, false, true, 0)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if a.Queue == nil {
		writeError(w, http.StatusServiceUnavailable, "deploy queue is not running")
		return
	}
	if err := a.Queue.Enqueue(worker.DeployJob{DeploymentID: dep.ID, TeamID: teamID, ForceRebuild: force}); err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, dep)
}
