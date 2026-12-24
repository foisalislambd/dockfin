package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/dockfin/dockfin/internal/backup"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

// requireSettingsAdmin guards instance-backup operations. The backup covers
// the whole instance database, so team-admin is not enough (see
// isInstanceAdmin).
func (a *API) requireSettingsAdmin(w http.ResponseWriter, r *http.Request) bool {
	return a.requireInstanceAdmin(w, r)
}

func (a *API) handleGetInstanceBackup(w http.ResponseWriter, r *http.Request) {
	if !a.requireSettingsAdmin(w, r) {
		return
	}
	cfg, err := a.Store.GetInstanceBackupConfig(r.Context())
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	execs, err := a.Store.ListInstanceBackupExecutions(r.Context(), 50)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if execs == nil {
		execs = []store.BackupExecution{}
	}
	container := cfg.Container
	detected := ""
	if target, err := backup.ResolveInstanceTarget(a.Cfg.DatabaseURL, container); err == nil {
		detected = target.Label
		container = target.Label // always the target dumps will use
	}
	user, password, dbName, _ := backup.ParseDatabaseURL(a.Cfg.DatabaseURL)
	if cfg.DBUser == "" {
		cfg.DBUser = user
	}
	if cfg.DBName == "" {
		cfg.DBName = dbName
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"backup": cfg,
		"runtime": map[string]any{
			"container":          container,
			"detected_container": detected,
			"data_dir":           a.Cfg.DataDir,
			"backup_dir":         backup.InstanceDumpDir(a.Cfg.DataDir),
			"db_password_set":    password != "",
		},
		"executions": execs,
	})
}

func (a *API) handleConfigureInstanceBackup(w http.ResponseWriter, r *http.Request) {
	if !a.requireSettingsAdmin(w, r) {
		return
	}
	user, _, dbName, err := backup.ParseDatabaseURL(a.Cfg.DatabaseURL)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "invalid database url")
		return
	}
	target, err := backup.ResolveInstanceTarget(a.Cfg.DatabaseURL, "")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	cfg, err := a.Store.ConfigureInstanceBackup(r.Context(), target.Label, user, dbName, "Dockfin database")
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backup": cfg, "status": "configured"})
}

func (a *API) handlePatchInstanceBackup(w http.ResponseWriter, r *http.Request) {
	if !a.requireSettingsAdmin(w, r) {
		return
	}
	var patch store.InstanceBackupPatch
	if err := decodeJSON(r, &patch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	cfg, err := a.Store.UpdateInstanceBackupConfig(r.Context(), patch)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeConflictDetail(w, err)
			return
		}
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backup": cfg})
}

func (a *API) handleRunInstanceBackup(w http.ResponseWriter, r *http.Request) {
	if !a.requireSettingsAdmin(w, r) {
		return
	}
	cfg, err := a.Store.GetInstanceBackupConfig(r.Context())
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if !cfg.Configured {
		writeError(w, http.StatusBadRequest, "configure instance backup first")
		return
	}
	job, err := a.Store.EnqueueJob(r.Context(), currentTeamID(r), "instance_backup", []byte("{}"))
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job, "status": "queued"})
}

func (a *API) handleListInstanceBackupExecutions(w http.ResponseWriter, r *http.Request) {
	if !a.requireSettingsAdmin(w, r) {
		return
	}
	list, err := a.Store.ListInstanceBackupExecutions(r.Context(), 50)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if list == nil {
		list = []store.BackupExecution{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"executions": list})
}

func (a *API) handleRestoreInstanceBackup(w http.ResponseWriter, r *http.Request) {
	if !a.requireSettingsAdmin(w, r) {
		return
	}
	var body struct {
		ExecutionID string `json:"execution_id"`
		Filename    string `json:"filename"`
		Confirm     string `json:"confirm"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if strings.TrimSpace(body.Confirm) != "RESTORE" {
		writeError(w, http.StatusBadRequest, `confirm must be "RESTORE"`)
		return
	}
	cfg, err := a.Store.GetInstanceBackupConfig(r.Context())
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if !cfg.Configured {
		writeError(w, http.StatusBadRequest, "configure instance backup first")
		return
	}
	filename := strings.TrimSpace(body.Filename)
	if body.ExecutionID != "" {
		eid, err := uuid.Parse(body.ExecutionID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid execution_id")
			return
		}
		ex, err := a.Store.GetInstanceBackupExecution(r.Context(), eid)
		if err != nil {
			mapStoreErr(w, err)
			return
		}
		if ex.Status != "finished" {
			writeError(w, http.StatusBadRequest, "only finished backups can be restored")
			return
		}
		filename = ex.Filename
	}
	user, password, dbName, err := backup.ParseDatabaseURL(a.Cfg.DatabaseURL)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cfg.DBUser != "" {
		user = cfg.DBUser
	}
	if cfg.DBName != "" {
		dbName = cfg.DBName
	}
	target, err := backup.ResolveInstanceTarget(a.Cfg.DatabaseURL, cfg.Container)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := backup.RestoreInstance(a.Cfg.DataDir, target, user, password, dbName, filename); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "restored", "filename": filename})
}

func (a *API) executeInstanceBackup(ctx context.Context, teamID uuid.UUID, cfg *store.InstanceBackupConfig) (*store.BackupExecution, error) {
	user, password, dbName, err := backup.ParseDatabaseURL(a.Cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	if cfg.DBUser != "" {
		user = cfg.DBUser
	}
	if cfg.DBName != "" {
		dbName = cfg.DBName
	}
	target, err := backup.ResolveInstanceTarget(a.Cfg.DatabaseURL, cfg.Container)
	if err != nil {
		return nil, err
	}

	filename := backup.InstanceDumpFilename()
	execRow, err := a.Store.CreateInstanceBackupExecution(ctx, teamID, filename)
	if err != nil {
		return nil, err
	}
	done := false
	defer func() {
		if !done {
			_ = a.Store.FinishBackupExecution(context.Background(), execRow.ID, "failed", 0, "interrupted")
		}
	}()

	_, size, err := backup.DumpInstance(a.Cfg.DataDir, target, user, password, dbName, filename)
	if err != nil {
		_ = a.Store.FinishBackupExecution(ctx, execRow.ID, "failed", 0, err.Error())
		done = true
		return nil, err
	}
	if err := a.Store.FinishBackupExecution(ctx, execRow.ID, "finished", size, ""); err != nil {
		done = true
		return nil, err
	}
	done = true
	_ = backup.EnforceLocalRetention(a.Cfg.DataDir, cfg.Retention)

	out, err := a.Store.GetBackupExecution(ctx, teamID, execRow.ID)
	if err != nil {
		list, lerr := a.Store.ListInstanceBackupExecutions(ctx, 5)
		if lerr == nil {
			for i := range list {
				if list[i].ID == execRow.ID {
					return &list[i], nil
				}
			}
		}
		execRow.Filename = filename
		execRow.Status = "finished"
		execRow.SizeBytes = size
		return execRow, nil
	}
	return out, nil
}
