package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dockfin/dockfin/internal/backup"
	"github.com/dockfin/dockfin/internal/githubrunner"
	"github.com/dockfin/dockfin/internal/proxy"
	"github.com/dockfin/dockfin/internal/services"
	"github.com/dockfin/dockfin/internal/sshdial"
	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/terminal"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

type Runner struct {
	Store       *store.Store
	SSH         *sshx.Pool
	Logger      *slog.Logger
	DataDir     string
	DatabaseURL string
	cancel      context.CancelFunc
	started     atomic.Bool
	// Guards so a slow health/proxy/reconcile pass cannot stack up or
	// block the minute tick (which would skip cron minutes entirely).
	healthMu    sync.Mutex
	alertsMu    sync.Mutex
	repairMu    sync.Mutex
	reconcileMu sync.Mutex
	// Bounds concurrent scheduled task/backup executions so one tenant
	// with many every-minute jobs cannot fan out unbounded SSH/docker
	// work and starve the panel and other tenants.
	semOnce sync.Once
	sem     chan struct{}
}

const maxConcurrentScheduled = 8

func (r *Runner) runBounded(ctx context.Context, fn func()) {
	r.semOnce.Do(func() { r.sem = make(chan struct{}, maxConcurrentScheduled) })
	go func() {
		select {
		case r.sem <- struct{}{}:
			defer func() { <-r.sem }()
			fn()
		case <-ctx.Done():
		}
	}()
}

func New(st *store.Store, pool *sshx.Pool, logger *slog.Logger, dataDir, databaseURL string) *Runner {
	if logger == nil {
		logger = slog.Default()
	}
	return &Runner{Store: st, SSH: pool, Logger: logger, DataDir: dataDir, DatabaseURL: databaseURL}
}

func (r *Runner) Start(ctx context.Context) {
	if !r.started.CompareAndSwap(false, true) {
		return
	}
	ctx, r.cancel = context.WithCancel(ctx)
	go r.loop(ctx)
}

func (r *Runner) Stop() {
	if r.cancel != nil {
		r.cancel()
	}
}

// minuteWait is the delay until the next local-minute boundary.
func minuteWait(now time.Time) time.Duration {
	wait := now.Truncate(time.Minute).Add(time.Minute).Sub(now)
	if wait <= 0 {
		return time.Minute
	}
	return wait
}

func (r *Runner) loop(ctx context.Context) {
	timer := time.NewTimer(minuteWait(time.Now()))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			r.tickSafe(ctx)
			// Re-align to the wall-clock minute instead of Reset(minute):
			// a fixed reset drifts by the tick duration every minute and
			// eventually skips a cron minute altogether.
			timer.Reset(minuteWait(time.Now()))
		}
	}
}

// tickSafe runs one tick; a panic in any job must not kill the scheduler
// (and with it every other tenant's backups and tasks).
func (r *Runner) tickSafe(ctx context.Context) {
	defer func() {
		if rec := recover(); rec != nil {
			r.Logger.Error("scheduler tick panic", "panic", rec)
		}
	}()
	r.tick(ctx)
}

func (r *Runner) tick(ctx context.Context) {
	// Use local wall clock so cron expressions match the host timezone
	// (same clock used to align the ticker).
	minute := time.Now().Truncate(time.Minute)
	r.runTasks(ctx, minute)
	r.runBackups(ctx, minute)
	r.runInstanceBackup(ctx, minute)
	r.runDockerCleanups(ctx, minute)
	r.runAutoUpdate(ctx, minute)
	// Slow SSH passes run off-tick (guarded against overlap) so they
	// cannot delay or skip the next minute's cron jobs.
	go r.guarded(ctx, &r.repairMu, "proxy repair", r.repairProxyNetworks)
	go r.guarded(ctx, &r.healthMu, "server health", r.runServerHealth)
	go r.guarded(ctx, &r.alertsMu, "alert rules", r.runAlertRules)
	go r.guarded(ctx, &r.reconcileMu, "runner reconcile", func(ctx context.Context) {
		githubrunner.Reconcile(ctx, r.Store, r.SSH, r.Logger)
	})
}

func (r *Runner) guarded(ctx context.Context, mu *sync.Mutex, name string, fn func(context.Context)) {
	if !mu.TryLock() {
		return
	}
	defer mu.Unlock()
	defer func() {
		if rec := recover(); rec != nil {
			r.Logger.Error("scheduler job panic", "job", name, "panic", rec)
		}
	}()
	fn(ctx)
}

