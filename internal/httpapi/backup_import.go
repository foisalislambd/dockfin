package httpapi

// Volume-archive import (app/service) and restore-from-S3 handlers.

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/dockfin/dockfin/internal/backup"
	"github.com/dockfin/dockfin/internal/database"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func writeBackupErr(w http.ResponseWriter, err error) {
	if err == store.ErrNotFound {
		mapStoreErr(w, err)
		return
	}
	writeError(w, http.StatusBadRequest, err.Error())
}

// importVolumeArchive is the shared app/service volume import flow:
// authz first, stream the multipart tar.gz to the server (validating
// entries while it uploads), encrypt at rest, record the execution,
// and optionally restore (confirm required; stack stopped first).
func (a *API) importVolumeArchive(w http.ResponseWriter, r *http.Request, resourceType string, id uuid.UUID,
	client *ssh.Client, archivePathFor func(filename string) string,
	restore func(ctx context.Context, archivePath, targetVolume string) (*backup.ArchiveInfo, error)) {

	teamID := currentTeamID(r)
	var storedName string
	upload, destPath, err := receiveMultipartUpload(r, client, func(leaf string) (string, error) {
		lower := strings.ToLower(leaf)
		if !strings.HasSuffix(lower, ".tar.gz") && !strings.HasSuffix(lower, ".tgz") {
			return "", fmt.Errorf("volume import expects a .tar.gz archive")
		}
		storedName = uniqueImportFilename(leaf)
		if !safeBackupFilename(storedName) {
			return "", fmt.Errorf("invalid filename")
		}
		return archivePathFor(storedName), nil
	}, func(string) bool { return true })
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	restoreWanted := upload.boolField("restore", true)
	if restoreWanted && !upload.boolField("confirm", false) {
		removeRemotePath(client, destPath)
		writeError(w, http.StatusBadRequest, "confirm=true is required: restoring overwrites current data and stops the stack")
		return
	}
	if err := backup.EncryptRemoteBackup(client, destPath, "volume"); err != nil {
		removeRemotePath(client, destPath)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	exec, err := a.Store.CreateBackupExecution(r.Context(), teamID, resourceType, id, storedName)
	if err != nil {
		removeRemotePath(client, destPath)
		mapStoreErr(w, err)
		return
	}
	size := backup.FileSize(client, destPath)
	if err := a.Store.FinishBackupExecution(r.Context(), exec.ID, "finished", size, ""); err != nil {
		mapStoreErr(w, err)
		return
	}
	resp := map[string]any{
		"status": "imported", "filename": storedName, "size_bytes": size,
		"execution_id": exec.ID,
	}
	if upload.Archive != nil {
		resp["kind"] = string(upload.Archive.Kind)
		resp["volumes"] = upload.Archive.Volumes
		resp["host_paths"] = upload.Archive.HostPaths
	}
	if restoreWanted {
		info, rerr := restore(r.Context(), destPath, upload.Fields["volume"])
		if rerr != nil {
			resp["status"] = "imported_restore_failed"
			resp["error"] = rerr.Error()
			writeJSON(w, http.StatusBadRequest, resp)
			return
		}
		resp["status"] = "imported_and_restored"
		if info != nil {
			resp["kind"] = string(info.Kind)
			resp["volumes"] = info.Volumes
			resp["host_paths"] = info.HostPaths
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *API) handleImportServiceBackup(w http.ResponseWriter, r *http.Request) {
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
	a.importVolumeArchive(w, r, "service", id, client,
		func(filename string) string { return backup.ServiceVolumeArchivePath(id.String(), filename) },
		func(ctx context.Context, archivePath, targetVolume string) (*backup.ArchiveInfo, error) {
			return a.restoreServiceVolumeArchive(ctx, client, svc, archivePath, targetVolume)
		})
}

func (a *API) handleImportApplicationBackup(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "appID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	teamID := currentTeamID(r)
	if err := a.requireManageAccess(r, "application", id); err != nil {
		mapStoreErr(w, err)
		return
	}
	app, err := a.Store.GetApplication(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if app.DestinationID == nil {
		writeError(w, http.StatusBadRequest, "application has no destination")
		return
	}
	client, err := a.dialDestination(r, *app.DestinationID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.importVolumeArchive(w, r, "application", id, client,
		func(filename string) string { return backup.AppVolumeArchivePath(id.String(), filename) },
		func(ctx context.Context, archivePath, targetVolume string) (*backup.ArchiveInfo, error) {
			return a.restoreAppVolumeArchive(ctx, client, app, archivePath, targetVolume)
		})
}

// --- restore-from-S3 -------------------------------------------------

func (a *API) handleRestoreDatabaseBackupFromS3(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "dbID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var req restoreFromS3Request
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	teamID := currentTeamID(r)
	if err := a.requireManageAccess(r, "database", id); err != nil {
		mapStoreErr(w, err)
		return
	}
	db, err := a.Store.GetDatabase(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if !backup.RestoreSupported(db.Engine) {
		writeError(w, http.StatusBadRequest, "restore does not support engine "+db.Engine)
		return
	}
	client, password, err := a.openDatabaseSSH(r, db)
	if err != nil {
		writeBackupErr(w, err)
		return
	}
	ex, destPath, err := a.downloadBackupFromS3(r.Context(), client, teamID, "database", id, req,
		func(filename string) string { return s3RestoreTempPath("database", id, filename) })
	if err != nil {
		writeBackupErr(w, err)
		return
	}
	defer removeRemotePath(client, pathDirOf(destPath))
	if err := backup.RestoreDatabase(client, db.Engine, database.ContainerName(id.String()), password, destPath); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "restored_from_s3", "filename": ex.Filename, "execution_id": ex.ID,
	})
}

func (a *API) handleRestoreServiceBackupFromS3(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "serviceID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var req struct {
		restoreFromS3Request
		TargetVolume string `json:"target_volume"`
	}
	if err := decodeJSON(r, &req); err != nil {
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
	ex, destPath, err := a.downloadBackupFromS3(r.Context(), client, teamID, "service", id, req.restoreFromS3Request,
		func(filename string) string { return s3RestoreTempPath("service", id, filename) })
	if err != nil {
		writeBackupErr(w, err)
		return
	}
	defer removeRemotePath(client, pathDirOf(destPath))
	info, err := a.restoreServiceVolumeArchive(r.Context(), client, svc, destPath, req.TargetVolume)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "restored_from_s3", "filename": ex.Filename, "execution_id": ex.ID,
		"kind": string(info.Kind), "volumes": info.Volumes, "host_paths": info.HostPaths,
	})
}

func (a *API) handleRestoreApplicationBackupFromS3(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "appID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var req struct {
		restoreFromS3Request
		TargetVolume string `json:"target_volume"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	teamID := currentTeamID(r)
	if err := a.requireManageAccess(r, "application", id); err != nil {
		mapStoreErr(w, err)
		return
	}
	app, err := a.Store.GetApplication(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if app.DestinationID == nil {
		writeError(w, http.StatusBadRequest, "application has no destination")
		return
	}
	client, err := a.dialDestination(r, *app.DestinationID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ex, destPath, err := a.downloadBackupFromS3(r.Context(), client, teamID, "application", id, req.restoreFromS3Request,
		func(filename string) string { return s3RestoreTempPath("application", id, filename) })
	if err != nil {
		writeBackupErr(w, err)
		return
	}
	defer removeRemotePath(client, pathDirOf(destPath))
	info, err := a.restoreAppVolumeArchive(r.Context(), client, app, destPath, req.TargetVolume)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "restored_from_s3", "filename": ex.Filename, "execution_id": ex.ID,
		"kind": string(info.Kind), "volumes": info.Volumes, "host_paths": info.HostPaths,
	})
}

func pathDirOf(p string) string {
	if i := strings.LastIndex(p, "/"); i > 0 {
		return p[:i]
	}
	return p
}
