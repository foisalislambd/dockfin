package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/dockfin/dockfin/internal/backup"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) handleListServiceBackups(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "serviceID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	teamID := currentTeamID(r)
	if _, err := a.Store.GetService(r.Context(), teamID, id); err != nil {
		mapStoreErr(w, err)
		return
	}
	list, err := a.Store.ListBackupExecutions(r.Context(), teamID, "service", id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if list == nil {
		list = []store.BackupExecution{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"backup_executions": list})
}

func (a *API) handleRunServiceBackup(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "serviceID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	teamID := currentTeamID(r)
	if err := a.requireManageAccess(r, "service", id); err != nil {
		mapStoreErr(w, err)
		return
	}
	svc, err := a.Store.GetService(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	requested, err := parseManualBackupBody(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	destinations, err := a.manualBackupDestinations(r.Context(), teamID, "service", id, requested)
	if err != nil {
		writeBackupDestinationErr(w, err)
		return
	}
	serverID, _, err := a.resolveServiceTarget(r.Context(), teamID, svc)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	client, err := a.dialServer(r, serverID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	filename := backup.DefaultServiceBackupFilename(id.String())
	path := backup.ServiceVolumeArchivePath(id.String(), filename)
	exec, err := a.Store.CreateBackupExecution(r.Context(), teamID, "service", id, filename)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	done := false
	defer func() {
		if !done {
			_ = a.Store.FinishBackupExecution(context.Background(), exec.ID, "failed", 0, "interrupted")
		}
	}()
	// Host dir + every named Docker volume of the compose project.
	if _, err := createServiceVolumeBackup(client, svc, path); err != nil {
		_ = a.Store.FinishBackupExecution(r.Context(), exec.ID, "failed", 0, err.Error())
		done = true
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	out, err := a.finishManualBackup(r.Context(), client, teamID, exec, path, destinations)
	if err != nil {
		mapStoreErr(w, err)
		done = true
		return
	}
	done = true
	_ = backup.EnforceServiceBackupRetention(client, id.String(), 14)
	writeJSON(w, http.StatusOK, out)
}

func (a *API) handleRestoreServiceBackup(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "serviceID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body struct {
		ExecutionID  string `json:"execution_id"`
		Filename     string `json:"filename"`
		TargetVolume string `json:"target_volume"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	teamID := currentTeamID(r)
	if err := a.requireManageAccess(r, "service", id); err != nil {
		mapStoreErr(w, err)
		return
	}
	svc, err := a.Store.GetService(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	filename := strings.TrimSpace(body.Filename)
	if body.ExecutionID != "" {
		eid, err := uuid.Parse(body.ExecutionID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid execution_id")
			return
		}
		ex, err := a.Store.GetBackupExecution(r.Context(), teamID, eid)
		if err != nil {
			mapStoreErr(w, err)
			return
		}
		if ex.ResourceType != "service" || ex.ResourceID != id {
			writeError(w, http.StatusBadRequest, "execution does not belong to this service")
			return
		}
		if ex.Status != "finished" {
			writeError(w, http.StatusBadRequest, "only finished backups can be restored")
			return
		}
		filename = ex.Filename
	}
	if !safeBackupFilename(filename) {
		writeError(w, http.StatusBadRequest, "execution_id or safe filename required")
		return
	}
	serverID, _, err := a.resolveServiceTarget(r.Context(), teamID, svc)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	client, err := a.dialServer(r, serverID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	path := backup.ServiceVolumeArchivePath(id.String(), filename)
	info, err := a.restoreServiceVolumeArchive(r.Context(), client, svc, path, body.TargetVolume)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "restored", "filename": filename,
		"kind": string(info.Kind), "volumes": info.Volumes, "host_paths": info.HostPaths,
	})
}