// finishTask/finishBackup record a terminal state even when the scheduler
// context was cancelled mid-job; otherwise executions stick in "running".
func (r *Runner) finishTask(ctx context.Context, execID uuid.UUID, status, out string) {
	if ctx.Err() != nil {
		ctx = context.Background()
	}
	if err := r.Store.FinishTaskExecution(ctx, execID, status, out); err != nil {
		r.Logger.Error("finish task execution", "exec", execID, "err", err)
	}
}

func (r *Runner) finishBackup(ctx context.Context, execID uuid.UUID, status string, size int64, msg string) {
	if ctx.Err() != nil {
		ctx = context.Background()
	}
	if err := r.Store.FinishBackupExecution(ctx, execID, status, size, msg); err != nil {
		r.Logger.Error("finish backup execution", "exec", execID, "err", err)
	}
}

func (r *Runner) runTasks(ctx context.Context, minute time.Time) {
	tasks, err := r.Store.ListEnabledScheduledTasks(ctx)
	if err != nil {
		r.Logger.Error("list scheduled tasks", "err", err)
		return
	}
	for _, t := range tasks {
		if !Matches(t.Frequency, minute) {
			continue
		}
		// Atomic claim: advisory-locked check+insert, so concurrent
		// ticks/replicas cannot double-run the same minute.
		execID, claimed, err := r.Store.ClaimTaskExecution(ctx, t.TeamID, t.ID, minute)
		if err != nil {
			r.Logger.Error("claim task execution", "task", t.ID, "err", err)
			continue
		}
		if !claimed {
			continue
		}
		task := t
		r.runBounded(ctx, func() { r.executeTask(ctx, task, execID) })
	}
}

// ExecuteTaskNow runs a scheduled task immediately (manual trigger from the UI).
func (r *Runner) ExecuteTaskNow(ctx context.Context, t store.ScheduledTaskRow, execID uuid.UUID) {
	r.executeTask(ctx, t, execID)
}

func (r *Runner) executeTask(ctx context.Context, t store.ScheduledTaskRow, execID uuid.UUID) {
	done := false
	defer func() {
		if rec := recover(); rec != nil {
			r.Logger.Error("scheduled task panic", "task", t.ID, "panic", rec)
		}
		if !done {
			_ = r.Store.FinishTaskExecution(context.Background(), execID, "failed", "interrupted")
		}
	}()

	client, container, err := r.dialForResource(ctx, t.TeamID, t.ResourceType, t.ResourceID)
	if err != nil {
		r.finishTask(ctx, execID, "failed", err.Error())
		done = true
		return
	}
	// Always resolve ownership, including the default container: a custom
	// consistent name is not proof the container belongs to this resource
	// (another tenant may own a container with the same name), so it needs
	// the compose-project label check like any named container.
	{
		resolved, owned := resolveOwnedContainer(t.ResourceType, t.ResourceID, t.Container, container)
		if resolved == "" {
			r.finishTask(ctx, execID, "failed", "container is not part of this resource")
			done = true
			return
		}
		if !owned {
			project := taskComposeProject(t.ResourceType, t.ResourceID)
			label, err := composeProjectLabel(client, resolved)
			if err != nil || project == "" || label != project {
				r.finishTask(ctx, execID, "failed", "container is not part of this resource")
				done = true
				return
			}
		}
		container = resolved
	}
	// Always run inside a container — never fall through to a raw host shell
	// (that would execute arbitrary cron commands on the VPS).
	if container == "" || reservedTaskContainer(container) {
		r.finishTask(ctx, execID, "failed", "no container resolved for scheduled task")
		done = true
		return
	}
	cmd := fmt.Sprintf("docker exec %s sh -lc %s", shellQuote(container), shellQuote(t.Command))
	// Context-bound so Stop/shutdown can interrupt a hung task instead of
	// leaking the goroutine (and the remote command) forever.
	stdout, stderr, err := sshx.RunArgsContext(ctx, client, "sh", "-lc", cmd)
	out := strings.TrimSpace(stdout + "\n" + stderr)
	if len(out) > 8000 {
		out = strings.ToValidUTF8(out[:8000], "") + "…"
	}
	status := "finished"
	if err != nil {
		status = "failed"
		if out == "" {
			out = err.Error()
		} else {
			out = out + "\n" + err.Error()
		}
	}
	r.finishTask(ctx, execID, status, out)
	done = true
	r.Logger.Info("scheduled task ran", "task", t.ID, "name", t.Name, "status", status)
}

