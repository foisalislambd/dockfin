package worker

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/dockfin/dockfin/internal/deploy"
	"github.com/dockfin/dockfin/internal/imagescan"
	"github.com/dockfin/dockfin/internal/notify"
	"github.com/dockfin/dockfin/internal/redact"
	"github.com/dockfin/dockfin/internal/services"
	"github.com/dockfin/dockfin/internal/sshdial"
	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/ws"
	"github.com/google/uuid"
)

type DeployJob struct {
	DeploymentID uuid.UUID
	TeamID       uuid.UUID
	ForceRebuild bool
}

// Queue is an in-process job queue backed by Postgres deployment rows.
type Queue struct {
	Store   *store.Store
	SSH     *sshx.Pool
	Hub     *ws.Hub
	jobs    chan DeployJob
	wg      sync.WaitGroup
	cancel  context.CancelFunc
	mu      sync.Mutex
	pending map[uuid.UUID]struct{}
	started bool
}

func NewQueue(st *store.Store, sshPool *sshx.Pool, hub *ws.Hub, workers int) *Queue {
	if workers < 1 {
		workers = 2
	}
	return &Queue{
		Store:   st,
		SSH:     sshPool,
		Hub:     hub,
		jobs:    make(chan DeployJob, workers*64),
		pending: map[uuid.UUID]struct{}{},
	}
}

func (q *Queue) Start(ctx context.Context, workers int) {
	q.mu.Lock()
	if q.started {
		q.mu.Unlock()
		return
	}
	q.started = true
	q.mu.Unlock()
	ctx, q.cancel = context.WithCancel(ctx)
	if workers < 1 {
		workers = 2
	}
	q.reclaim(ctx)
	// Periodically pick up queued deployments that never reached the
	// channel (queue full, claim error, created while down) instead of
	// stranding them until the next restart.
	go q.reclaimLoop(ctx)
	for i := 0; i < workers; i++ {
		q.wg.Add(1)
		go func() {
			defer q.wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case job := <-q.jobs:
					q.handle(ctx, job)
				}
			}
		}()
	}
}

func (q *Queue) reclaimLoop(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			q.reclaimQueued(ctx)
		}
	}
}

// reclaimQueued enqueues deployments still queued in Postgres. In-progress
// rows are left alone here: another worker may legitimately be running them.
func (q *Queue) reclaimQueued(ctx context.Context) {
	rows, err := q.Store.ListQueuedDeployments(ctx, 200)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("reclaim queued deployments", "err", err)
		}
		return
	}
	for _, row := range rows {
		if row.Status != "queued" {
			continue
		}
		_ = q.Enqueue(DeployJob{DeploymentID: row.ID, TeamID: row.TeamID})
	}
}

func (q *Queue) reclaim(ctx context.Context) {
	rows, err := q.Store.ListQueuedDeployments(ctx, 200)
	if err != nil {
		slog.Error("reclaim queued deployments", "err", err)
		return
	}
	for _, row := range rows {
		// Stale in_progress from a crashed process → re-queue. Fresh
		// in_progress rows may belong to another replica; leave them.
		if row.Status == "in_progress" {
			reclaimed, err := q.Store.ReclaimStaleDeployment(ctx, row.ID)
			if err != nil || !reclaimed {
				continue
			}
		}
		job := DeployJob{DeploymentID: row.ID, TeamID: row.TeamID}
		if err := q.enqueue(job, false); err != nil {
			slog.Warn("queue full during reclaim", "id", row.ID)
			return
		}
		slog.Info("reclaimed queued deployment", "id", row.ID)
	}
}

func (q *Queue) Stop() {
	if q.cancel != nil {
		q.cancel()
	}
	q.wg.Wait()
}

func (q *Queue) Enqueue(job DeployJob) error {
	return q.enqueue(job, true)
}

