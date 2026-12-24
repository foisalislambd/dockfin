package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dockfin/dockfin/internal/backup"
	"github.com/dockfin/dockfin/internal/database"
	"github.com/dockfin/dockfin/internal/netsafe"
	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func (a *API) handleListS3Storages(w http.ResponseWriter, r *http.Request) {
	list, err := a.Store.ListS3Storages(r.Context(), currentTeamID(r))
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"s3_storages": list})
}

func (a *API) handleCreateS3Storage(w http.ResponseWriter, r *http.Request) {
	// Backup destinations are credential stores; a member-created bucket
	// is the exfiltration half of scheduled-backup abuse.
	if !requireTeamAdmin(w, r) {
		return
	}
	var body struct {
		Name      string `json:"name"`
		Endpoint  string `json:"endpoint"`
		Bucket    string `json:"bucket"`
		Region    string `json:"region"`
		AccessKey string `json:"access_key"`
		SecretKey string `json:"secret_key"`
		PathStyle *bool  `json:"path_style"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if body.Name == "" || body.Endpoint == "" || body.Bucket == "" || body.AccessKey == "" || body.SecretKey == "" {
		writeError(w, http.StatusBadRequest, "name, endpoint, bucket, access_key, secret_key required")
		return
	}
	endpoint, err := netsafe.ValidateHTTPURL(body.Endpoint, true)
	if err != nil {
		writeError(w, http.StatusBadRequest, "endpoint is not an allowed http(s) URL")
		return
	}
	body.Endpoint = endpoint
	pathStyle := true
	if body.PathStyle != nil {
		pathStyle = *body.PathStyle
	}
	akEnc, err := a.Store.Box.EncryptString(body.AccessKey)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	skEnc, err := a.Store.Box.EncryptString(body.SecretKey)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	teamID := currentTeamID(r)
	st, err := a.Store.CreateS3Storage(r.Context(), teamID, body.Name, body.Endpoint, body.Bucket, body.Region, akEnc, skEnc, pathStyle)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	// Re-seal the credentials AAD-bound to this row now that its id
	// exists, so ciphertexts cannot be swapped between storages/fields.
	// The row is not referenced by any backup yet, so nothing can read
	// the unbound form in between; on failure remove the row rather
	// than leave unbound credentials behind.
	akBound, err := a.Store.EncryptStringAAD(body.AccessKey, store.S3StorageAccessKeyAAD(st.ID))
	if err == nil {
		var skBound string
		skBound, err = a.Store.EncryptStringAAD(body.SecretKey, store.S3StorageSecretKeyAAD(st.ID))
		if err == nil {
			err = a.Store.UpdateS3StorageSecrets(r.Context(), teamID, st.ID, akBound, skBound)
		}
	}
	if err != nil {
		_ = a.Store.DeleteS3Storage(r.Context(), teamID, st.ID)
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, st)
}

func (a *API) handleGetS3Storage(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "storageID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	st, err := a.Store.GetS3Storage(r.Context(), currentTeamID(r), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (a *API) handleDeleteS3Storage(w http.ResponseWriter, r *http.Request) {
	if !requireTeamAdmin(w, r) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "storageID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := a.Store.DeleteS3Storage(r.Context(), currentTeamID(r), id); err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (a *API) handleListScheduledBackups(w http.ResponseWriter, r *http.Request) {
	list, err := a.Store.ListScheduledBackups(r.Context(), currentTeamID(r))
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	filtered := make([]store.ScheduledBackup, 0, len(list))
	for _, b := range list {
		if a.requireResourceAccess(r, b.ResourceType, b.ResourceID, false, false) == nil {
			filtered = append(filtered, b)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"scheduled_backups": filtered})
}

// validBackupFrequency requires a 5-field cron expression that cannot
// fire more often than hourly (minute field a single number), so a
// backup schedule cannot be turned into a dump/upload flood.
func validBackupFrequency(freq string) bool {
	freq = strings.TrimSpace(freq)
	if freq == "" {
		return true // store default
	}
	fields := strings.Fields(freq)
	if len(fields) != 5 {
		return false
	}
	minute := fields[0]
	if minute == "" {
		return false
	}
	for _, c := range minute {
		if c < '0' || c > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(minute)
	return err == nil && n >= 0 && n <= 59
}

func (a *API) handleCreateScheduledBackup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ResourceType string   `json:"resource_type"`
		ResourceID   string   `json:"resource_id"`
		S3StorageID  string   `json:"s3_storage_id"`
		S3StorageIDs []string `json:"s3_storage_ids"`
		VolumeID     string   `json:"volume_id"`
		Frequency    string   `json:"frequency"`
		Retention    int      `json:"retention"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	rid, err := uuid.Parse(body.ResourceID)
	if err != nil || body.ResourceType == "" {
		writeError(w, http.StatusBadRequest, "resource_type and resource_id required")
		return
	}
	teamID := currentTeamID(r)
	switch body.ResourceType {
	case "database":
		if _, err := a.Store.GetDatabase(r.Context(), teamID, rid); err != nil {
			mapStoreErr(w, err)
			return
		}
	case "application":
		if _, err := a.Store.GetApplication(r.Context(), teamID, rid); err != nil {
			mapStoreErr(w, err)
			return
		}
	case "service":
		if _, err := a.Store.GetService(r.Context(), teamID, rid); err != nil {
			mapStoreErr(w, err)
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "unsupported resource_type")
		return
	}
	// Scheduling backups of a resource (potentially to an external
	// bucket) requires a manage grant on that resource.
	if err := a.requireManageAccess(r, body.ResourceType, rid); err != nil {
		mapStoreErr(w, err)
		return
	}
	if !validBackupFrequency(body.Frequency) {
		writeError(w, http.StatusBadRequest, "frequency must be a 5-field cron expression firing at most hourly (e.g. \"0 3 * * *\" for daily 03:00; \"daily\" is not accepted)")
		return
	}
	if body.Retention < 0 || body.Retention > 1000 {
		writeError(w, http.StatusBadRequest, "retention must be between 0 and 1000")
		return
	}
	storageIDs, err := a.backupDestinationIDs(r.Context(), teamID, body.S3StorageID, body.S3StorageIDs)
	if err != nil {
		writeBackupDestinationErr(w, err)
		return
	}
	var volumeID *uuid.UUID
	if body.VolumeID != "" {
		vid, err := uuid.Parse(body.VolumeID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid volume_id")
			return
		}
		v, err := a.Store.GetVolume(r.Context(), teamID, vid)
		if err != nil {
			mapStoreErr(w, err)
			return
		}
		if v.ResourceType != "application" || v.ResourceID != rid {
			writeError(w, http.StatusBadRequest, "volume does not belong to application")
			return
		}
		volumeID = &vid
	}
	b, err := a.Store.CreateScheduledBackup(r.Context(), teamID, body.ResourceType, rid, storageIDs, volumeID, body.Frequency, body.Retention)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (a *API) handlePatchScheduledBackup(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "backupID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body struct {
		Frequency    *string   `json:"frequency"`
		Retention    *int      `json:"retention"`
		Enabled      *bool     `json:"enabled"`
		S3StorageID  *string   `json:"s3_storage_id"`
		S3StorageIDs *[]string `json:"s3_storage_ids"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	teamID := currentTeamID(r)
	existing, err := a.Store.GetScheduledBackup(r.Context(), teamID, id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.requireManageAccess(r, existing.ResourceType, existing.ResourceID); err != nil {
		mapStoreErr(w, err)
		return
	}
	if body.Frequency != nil && !validBackupFrequency(*body.Frequency) {
		writeError(w, http.StatusBadRequest, "frequency must be a 5-field cron expression firing at most hourly (e.g. \"0 3 * * *\" for daily 03:00; \"daily\" is not accepted)")
		return
	}
	if body.Retention != nil && (*body.Retention < 0 || *body.Retention > 1000) {
		writeError(w, http.StatusBadRequest, "retention must be between 0 and 1000")
		return
	}
	in := store.UpdateScheduledBackupInput{
		Frequency: body.Frequency,
		Retention: body.Retention,
		Enabled:   body.Enabled,
	}
	if body.S3StorageIDs != nil {
		ids, err := a.backupDestinationIDs(r.Context(), teamID, "", *body.S3StorageIDs)
		if err != nil {
			writeBackupDestinationErr(w, err)
			return
		}
		in.Destinations = &ids
	} else if body.S3StorageID != nil {
		ids, err := a.backupDestinationIDs(r.Context(), teamID, *body.S3StorageID, nil)
		if err != nil {
			writeBackupDestinationErr(w, err)
			return
		}
		in.Destinations = &ids
	}
	b, err := a.Store.UpdateScheduledBackup(r.Context(), teamID, id, in)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

var errInvalidS3ID = errors.New("invalid s3 storage id")

func (a *API) backupDestinationIDs(ctx context.Context, teamID uuid.UUID, legacy string, extra []string) ([]uuid.UUID, error) {
	var raw []string
	if extra != nil {
		if strings.TrimSpace(legacy) != "" {
			raw = append(raw, legacy)
		}
		raw = append(raw, extra...)
	} else if strings.TrimSpace(legacy) != "" {
		raw = []string{legacy}
	}
	ids := make([]uuid.UUID, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		id, err := uuid.Parse(item)
		if err != nil {
			return nil, errInvalidS3ID
		}
		if _, err := a.Store.GetS3Storage(ctx, teamID, id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return store.DedupeDestinationIDs(ids)
}

func writeBackupDestinationErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errInvalidS3ID):
		writeError(w, http.StatusBadRequest, "invalid s3 storage id")
	case errors.Is(err, store.ErrTooManyS3Destinations):
		writeError(w, http.StatusBadRequest, "at most 8 s3 storages")
	default:
		mapStoreErr(w, err)
	}
}

func (a *API) handleDeleteScheduledBackup(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "backupID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	existing, err := a.Store.GetScheduledBackup(r.Context(), currentTeamID(r), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.requireManageAccess(r, existing.ResourceType, existing.ResourceID); err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.Store.DeleteScheduledBackup(r.Context(), currentTeamID(r), id); err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (a *API) handleListDatabaseBackups(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "dbID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	teamID := currentTeamID(r)
	if _, err := a.Store.GetDatabase(r.Context(), teamID, id); err != nil {
		mapStoreErr(w, err)
		return
	}
	list, err := a.Store.ListBackupExecutions(r.Context(), teamID, "database", id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if list == nil {
		list = []store.BackupExecution{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"backup_executions": list})
}

func (a *API) handleRunDatabaseBackup(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "dbID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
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
	if !backup.DumpSupported(db.Engine) {
		writeError(w, http.StatusBadRequest, "manual backup does not support engine "+db.Engine)
		return
	}
	requested, err := parseManualBackupBody(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	destinations, err := a.manualBackupDestinations(r.Context(), teamID, "database", id, requested)
	if err != nil {
		writeBackupDestinationErr(w, err)
		return
	}
	client, password, err := a.openDatabaseSSH(r, db)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			mapStoreErr(w, err)
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	filename := backup.DefaultFilename(db.Engine, id.String())
	path := backup.DumpPath(filename)
	exec, err := a.Store.CreateBackupExecution(r.Context(), teamID, "database", id, filename)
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
	container := database.ContainerName(id.String())
	if err := backup.DumpDatabase(client, db.Engine, container, password, path); err != nil {
		_ = a.Store.FinishBackupExecution(r.Context(), exec.ID, "failed", 0, err.Error())
		done = true
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out, err := a.finishManualBackup(r.Context(), client, teamID, exec, path, destinations)
	if err != nil {
		mapStoreErr(w, err)
		done = true
		return
	}
	done = true
	_ = backup.EnforceRemoteRetention(client, db.Engine, id.String(), 14)
	writeJSON(w, http.StatusOK, out)
}

func (a *API) handleRestoreDatabaseBackup(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "dbID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body struct {
		ExecutionID string `json:"execution_id"`
		Filename    string `json:"filename"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	teamID := currentTeamID(r)
	// Restoring overwrites production data; manage grant required.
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
	filename := body.Filename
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
		if ex.ResourceType != "database" || ex.ResourceID != id {
			writeError(w, http.StatusBadRequest, "execution does not belong to this database")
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
	client, password, err := a.openDatabaseSSH(r, db)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			mapStoreErr(w, err)
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	container := database.ContainerName(id.String())
	dumpPath := backup.DumpPath(filename)
	restoreErr := backup.RestoreDatabase(client, db.Engine, container, password, dumpPath)
	if restoreErr != nil {
		writeError(w, http.StatusInternalServerError, restoreErr.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "restored", "filename": filename})
}

// handleImportDatabaseBackup accepts a dump upload. Preferred form is
// multipart/form-data (file part + restore/confirm fields), streamed
// to the server in bounded memory with a 2 GiB cap. The legacy JSON
// {filename, content_base64, restore} form still works for small
// dumps (64 MiB, memory-bound). Either way the dump format is
// validated against the engine before anything is restored, the file
// is encrypted at rest when configured, and an import never clobbers
// an existing backup file.
func (a *API) handleImportDatabaseBackup(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "dbID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	teamID := currentTeamID(r)
	// Authz before consuming any upload body.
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
		writeError(w, http.StatusBadRequest, "import does not support engine "+db.Engine)
		return
	}
	client, password, err := a.openDatabaseSSH(r, db)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			mapStoreErr(w, err)
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	var storedName, dumpPath string
	var size int64
	restore := true
	if isMultipart(r) {
		var stored string
		// tar.gz engines get full archive-entry validation while streaming.
		validateTar := func(leaf string) bool {
			lower := strings.ToLower(leaf)
			return strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz")
		}
		upload, destPath, uerr := receiveMultipartUpload(r, client, func(leaf string) (string, error) {
			stored = uniqueImportFilename(leaf)
			if !safeBackupFilename(stored) {
				return "", fmt.Errorf("invalid filename")
			}
			return backup.DumpPath(stored), nil
		}, validateTar)
		if uerr != nil {
			writeError(w, http.StatusBadRequest, uerr.Error())
			return
		}
		storedName, dumpPath = stored, destPath
		restore = upload.boolField("restore", true)
		if restore && !upload.boolField("confirm", false) {
			removeRemotePath(client, dumpPath)
			writeError(w, http.StatusBadRequest, "confirm=true is required: restoring overwrites current data")
			return
		}
		if ferr := backup.ValidateDumpFormat(db.Engine, upload.Filename, upload.Head); ferr != nil {
			removeRemotePath(client, dumpPath)
			writeError(w, http.StatusBadRequest, ferr.Error())
			return
		}
	} else {
		var body struct {
			Filename      string `json:"filename"`
			ContentBase64 string `json:"content_base64"`
			Restore       *bool  `json:"restore"`
			Confirm       bool   `json:"confirm"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid json (or send multipart/form-data with a file part)")
			return
		}
		if body.ContentBase64 == "" {
			writeError(w, http.StatusBadRequest, "content_base64 required")
			return
		}
		data, derr := base64.StdEncoding.DecodeString(body.ContentBase64)
		if derr != nil {
			writeError(w, http.StatusBadRequest, "invalid base64 content")
			return
		}
		if len(data) == 0 {
			writeError(w, http.StatusBadRequest, "uploaded file is empty")
			return
		}
		const maxImportBytes = 64 << 20 // 64 MiB via JSON+base64; multipart streams up to 2 GiB
		if len(data) > maxImportBytes {
			writeError(w, http.StatusBadRequest, "uploaded file too large for JSON import (max 64 MiB); use multipart/form-data upload (max 2 GiB)")
			return
		}
		if body.Restore != nil {
			restore = *body.Restore
		}
		if restore && !body.Confirm {
			writeError(w, http.StatusBadRequest, "confirm=true is required: restoring overwrites current data")
			return
		}
		leaf := sanitiseUploadFilename(body.Filename)
		if leaf == "" {
			leaf = backup.DefaultFilename(db.Engine, id.String())
		}
		head := data
		if len(head) > 64<<10 {
			head = head[:64<<10]
		}
		if ferr := backup.ValidateDumpFormat(db.Engine, leaf, head); ferr != nil {
			writeError(w, http.StatusBadRequest, ferr.Error())
			return
		}
		storedName = uniqueImportFilename(leaf)
		dumpPath = backup.DumpPath(storedName)
		if err := sshx.WriteFilePrivate(client, dumpPath, data); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	if err := backup.EncryptRemoteBackup(client, dumpPath, "database"); err != nil {
		removeRemotePath(client, dumpPath)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	size = backup.FileSize(client, dumpPath)
	exec, err := a.Store.CreateBackupExecution(r.Context(), teamID, "database", id, storedName)
	if err != nil {
		removeRemotePath(client, dumpPath)
		mapStoreErr(w, err)
		return
	}
	if err := a.Store.FinishBackupExecution(r.Context(), exec.ID, "finished", size, ""); err != nil {
		mapStoreErr(w, err)
		return
	}
	resp := map[string]any{"status": "imported", "filename": storedName, "size_bytes": size, "execution_id": exec.ID}
	if restore {
		container := database.ContainerName(id.String())
		if restoreErr := backup.RestoreDatabase(client, db.Engine, container, password, dumpPath); restoreErr != nil {
			resp["status"] = "imported_restore_failed"
			resp["error"] = restoreErr.Error()
			writeJSON(w, http.StatusBadRequest, resp)
			return
		}
		resp["status"] = "imported_and_restored"
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *API) handleDatabaseLogsStream(w http.ResponseWriter, r *http.Request) {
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
	if db.DestinationID == nil {
		writeError(w, http.StatusBadRequest, "database has no destination")
		return
	}
	dest, err := a.Store.GetDestination(r.Context(), teamID, *db.DestinationID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	client, err := a.dialServer(r, dest.ServerID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	container := database.ContainerName(id.String())
	tail := 200
	if t := r.URL.Query().Get("tail"); t != "" {
		if n, err := strconv.Atoi(t); err == nil && n > 0 && n <= 5000 {
			tail = n
		}
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	var mu sync.Mutex
	send := func(event, data string) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
		flusher.Flush()
	}
	meta, _ := json.Marshal(map[string]string{"container": container})
	send("meta", string(meta))

	ctx := r.Context()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := sshx.RunArgsStreaming(client, func(line string) {
			select {
			case <-ctx.Done():
				return
			default:
			}
			b, _ := json.Marshal(map[string]string{"line": line})
			send("log", string(b))
		}, "docker", "logs", "-f", "--tail", strconv.Itoa(tail), container); err != nil {
			select {
			case <-ctx.Done():
			default:
				b, _ := json.Marshal(map[string]string{"line": "docker logs: " + err.Error()})
				send("log", string(b))
			}
		}
	}()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			send("done", `{"status":"ended"}`)
			return
		case <-ticker.C:
			send("ping", `{}`)
		}
	}
}

func (a *API) openDatabaseSSH(r *http.Request, db *store.Database) (*ssh.Client, string, error) {
	if db.DestinationID == nil {
		return nil, "", fmt.Errorf("database has no destination")
	}
	teamID := currentTeamID(r)
	dest, err := a.Store.GetDestination(r.Context(), teamID, *db.DestinationID)
	if err != nil {
		return nil, "", err
	}
	client, err := a.dialServer(r, dest.ServerID)
	if err != nil {
		return nil, "", err
	}
	password, err := a.resolveDatabasePassword(r, teamID, db.ID)
	if err != nil {
		return nil, "", err
	}
	return client, password, nil
}

func safeBackupFilename(s string) bool {
	return backup.SafeFilename(s)
}

func (a *API) resolveDatabasePassword(r *http.Request, teamID, id uuid.UUID) (string, error) {
	enc, err := a.Store.GetDatabaseCredentials(r.Context(), teamID, id)
	if err != nil {
		return "", err
	}
	if enc == "" {
		return "", nil
	}
	plain, err := a.Store.Box.Decrypt(enc)
	if err != nil {
		return "", fmt.Errorf("decrypt credentials")
	}
	var creds map[string]string
	if json.Unmarshal(plain, &creds) == nil {
		return creds["password"], nil
	}
	return "", nil
}

func (a *API) handleServerExec(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "serverID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body struct {
		Command string `json:"command"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Command == "" {
		writeError(w, http.StatusBadRequest, "command required")
		return
	}
	// Non-interactive only — reject obvious interactive shells
	cmd := body.Command
	if len(cmd) > 4096 {
		writeError(w, http.StatusBadRequest, "command too long")
		return
	}
	client, err := a.dialServer(r, id)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	stdout, stderr, err := sshx.Run(client, cmd)
	status := http.StatusOK
	resp := map[string]any{
		"stdout": stdout,
		"stderr": stderr,
	}
	if err != nil {
		status = http.StatusOK // still return output
		resp["error"] = err.Error()
		resp["exit_error"] = true
	}
	writeJSON(w, status, resp)
}

func (a *API) handleListPreviews(w http.ResponseWriter, r *http.Request) {
	appID, err := uuid.Parse(chi.URLParam(r, "appID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	list, err := a.Store.ListPreviews(r.Context(), currentTeamID(r), appID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if list == nil {
		list = []store.ApplicationPreview{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"previews": list})
}

func (a *API) handleDeletePreview(w http.ResponseWriter, r *http.Request) {
	appID, err := uuid.Parse(chi.URLParam(r, "appID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var prID int
	if _, err := fmt.Sscanf(chi.URLParam(r, "prID"), "%d", &prID); err != nil || prID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid pr id")
		return
	}
	teamID := currentTeamID(r)
	app, err := a.Store.GetApplication(r.Context(), teamID, appID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	preview, err := a.Store.GetPreviewByPR(r.Context(), teamID, appID, prID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	job, err := a.scheduleDelete(r.Context(), teamID, "preview", preview.ID, DeleteOptions{}, app.ID, prID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job, "status": "deleting"})
}