func (r *Runner) runInstanceBackup(ctx context.Context, minute time.Time) {
	cfg, err := r.Store.GetInstanceBackupConfig(ctx)
	if err != nil || !cfg.Configured || !cfg.Enabled {
		return
	}
	if !Matches(cfg.Frequency, minute) {
		return
	}
	teamID, err := r.Store.FirstTeamID(ctx)
	if err != nil {
		r.Logger.Error("instance backup team", "err", err)
		return
	}
	user, password, dbName, err := backup.ParseDatabaseURL(r.DatabaseURL)
	if err != nil {
		r.Logger.Error("instance backup db url", "err", err)
		return
	}
	if cfg.DBUser != "" {
		user = cfg.DBUser
	}
	if cfg.DBName != "" {
		dbName = cfg.DBName
	}
	target, err := backup.ResolveInstanceTarget(r.DatabaseURL, cfg.Container)
	if err != nil {
		r.Logger.Error("instance backup container", "err", err)
		return
	}
	filename := backup.InstanceDumpFilename()
	execRow, claimed, err := r.Store.ClaimInstanceBackupExecution(ctx, teamID, filename, minute)
	if err != nil {
		r.Logger.Error("instance backup execution", "err", err)
		return
	}
	if !claimed {
		return
	}
	// The execution row claims this minute; dump off-tick so a slow
	// pg_dump cannot block or skip other cron jobs.
	go func() {
		done := false
		defer func() {
			if rec := recover(); rec != nil {
				r.Logger.Error("instance backup panic", "panic", rec)
			}
			if !done {
				_ = r.Store.FinishBackupExecution(context.Background(), execRow.ID, "failed", 0, "interrupted")
			}
		}()
		_, size, err := backup.DumpInstance(r.DataDir, target, user, password, dbName, filename)
		if err != nil {
			r.finishBackup(ctx, execRow.ID, "failed", 0, err.Error())
			done = true
			r.Logger.Error("instance backup dump", "err", err)
			return
		}
		r.finishBackup(ctx, execRow.ID, "finished", size, "")
		done = true
		if err := backup.EnforceLocalRetention(r.DataDir, cfg.Retention); err != nil {
			r.Logger.Error("instance backup retention", "err", err)
		}
		r.Logger.Info("instance backup finished", "file", filename, "bytes", size)
	}()
}

// claimBackup atomically claims this backup's minute; a nil execution
// with nil error means another replica/tick already owns it.
func (r *Runner) claimBackup(ctx context.Context, teamID, sid uuid.UUID, minute time.Time, resourceType string, resourceID uuid.UUID, filename string) (*store.BackupExecution, error) {
	exec, claimed, err := r.Store.ClaimBackupExecutionScheduled(ctx, teamID, sid, resourceType, resourceID, filename, minute)
	if err != nil || !claimed {
		if err == nil {
			err = errMinuteClaimed
		}
		return nil, err
	}
	return exec, nil
}

var errMinuteClaimed = fmt.Errorf("minute already claimed")

func (r *Runner) runBackups(ctx context.Context, minute time.Time) {
	list, err := r.Store.ListEnabledScheduledBackups(ctx)
	if err != nil {
		r.Logger.Error("list scheduled backups", "err", err)
		return
	}
	for _, b := range list {
		if !Matches(b.Frequency, minute) {
			continue
		}
		sid := b.ID
		if b.ResourceType == "service" {
			filename := backup.DefaultServiceBackupFilename(b.ResourceID.String())
			exec, err := r.claimBackup(ctx, b.TeamID, sid, minute, "service", b.ResourceID, filename)
			if err != nil {
				r.Logger.Error("create service backup execution", "err", err)
				continue
			}
			row := b
			r.runBounded(ctx, func() { r.executeServiceBackup(ctx, row, exec.ID, filename) })
			continue
		}
		if b.ResourceType == "application" {
			filename := backup.DefaultAppBackupFilename(b.ResourceID.String())
			exec, err := r.claimBackup(ctx, b.TeamID, sid, minute, "application", b.ResourceID, filename)
			if err != nil {
				r.Logger.Error("create app backup execution", "err", err)
				continue
			}
			row := b
			r.runBounded(ctx, func() { r.executeApplicationBackup(ctx, row, exec.ID, filename) })
			continue
		}
		if b.ResourceType != "database" {
			exec, err := r.claimBackup(ctx, b.TeamID, sid, minute, b.ResourceType, b.ResourceID, "skipped")
			if err == nil {
				r.finishBackup(ctx, exec.ID, "failed", 0, "unsupported resource_type")
			}
			continue
		}
		db, err := r.Store.GetDatabase(ctx, b.TeamID, b.ResourceID)
		if err != nil {
			exec, cerr := r.claimBackup(ctx, b.TeamID, sid, minute, "database", b.ResourceID, "skipped")
			if cerr == nil {
				r.finishBackup(ctx, exec.ID, "failed", 0, err.Error())
			}
			continue
		}
		if !backup.DumpSupported(db.Engine) {
			exec, err := r.claimBackup(ctx, b.TeamID, sid, minute, "database", db.ID, "skipped")
			if err == nil {
				r.finishBackup(ctx, exec.ID, "failed", 0, fmt.Sprintf("scheduled backup does not support engine %q", db.Engine))
			}
			continue
		}
		filename := backup.DefaultFilename(db.Engine, db.ID.String())
		exec, err := r.claimBackup(ctx, b.TeamID, sid, minute, "database", db.ID, filename)
		if err != nil {
			r.Logger.Error("create backup execution", "err", err)
			continue
		}
		dests, retention := store.DestinationIDs(b.S3StorageID, b.S3StorageIDs), b.Retention
		r.runBounded(ctx, func() { r.executeBackup(ctx, db, exec.ID, filename, dests, retention) })
	}
}