func (q *Queue) enqueue(job DeployJob, failIfFull bool) error {
	q.mu.Lock()
	if q.pending == nil {
		q.pending = map[uuid.UUID]struct{}{}
	}
	if _, dup := q.pending[job.DeploymentID]; dup {
		q.mu.Unlock()
		return nil
	}
	q.pending[job.DeploymentID] = struct{}{}
	q.mu.Unlock()
	select {
	case q.jobs <- job:
		return nil
	default:
		q.unpend(job.DeploymentID)
		if failIfFull {
			// Only fail a deployment that is still queued for this team:
			// a duplicate enqueue must not overwrite a finished (or
			// another team's) deployment.
			if dep, err := q.Store.GetDeployment(context.Background(), job.TeamID, job.DeploymentID); err == nil && dep.Status == "queued" {
				_ = q.markStatus(context.Background(), job.DeploymentID, "failed", "deploy queue full")
			}
		}
		return errQueueFull
	}
}

func (q *Queue) unpend(id uuid.UUID) {
	q.mu.Lock()
	delete(q.pending, id)
	q.mu.Unlock()
}

var errQueueFull = errString("deploy queue full")

type errString string

func (e errString) Error() string { return string(e) }

func (q *Queue) handle(ctx context.Context, job DeployJob) {
	defer q.unpend(job.DeploymentID)
	defer func() {
		// A poison deployment must not crash the process: on restart it
		// would be reclaimed and crash-loop forever.
		if rec := recover(); rec != nil {
			slog.Error("deployment panic", "id", job.DeploymentID, "panic", rec)
			_ = q.markStatus(context.Background(), job.DeploymentID, "failed", "internal error")
		}
	}()
	dep, err := q.Store.GetDeployment(ctx, job.TeamID, job.DeploymentID)
	if err != nil {
		// Do not mark failed: the job may carry the wrong team (marking
		// would fail another tenant's deployment) or the DB may be
		// briefly unavailable. A still-queued row is reclaimed later.
		slog.Error("deployment lookup", "id", job.DeploymentID, "err", err)
		return
	}
	if dep.Status == "cancelled" || dep.Status == "finished" || dep.Status == "failed" || dep.Status == "in_progress" {
		return
	}
	claimed, err := q.Store.ClaimDeployment(ctx, job.TeamID, job.DeploymentID)
	if err != nil {
		slog.Error("claim deployment", "id", job.DeploymentID, "err", err)
		return
	}
	if !claimed {
		return
	}
	q.publish(job.DeploymentID, "status", "in_progress")

	if dep.ServiceID != nil {
		q.handleService(ctx, job, dep)
		return
	}
	if dep.ApplicationID == nil {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", "deployment has no application or service")
		q.publish(job.DeploymentID, "status", "failed")
		return
	}

	app, err := q.Store.GetApplication(ctx, job.TeamID, *dep.ApplicationID)
	if err != nil {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", err.Error())
		q.publish(job.DeploymentID, "status", "failed")
		return
	}
	if app.DestinationID == nil {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", "application has no destination")
		q.publish(job.DeploymentID, "status", "failed")
		return
	}
	dest, err := q.Store.GetDestination(ctx, job.TeamID, *app.DestinationID)
	if err != nil {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", err.Error())
		q.publish(job.DeploymentID, "status", "failed")
		return
	}
	srv, err := q.Store.GetServer(ctx, job.TeamID, dest.ServerID)
	if err != nil {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", err.Error())
		q.publish(job.DeploymentID, "status", "failed")
		return
	}
	if srv.PrivateKeyID == nil {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", "server has no private key")
		q.publish(job.DeploymentID, "status", "failed")
		return
	}
	enc, err := q.Store.GetPrivateKeyMaterial(ctx, job.TeamID, *srv.PrivateKeyID)
	if err != nil {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", err.Error())
		q.publish(job.DeploymentID, "status", "failed")
		return
	}
	priv, err := q.Store.Box.DecryptString(enc)
	if err != nil {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", "decrypt key: "+err.Error())
		q.publish(job.DeploymentID, "status", "failed")
		return
	}

	var buildServer *store.Server
	var buildKey []byte
	if app.IsBuildServerEnabled {
		builds, err := q.Store.ListBuildServers(ctx, job.TeamID)
		if err != nil {
			_ = q.markStatus(ctx, job.DeploymentID, "failed", "list build servers: "+err.Error())
			q.publish(job.DeploymentID, "status", "failed")
			return
		}
		if len(builds) > 0 {
			bs := builds[0]
			buildServer = &bs
			slog.Info("using build server for deployment", "deployment", job.DeploymentID, "build_server", bs.Name, "id", bs.ID)
			_ = q.Store.SetDeploymentBuildServer(ctx, job.DeploymentID, &bs.ID)
			if bs.PrivateKeyID == nil {
				_ = q.markStatus(ctx, job.DeploymentID, "failed", "build server has no private key")
				q.publish(job.DeploymentID, "status", "failed")
				return
			}
			benc, err := q.Store.GetPrivateKeyMaterial(ctx, job.TeamID, *bs.PrivateKeyID)
			if err != nil {
				_ = q.markStatus(ctx, job.DeploymentID, "failed", err.Error())
				q.publish(job.DeploymentID, "status", "failed")
				return
			}
			bp, err := q.Store.Box.DecryptString(benc)
			if err != nil {
				_ = q.markStatus(ctx, job.DeploymentID, "failed", "decrypt build server key")
				q.publish(job.DeploymentID, "status", "failed")
				return
			}
			buildKey = []byte(bp)
		} else {
			slog.Warn("build server enabled but none configured", "app", app.ID)
		}
	}

	pipe := &deploy.Pipeline{
		Store: q.Store,
		SSH:   q.SSH,
		Log: func(stage, line string) {
			if cancelled, _ := q.Store.IsDeploymentCancelled(context.Background(), job.DeploymentID); cancelled {
				return
			}
			_ = q.Store.AppendDeploymentLog(context.Background(), job.DeploymentID, stage, line)
			q.publish(job.DeploymentID, stage, line)
		},
	}

	gitBranch := app.GitBranch
	previewFQDN := ""
	if dep.PullRequestID > 0 {
		preview, err := q.Store.GetPreviewByPR(ctx, job.TeamID, app.ID, dep.PullRequestID)
		if err != nil {
			// Fail closed: falling back to the app branch/FQDN would
			// deploy a pull-request job over production.
			_ = q.markStatus(ctx, job.DeploymentID, "failed", "preview lookup: "+err.Error())
			q.publish(job.DeploymentID, "status", "failed")
			return
		}
		if preview.GitBranch != "" {
			gitBranch = preview.GitBranch
		}
		previewFQDN = preview.FQDN
	}

	err = pipe.Run(ctx, deploy.Request{
		DeploymentID:    job.DeploymentID,
		TeamID:          job.TeamID,
		App:             app,
		Server:          srv,
		Destination:     dest,
		PrivateKey:      []byte(priv),
		BuildServer:     buildServer,
		BuildPrivateKey: buildKey,
		ForceRebuild:    job.ForceRebuild,
		CommitSHA:       dep.CommitSHA,
		GitBranch:       gitBranch,
		PullRequestID:   dep.PullRequestID,
		PreviewFQDN:     previewFQDN,
	})
	if err != nil {
		// Cancellation surfaces as an error from checkCancelled — don't mark failed.
		if cancelled, _ := q.Store.IsDeploymentCancelled(ctx, job.DeploymentID); cancelled ||
			strings.Contains(err.Error(), "deployment cancelled") {
			q.publish(job.DeploymentID, "status", "cancelled")
			return
		}
		slog.Error("deployment failed", "id", job.DeploymentID, "err", err)
		_ = q.markStatus(ctx, job.DeploymentID, "failed", err.Error())
		if dep.PullRequestID > 0 {
			_ = q.Store.UpdatePreviewStatus(ctx, job.TeamID, app.ID, dep.PullRequestID, "failed")
		} else {
			_ = q.Store.UpdateApplicationStatus(ctx, app.ID, "exited")
		}
		q.publish(job.DeploymentID, "status", "failed")
		q.notifyDeploy(ctx, job.TeamID, app.Name, "failed", err.Error(), commitLine(dep))
		return
	}
	if cancelled, _ := q.Store.IsDeploymentCancelled(ctx, job.DeploymentID); cancelled {
		q.publish(job.DeploymentID, "status", "cancelled")
		return
	}
	refs := []string{}
	if ref := imagescan.ApplicationImage(app); ref != "" {
		refs = append(refs, ref)
	}
	if app.BuildPack == "dockercompose" {
		raw := app.DockerCompose
		if raw == "" {
			raw = app.DockerComposeRaw
		}
		refs = append(refs, imagescan.ComposeImages(raw)...)
	}
	if err := q.scanDeployedImages(ctx, job.TeamID, srv.ID, job.DeploymentID, app.ID, "application", refs, pipe.Log); err != nil {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", err.Error())
		_ = q.Store.UpdateApplicationStatus(ctx, app.ID, "exited")
		q.publish(job.DeploymentID, "status", "failed")
		q.notifyDeploy(ctx, job.TeamID, app.Name, "failed", err.Error(), commitLine(dep))
		return
	}
	_ = q.markStatus(ctx, job.DeploymentID, "finished", "")
	if dep.PullRequestID == 0 {
		sha := strings.TrimSpace(dep.CommitSHA)
		if sha != "" && !strings.EqualFold(sha, "HEAD") {
			_ = q.Store.UpdateApplicationGitCommitSHA(ctx, app.ID, sha)
		}
	}
	q.publish(job.DeploymentID, "status", "finished")
	q.notifyDeploy(ctx, job.TeamID, app.Name, "finished", "", commitLine(dep))
}