func (r *Runner) executeBackup(ctx context.Context, db *store.Database, execID uuid.UUID, filename string, destinations []uuid.UUID, retention int) {
	done := false
	defer func() {
		if rec := recover(); rec != nil {
			r.Logger.Error("backup panic", "exec", execID, "panic", rec)
		}
		if !done {
			_ = r.Store.FinishBackupExecution(context.Background(), execID, "failed", 0, "interrupted")
		}
	}()

	client, password, err := r.dialDatabase(ctx, db)
	if err != nil {
		r.finishBackup(ctx, execID, "failed", 0, err.Error())
		done = true
		return
	}
	path := backup.DumpPath(filename)
	container := "dockfin-db-" + db.ID.String()
	if err := backup.DumpDatabase(client, db.Engine, container, password, path); err != nil {
		r.finishBackup(ctx, execID, "failed", 0, err.Error())
		done = true
		return
	}
	size := backup.FileSize(client, path)
	r.finishBackup(ctx, execID, "finished", size, "")
	done = true
	r.Logger.Info("scheduled backup finished", "db", db.ID, "file", filename, "bytes", size)
	if err := backup.EnforceRemoteRetention(client, db.Engine, db.ID.String(), retention); err != nil {
		r.Logger.Error("backup retention", "db", db.ID, "err", err)
	}

	r.replicateBackup(ctx, client, db.TeamID, execID, path, "backups/"+db.ID.String()+"/"+filename, destinations)
}

func (r *Runner) executeApplicationBackup(ctx context.Context, b store.ScheduledBackupRow, execID uuid.UUID, filename string) {
	done := false
	defer func() {
		if rec := recover(); rec != nil {
			r.Logger.Error("backup panic", "exec", execID, "panic", rec)
		}
		if !done {
			_ = r.Store.FinishBackupExecution(context.Background(), execID, "failed", 0, "interrupted")
		}
	}()

	app, err := r.Store.GetApplication(ctx, b.TeamID, b.ResourceID)
	if err != nil {
		r.finishBackup(ctx, execID, "failed", 0, err.Error())
		done = true
		return
	}
	if app.DestinationID == nil {
		r.finishBackup(ctx, execID, "failed", 0, "application has no destination")
		done = true
		return
	}
	client, err := r.dialDestination(ctx, b.TeamID, *app.DestinationID)
	if err != nil {
		r.finishBackup(ctx, execID, "failed", 0, err.Error())
		done = true
		return
	}

	path := backup.AppVolumeArchivePath(app.ID.String(), filename)
	var paths []string
	vols, err := r.Store.ListVolumes(ctx, b.TeamID, "application", app.ID)
	if err != nil {
		r.finishBackup(ctx, execID, "failed", 0, err.Error())
		done = true
		return
	}
	if b.VolumeID != nil {
		for _, v := range vols {
			if v.ID == *b.VolumeID {
				host := strings.TrimSpace(v.HostPath)
				if host == "" {
					if !backup.SafeFilename(v.Name) {
						r.finishBackup(ctx, execID, "failed", 0, "invalid volume name")
						done = true
						return
					}
					host = "/data/dockfin/applications/" + app.ID.String() + "/volumes/" + v.Name
				}
				paths = append(paths, host)
				break
			}
		}
		if len(paths) == 0 {
			r.finishBackup(ctx, execID, "failed", 0, "volume not found")
			done = true
			return
		}
	} else if len(vols) > 0 {
		// Prefer the parent volumes dir when present to avoid packing parent+children twice.
		parent := "/data/dockfin/applications/" + app.ID.String() + "/volumes"
		allUnderParent := true
		var leafs []string
		for _, v := range vols {
			host := strings.TrimSpace(v.HostPath)
			if host == "" {
				host = parent + "/" + v.Name
			}
			leafs = append(leafs, host)
			if !strings.HasPrefix(host, parent+"/") && host != parent {
				allUnderParent = false
			}
		}
		if allUnderParent {
			paths = []string{parent}
		} else {
			paths = leafs
		}
	} else {
		paths = []string{"/data/dockfin/applications/" + app.ID.String() + "/volumes"}
	}
	paths = backup.FilterExistingPaths(client, paths)
	var namedVolumes []string
	if b.VolumeID == nil {
		// Compose apps keep data in named Docker volumes, which the
		// host-path list above does not cover.
		var derr error
		namedVolumes, derr = backup.DiscoverNamedVolumes(client, "dockfin-"+app.ID.String()[:8], app.DockerCompose, app.DockerComposeRaw)
		if derr != nil {
			r.finishBackup(ctx, execID, "failed", 0, derr.Error())
			done = true
			return
		}
	}
	if len(paths) == 0 && len(namedVolumes) == 0 {
		r.finishBackup(ctx, execID, "failed", 0, "no volume paths or named volumes found on server — deploy first or add volumes")
		done = true
		return
	}
	if err := backup.CreateVolumeArchive(client, path, paths, namedVolumes); err != nil {
		r.finishBackup(ctx, execID, "failed", 0, err.Error())
		done = true
		return
	}
	size := backup.FileSize(client, path)
	r.finishBackup(ctx, execID, "finished", size, "")
	done = true
	r.Logger.Info("application backup finished", "app", app.ID, "file", filename, "bytes", size)
	if err := backup.EnforceAppBackupRetention(client, app.ID.String(), b.Retention); err != nil {
		r.Logger.Error("app backup retention", "app", app.ID, "err", err)
	}

	r.replicateBackup(ctx, client, app.TeamID, execID, path, "backups/applications/"+app.ID.String()+"/"+filename, store.DestinationIDs(b.S3StorageID, b.S3StorageIDs))
}

func (r *Runner) executeServiceBackup(ctx context.Context, b store.ScheduledBackupRow, execID uuid.UUID, filename string) {
	done := false
	defer func() {
		if rec := recover(); rec != nil {
			r.Logger.Error("backup panic", "exec", execID, "panic", rec)
		}
		if !done {
			_ = r.Store.FinishBackupExecution(context.Background(), execID, "failed", 0, "interrupted")
		}
	}()
	svc, err := r.Store.GetService(ctx, b.TeamID, b.ResourceID)
	if err != nil {
		r.finishBackup(ctx, execID, "failed", 0, err.Error())
		done = true
		return
	}
	var serverID uuid.UUID
	if svc.DestinationID != nil {
		dest, derr := r.Store.GetDestination(ctx, b.TeamID, *svc.DestinationID)
		if derr != nil {
			r.finishBackup(ctx, execID, "failed", 0, derr.Error())
			done = true
			return
		}
		serverID = dest.ServerID
	} else if svc.ServerID != nil {
		serverID = *svc.ServerID
	} else {
		r.finishBackup(ctx, execID, "failed", 0, "service has no server or destination")
		done = true
		return
	}
	client, err := r.dialServer(ctx, b.TeamID, serverID)
	if err != nil {
		r.finishBackup(ctx, execID, "failed", 0, err.Error())
		done = true
		return
	}
	hostDir := "/data/dockfin/services/" + svc.ID.String()
	paths := backup.FilterExistingPaths(client, []string{hostDir})
	// One-click services keep their data in named Docker volumes;
	// tarring only the host dir would miss it.
	namedVolumes, derr := backup.DiscoverNamedVolumes(client, "dockfin-svc-"+svc.ID.String()[:8], svc.DockerCompose, svc.DockerComposeRaw)
	if derr != nil {
		r.finishBackup(ctx, execID, "failed", 0, derr.Error())
		done = true
		return
	}
	if len(paths) == 0 && len(namedVolumes) == 0 {
		r.finishBackup(ctx, execID, "failed", 0, "no service files or named volumes found on server — deploy first")
		done = true
		return
	}
	out := backup.ServiceVolumeArchivePath(svc.ID.String(), filename)
	if err := backup.CreateVolumeArchive(client, out, paths, namedVolumes); err != nil {
		r.finishBackup(ctx, execID, "failed", 0, err.Error())
		done = true
		return
	}
	size := backup.FileSize(client, out)
	r.finishBackup(ctx, execID, "finished", size, "")
	done = true
	if err := backup.EnforceServiceBackupRetention(client, svc.ID.String(), b.Retention); err != nil {
		r.Logger.Error("service backup retention", "service", svc.ID, "err", err)
	}
	r.replicateBackup(ctx, client, svc.TeamID, execID, out, "backups/services/"+svc.ID.String()+"/"+filename, store.DestinationIDs(b.S3StorageID, b.S3StorageIDs))
}