func (q *Queue) handleService(ctx context.Context, job DeployJob, dep *store.Deployment) {
	svc, err := q.Store.GetService(ctx, job.TeamID, *dep.ServiceID)
	if err != nil {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", err.Error())
		q.publish(job.DeploymentID, "status", "failed")
		return
	}
	if svc.DockerComposeRaw == "" && svc.DockerCompose == "" {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", "service has no docker compose content")
		q.publish(job.DeploymentID, "status", "failed")
		return
	}

	var serverID uuid.UUID
	var dest *store.Destination
	switch {
	case svc.ServerID != nil:
		serverID = *svc.ServerID
		if svc.DestinationID != nil {
			var err error
			dest, err = q.Store.GetDestination(ctx, job.TeamID, *svc.DestinationID)
			if err != nil {
				_ = q.markStatus(ctx, job.DeploymentID, "failed", err.Error())
				q.publish(job.DeploymentID, "status", "failed")
				return
			}
		}
	case svc.DestinationID != nil:
		var err error
		dest, err = q.Store.GetDestination(ctx, job.TeamID, *svc.DestinationID)
		if err != nil {
			_ = q.markStatus(ctx, job.DeploymentID, "failed", err.Error())
			q.publish(job.DeploymentID, "status", "failed")
			return
		}
		serverID = dest.ServerID
	default:
		_ = q.markStatus(ctx, job.DeploymentID, "failed", "service has no server or destination")
		q.publish(job.DeploymentID, "status", "failed")
		return
	}

	srv, err := q.Store.GetServer(ctx, job.TeamID, serverID)
	if err != nil {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", err.Error())
		q.publish(job.DeploymentID, "status", "failed")
		return
	}
	if srv.PrivateKeyID == nil {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", "server has no private key")
		q.publish(job.DeploymentID, "status", "failed")
		return
	}

	client, err := sshdial.DialClient(ctx, q.Store, q.SSH, job.TeamID, serverID)
	if err != nil {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", err.Error())
		_ = q.Store.UpdateServiceStatus(ctx, svc.ID, "exited")
		q.publish(job.DeploymentID, "status", "failed")
		return
	}

	emit := func(stage, line string) {
		if cancelled, _ := q.Store.IsDeploymentCancelled(context.Background(), job.DeploymentID); cancelled {
			return
		}
		_ = q.Store.AppendDeploymentLog(context.Background(), job.DeploymentID, stage, line)
		q.publish(job.DeploymentID, stage, line)
	}

	err = services.RunDeploy(ctx, services.DeployParams{
		Store:    q.Store,
		Client:   client,
		TeamID:   job.TeamID,
		Service:  svc,
		Server:   srv,
		ServerID: serverID,
		Dest:     dest,
		Force:    job.ForceRebuild,
		Emit:     emit,
	})
	if err != nil {
		if cancelled, _ := q.Store.IsDeploymentCancelled(ctx, job.DeploymentID); cancelled ||
			strings.Contains(err.Error(), "deployment cancelled") {
			q.publish(job.DeploymentID, "status", "cancelled")
			return
		}
		slog.Error("service deployment failed", "id", job.DeploymentID, "err", err)
		_ = q.markStatus(ctx, job.DeploymentID, "failed", err.Error())
		_ = q.Store.UpdateServiceStatus(ctx, svc.ID, "exited")
		q.publish(job.DeploymentID, "status", "failed")
		q.notifyDeploy(ctx, job.TeamID, svc.Name, "failed", err.Error(), "")
		return
	}
	if cancelled, _ := q.Store.IsDeploymentCancelled(ctx, job.DeploymentID); cancelled {
		q.publish(job.DeploymentID, "status", "cancelled")
		return
	}
	if err := q.scanDeployedImages(ctx, job.TeamID, serverID, job.DeploymentID, svc.ID, "service", imagescan.ServiceImages(svc), emit); err != nil {
		_ = q.markStatus(ctx, job.DeploymentID, "failed", err.Error())
		_ = q.Store.UpdateServiceStatus(ctx, svc.ID, "exited")
		q.publish(job.DeploymentID, "status", "failed")
		q.notifyDeploy(ctx, job.TeamID, svc.Name, "failed", err.Error(), "")
		return
	}
	_ = q.markStatus(ctx, job.DeploymentID, "finished", "")
	q.publish(job.DeploymentID, "status", "finished")
	q.notifyDeploy(ctx, job.TeamID, svc.Name, "finished", "", "")
}