func (r *Runner) replicateBackup(ctx context.Context, client *ssh.Client, teamID, execID uuid.UUID, remotePath, objectKey string, ids []uuid.UUID) {
	if len(ids) == 0 {
		return
	}
	var failed []string
	for _, id := range ids {
		name := id.String()
		uploaded := false
		key := ""
		message := ""
		err := r.copyBackupToS3(ctx, client, teamID, remotePath, objectKey, id)
		if st, getErr := r.Store.GetS3Storage(ctx, teamID, id); getErr == nil && st.Name != "" {
			name = st.Name
		}
		if err != nil {
			message = backup.RedactS3Message(err.Error())
			failed = append(failed, name+": "+message)
			r.Logger.Error("s3 replica failed", "storage", id, "err", message)
		} else {
			uploaded = true
			key = objectKey
		}
		if recErr := r.Store.RecordBackupS3Replica(ctx, execID, id, name, uploaded, key, message); recErr != nil {
			failed = append(failed, name+": could not record the upload result")
			r.Logger.Error("record s3 replica", "storage", id, "err", recErr)
		}
	}
	if err := r.Store.RefreshBackupS3Summary(ctx, execID); err != nil {
		r.Logger.Error("s3 replica summary", "err", err)
	}
	if len(failed) > 0 {
		if err := r.Store.MarkBackupS3Incomplete(ctx, execID); err != nil {
			r.Logger.Error("s3 replica incomplete", "err", err)
		}
		if err := r.Store.NoteBackupS3Failure(ctx, execID, strings.Join(failed, "; ")); err != nil {
			r.Logger.Error("s3 replica note", "err", err)
		}
	}
}

func (r *Runner) copyBackupToS3(ctx context.Context, client *ssh.Client, teamID uuid.UUID, remotePath, objectKey string, s3ID uuid.UUID) error {
	st, err := r.Store.GetS3Storage(ctx, teamID, s3ID)
	if err != nil {
		return err
	}
	akEnc, skEnc, err := r.Store.GetS3StorageSecrets(ctx, teamID, s3ID)
	if err != nil {
		return err
	}
	accessKey, err := r.Store.DecryptStringAAD(akEnc, store.S3StorageAccessKeyAAD(s3ID))
	if err != nil {
		return fmt.Errorf("decrypt access key: %w", err)
	}
	secretKey, err := r.Store.DecryptStringAAD(skEnc, store.S3StorageSecretKeyAAD(s3ID))
	if err != nil {
		return fmt.Errorf("decrypt secret key: %w", err)
	}
	return backup.UploadRemoteToS3(client, remotePath, objectKey, backup.S3Creds{
		Endpoint:  st.Endpoint,
		Bucket:    st.Bucket,
		Region:    st.Region,
		AccessKey: accessKey,
		SecretKey: secretKey,
		PathStyle: st.PathStyle,
	})
}

func (r *Runner) dialForResource(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID) (*ssh.Client, string, error) {
	switch resourceType {
	case "application":
		app, err := r.Store.GetApplication(ctx, teamID, resourceID)
		if err != nil {
			return nil, "", err
		}
		if app.DestinationID == nil {
			return nil, "", fmt.Errorf("application has no destination")
		}
		client, err := r.dialDestination(ctx, teamID, *app.DestinationID)
		return client, applicationTaskContainer(app), err
	case "database":
		db, err := r.Store.GetDatabase(ctx, teamID, resourceID)
		if err != nil {
			return nil, "", err
		}
		if db.DestinationID == nil {
			return nil, "", fmt.Errorf("database has no destination")
		}
		client, err := r.dialDestination(ctx, teamID, *db.DestinationID)
		return client, "dockfin-db-" + db.ID.String(), err
	case "service":
		svc, err := r.Store.GetService(ctx, teamID, resourceID)
		if err != nil {
			return nil, "", err
		}
		var client *ssh.Client
		switch {
		case svc.ServerID != nil:
			client, err = r.dialServer(ctx, teamID, *svc.ServerID)
		case svc.DestinationID != nil:
			client, err = r.dialDestination(ctx, teamID, *svc.DestinationID)
		default:
			return nil, "", fmt.Errorf("service has no server or destination")
		}
		if err != nil {
			return nil, "", err
		}
		compose := svc.DockerCompose
		if compose == "" {
			compose = svc.DockerComposeRaw
		}
		return client, defaultServiceContainer(svc.ID, compose), nil
	default:
		return nil, "", fmt.Errorf("unsupported resource_type %s", resourceType)
	}
}

// defaultServiceContainer picks the first compose unit container name for a stack.
func defaultServiceContainer(serviceID uuid.UUID, composeYAML string) string {
	units := services.ParseComposeUnits(composeYAML)
	if len(units) == 0 {
		return ""
	}
	return fmt.Sprintf("dockfin-svc-%s-%s-1", serviceID.String()[:8], units[0].Name)
}

// applicationTaskContainer is the non-preview container name a scheduled task
// runs in. It follows the same custom-name rule as a normal deploy.
func applicationTaskContainer(app *store.Application) string {
	if app == nil {
		return ""
	}
	if app.IsConsistentContainerNameEnabled {
		custom := sanitizeTaskContainer(app.CustomInternalName)
		if custom != "" && !reservedTaskContainer(custom) && !reservedTaskContainer("dockfin-"+custom) {
			if strings.HasPrefix(custom, "dockfin-") {
				return custom
			}
			return "dockfin-" + custom
		}
	}
	return "dockfin-" + app.ID.String()
}

func sanitizeTaskContainer(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_'
		if ok {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 63 {
		out = strings.Trim(out[:63], "-")
	}
	return out
}

func reservedTaskContainer(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "dockfin", "dockfin-proxy", "dockfin-sentinel", "dockfin-maintenance", "dockfin-cloudflared", "dockfin-db", "dockfin-buildkit", "compose-postgres-1", "dockfin-postgres-1", "coolify-db", "postgres":
		return true
	default:
		return false
	}
}

// resolveOwnedContainer maps a scheduled-task container to a Docker name.
// The bool is true when the name is statically this resource's container.
// A false bool with a non-empty name still needs a compose-project label check,
// so a custom container_name cannot be another workload or the edge proxy.
func resolveOwnedContainer(resourceType string, resourceID uuid.UUID, named, fallback string) (string, bool) {
	named = strings.TrimPrefix(strings.TrimSpace(named), "/")
	if named == "" {
		named = strings.TrimSpace(fallback)
	}
	if !terminal.ValidContainerName(named) || reservedTaskContainer(named) {
		return "", false
	}
	id := resourceID.String()
	switch resourceType {
	case "database":
		if named == "dockfin-db-"+id {
			return named, true
		}
		return "", false
	case "service":
		prefix := "dockfin-svc-" + id[:8] + "-"
		if strings.HasPrefix(named, prefix) {
			return named, true
		}
		if isComposeUnit(named) {
			return prefix + named + "-1", true
		}
		return named, false
	case "application":
		// Only the full-id names are statically owned. A custom consistent
		// name (fallback) or an 8-char id prefix can belong to another
		// resource, so those fall through to the compose label check.
		if named == "dockfin-"+id || strings.HasPrefix(named, "dockfin-"+id+"-") {
			return named, true
		}
		return named, false
	default:
		return "", false
	}
}

func isComposeUnit(name string) bool {
	if name == "" || len(name) > 63 || strings.HasPrefix(name, "dockfin-") {
		return false
	}
	return terminal.ValidContainerName(name)
}

func taskComposeProject(resourceType string, resourceID uuid.UUID) string {
	switch resourceType {
	case "service":
		return "dockfin-svc-" + resourceID.String()[:8]
	case "application":
		return "dockfin-" + resourceID.String()[:8]
	default:
		return ""
	}
}