func commitLine(dep *store.Deployment) string {
	if dep == nil {
		return ""
	}
	sha := strings.TrimSpace(dep.CommitSHA)
	msg := strings.TrimSpace(dep.CommitMessage)
	if sha == "" && msg == "" {
		return ""
	}
	if len(sha) > 12 {
		sha = sha[:12]
	}
	if msg == "" {
		return "Commit " + sha
	}
	if sha == "" {
		return msg
	}
	return "Commit " + sha + " — " + msg
}

func (q *Queue) notifyDeploy(ctx context.Context, teamID uuid.UUID, appName, status, errMsg, commit string) {
	eventType := "deployment_success"
	title := "Deployment succeeded"
	msg := appName + " finished successfully"
	if status == "failed" {
		eventType = "deployment_failure"
		title = "Deployment failed"
		msg = appName + ": " + redact.Secrets(errMsg)
	}
	(&notify.Dispatcher{Store: q.Store}).Send(ctx, teamID, notify.Event{
		Type:    eventType,
		Title:   title,
		Message: msg,
		Commit:  commit,
	})
}

func (q *Queue) markStatus(ctx context.Context, id uuid.UUID, status, msg string) error {
	if ctx.Err() != nil {
		ctx = context.Background()
	}
	err := q.Store.SetDeploymentStatus(ctx, id, status, msg)
	msg = redact.Secrets(msg)
	if q.Hub != nil {
		line := "status: " + status
		if strings.TrimSpace(msg) != "" {
			line += " — " + msg
		}
		q.Hub.Publish(id, map[string]any{
			"type":   "status",
			"status": status,
			"error":  msg,
			"stage":  status,
			"line":   line,
		})
	}
	return err
}

func (q *Queue) publish(id uuid.UUID, stage, line string) {
	if q.Hub == nil {
		return
	}
	q.Hub.Publish(id, map[string]any{
		"ts":    time.Now().UTC().Format(time.RFC3339Nano),
		"stage": stage,
		"line":  line,
	})
}