func composeProjectLabel(client *ssh.Client, name string) (string, error) {
	out, _, err := sshx.RunArgs(client, "docker", "inspect", "-f", `{{index .Config.Labels "com.docker.compose.project"}}`, name)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (r *Runner) dialDatabase(ctx context.Context, db *store.Database) (*ssh.Client, string, error) {
	if db.DestinationID == nil {
		return nil, "", fmt.Errorf("database has no destination")
	}
	client, err := r.dialDestination(ctx, db.TeamID, *db.DestinationID)
	if err != nil {
		return nil, "", err
	}
	enc, err := r.Store.GetDatabaseCredentials(ctx, db.TeamID, db.ID)
	if err != nil {
		return nil, "", err
	}
	password := ""
	if enc != "" {
		plain, err := r.Store.Box.Decrypt(enc)
		if err != nil {
			return nil, "", fmt.Errorf("decrypt credentials")
		}
		var creds map[string]string
		if err := json.Unmarshal(plain, &creds); err != nil {
			return nil, "", fmt.Errorf("decode database credentials")
		}
		password = creds["password"]
	}
	return client, password, nil
}

func (r *Runner) dialDestination(ctx context.Context, teamID, destID uuid.UUID) (*ssh.Client, error) {
	dest, err := r.Store.GetDestination(ctx, teamID, destID)
	if err != nil {
		return nil, err
	}
	return r.dialServer(ctx, teamID, dest.ServerID)
}

func (r *Runner) dialServer(ctx context.Context, teamID, serverID uuid.UUID) (*ssh.Client, error) {
	return sshdial.DialClient(ctx, r.Store, r.SSH, teamID, serverID)
}

func (r *Runner) repairProxyNetworks(ctx context.Context) {
	servers, err := r.Store.ListServersForProxyRepair(ctx)
	if err != nil {
		r.Logger.Error("list servers for proxy repair", "err", err)
		return
	}
	for i := range servers {
		srv := servers[i]
		client, err := r.dialServer(ctx, srv.TeamID, srv.ID)
		if err != nil {
			r.Logger.Debug("proxy repair dial", "server", srv.ID, "err", err)
			continue
		}
		if err := proxy.EnsureProxyJoinedResourceNetworks(client); err != nil {
			r.Logger.Warn("proxy network repair", "server", srv.ID, "err", err)
		}
	}
}

func (r *Runner) runDockerCleanups(ctx context.Context, minute time.Time) {
	servers, err := r.Store.ListServersForDockerCleanup(ctx)
	if err != nil {
		r.Logger.Error("list servers for docker cleanup", "err", err)
		return
	}
	for _, s := range servers {
		if !Matches(s.Frequency, minute) {
			continue
		}
		ops, err := r.Store.GetServerOpsSettings(ctx, s.TeamID, s.ServerID)
		if err != nil {
			continue
		}
		exec, claimed, err := r.Store.ClaimDockerCleanupExecution(ctx, s.TeamID, s.ServerID, minute)
		if err != nil {
			r.Logger.Error("claim docker cleanup execution", "server", s.ServerID, "err", err)
			continue
		}
		if !claimed {
			continue
		}
		go func(teamID, serverID, execID uuid.UUID, force bool, threshold int) {
			defer func() {
				if rec := recover(); rec != nil {
					r.Logger.Error("docker cleanup panic", "exec", execID, "panic", rec)
					_ = r.Store.FinishDockerCleanupExecution(context.Background(), execID, "failed", "interrupted")
				}
			}()
			client, err := r.dialServer(ctx, teamID, serverID)
			if err != nil {
				_ = r.Store.FinishDockerCleanupExecution(context.Background(), execID, "failed", err.Error())
				return
			}
			msg, runErr := scheduledDockerCleanup(client, force, threshold)
			status := "finished"
			if runErr != nil {
				status = "failed"
				if msg == "" {
					msg = runErr.Error()
				} else {
					msg += "; " + runErr.Error()
				}
			}
			_ = r.Store.FinishDockerCleanupExecution(context.Background(), execID, status, msg)
		}(s.TeamID, s.ServerID, exec.ID, ops.ForceDockerCleanup, ops.DockerCleanupThreshold)
	}
}

func scheduledDockerCleanup(client *ssh.Client, force bool, threshold int) (string, error) {
	var parts []string
	if !force && threshold > 0 {
		out, _, err := sshx.Run(client, `df -P / | awk 'NR==2 {gsub(/%/,"",$5); print $5}'`)
		if err != nil {
			// Fail closed: never prune when disk usage is unknown.
			return "", fmt.Errorf("disk usage check: %w", err)
		}
		used, ok := parseDiskUsed(out)
		if !ok {
			return "", fmt.Errorf("disk usage check: unparseable output %q", strings.TrimSpace(out))
		}
		if used < threshold {
			return fmt.Sprintf("skipped: disk usage %d%% below threshold %d%%", used, threshold), nil
		}
		parts = append(parts, fmt.Sprintf("disk usage %d%%", used))
	}
	if _, errOut, err := sshx.RunArgs(client, "docker", "image", "prune", "-af"); err != nil {
		return strings.Join(parts, "; "), fmt.Errorf("image prune: %v %s", err, errOut)
	}
	parts = append(parts, "image prune ok")
	if _, errOut, err := sshx.RunArgs(client, "docker", "builder", "prune", "-af"); err != nil {
		return strings.Join(parts, "; "), fmt.Errorf("builder prune: %v %s", err, errOut)
	}
	parts = append(parts, "builder prune ok")
	if _, errOut, err := sshx.RunArgs(client, "docker", "container", "prune", "-f"); err != nil {
		return strings.Join(parts, "; "), fmt.Errorf("container prune: %v %s", err, errOut)
	}
	parts = append(parts, "container prune ok")
	return strings.Join(parts, "; "), nil
}

func parseDiskUsed(out string) (int, bool) {
	used := -1
	if _, err := fmt.Sscanf(strings.TrimSpace(out), "%d", &used); err != nil || used < 0 || used > 100 {
		return 0, false
	}
	return used, true
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
