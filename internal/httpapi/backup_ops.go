package httpapi

// Shared backup operations: named-volume coverage, manual-backup S3
// replication, restore-from-S3, streaming multipart imports, and
// stop-stack-before-restore. Used by the REST handlers and MCP tools
// so both paths behave identically.

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/backup"
	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

// --- S3 helpers -----------------------------------------------------

func (a *API) s3CredsFor(ctx context.Context, teamID, storageID uuid.UUID) (backup.S3Creds, *store.S3Storage, error) {
	st, err := a.Store.GetS3Storage(ctx, teamID, storageID)
	if err != nil {
		return backup.S3Creds{}, nil, err
	}
	akEnc, skEnc, err := a.Store.GetS3StorageSecrets(ctx, teamID, storageID)
	if err != nil {
		return backup.S3Creds{}, nil, err
	}
	accessKey, err := a.Store.DecryptStringAAD(akEnc, store.S3StorageAccessKeyAAD(storageID))
	if err != nil {
		return backup.S3Creds{}, nil, fmt.Errorf("decrypt access key: %w", err)
	}
	secretKey, err := a.Store.DecryptStringAAD(skEnc, store.S3StorageSecretKeyAAD(storageID))
	if err != nil {
		return backup.S3Creds{}, nil, fmt.Errorf("decrypt secret key: %w", err)
	}
	return backup.S3Creds{
		Endpoint: st.Endpoint, Bucket: st.Bucket, Region: st.Region,
		AccessKey: accessKey, SecretKey: secretKey, PathStyle: st.PathStyle,
	}, st, nil
}

// backupObjectKey is the canonical S3 key for a backup file; the same
// layout scheduled backups have always used.
func backupObjectKey(resourceType string, resourceID uuid.UUID, filename string) string {
	switch resourceType {
	case "application":
		return "backups/applications/" + resourceID.String() + "/" + filename
	case "service":
		return "backups/services/" + resourceID.String() + "/" + filename
	default: // database
		return "backups/" + resourceID.String() + "/" + filename
	}
}

// replicateBackupToS3 uploads a finished backup to each destination
// and records per-replica status, mirroring the scheduler. Failures
// are recorded on the execution, not returned as handler errors: the
// local backup itself succeeded.
func (a *API) replicateBackupToS3(ctx context.Context, client *ssh.Client, teamID, execID uuid.UUID, remotePath, objectKey string, ids []uuid.UUID) {
	if len(ids) == 0 {
		return
	}
	var failed []string
	for _, id := range ids {
		name := id.String()
		uploaded := false
		key := ""
		message := ""
		creds, st, err := a.s3CredsFor(ctx, teamID, id)
		if st != nil && st.Name != "" {
			name = st.Name
		}
		if err == nil {
			err = backup.UploadRemoteToS3(client, remotePath, objectKey, creds)
		}
		if err != nil {
			message = backup.RedactS3Message(err.Error())
			failed = append(failed, name+": "+message)
		} else {
			uploaded = true
			key = objectKey
		}
		if recErr := a.Store.RecordBackupS3Replica(ctx, execID, id, name, uploaded, key, message); recErr != nil {
			failed = append(failed, name+": could not record the upload result")
		}
	}
	_ = a.Store.RefreshBackupS3Summary(ctx, execID)
	if len(failed) > 0 {
		_ = a.Store.MarkBackupS3Incomplete(ctx, execID)
		_ = a.Store.NoteBackupS3Failure(ctx, execID, strings.Join(failed, "; "))
	}
}

// manualBackupDestinations resolves where a manual backup replicates:
// explicitly requested storages win; otherwise the destinations of the
// resource's scheduled backups (so "run now" gets the same off-site
// copy a scheduled run would).
func (a *API) manualBackupDestinations(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID, requested []string) ([]uuid.UUID, error) {
	if len(requested) > 0 {
		return a.backupDestinationIDs(ctx, teamID, "", requested)
	}
	schedules, err := a.Store.ListScheduledBackups(ctx, teamID)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, b := range schedules {
		if b.ResourceType == resourceType && b.ResourceID == resourceID {
			ids = append(ids, store.DestinationIDs(b.S3StorageID, b.S3StorageIDs)...)
		}
	}
	return store.DedupeDestinationIDs(ids)
}

// parseManualBackupBody reads the optional {s3_storage_ids} body of a
// manual-backup POST. An empty body is fine.
func parseManualBackupBody(r *http.Request) ([]string, error) {
	var body struct {
		S3StorageID  string   `json:"s3_storage_id"`
		S3StorageIDs []string `json:"s3_storage_ids"`
	}
	if err := decodeJSONOptional(r, &body); err != nil {
		return nil, err
	}
	ids := body.S3StorageIDs
	if strings.TrimSpace(body.S3StorageID) != "" {
		ids = append([]string{body.S3StorageID}, ids...)
	}
	return ids, nil
}

// finishManualBackup marks the execution finished, replicates to S3,
// and returns the fresh execution row (with replica status).
func (a *API) finishManualBackup(ctx context.Context, client *ssh.Client, teamID uuid.UUID, exec *store.BackupExecution, remotePath string, destinations []uuid.UUID) (*store.BackupExecution, error) {
	size := backup.FileSize(client, remotePath)
	if err := a.Store.FinishBackupExecution(ctx, exec.ID, "finished", size, ""); err != nil {
		return nil, err
	}
	a.replicateBackupToS3(ctx, client, teamID, exec.ID, remotePath,
		backupObjectKey(exec.ResourceType, exec.ResourceID, exec.Filename), destinations)
	out, err := a.Store.GetBackupExecution(ctx, teamID, exec.ID)
	if err != nil {
		// The backup and replication happened; fall back to the row we have.
		exec.Status = "finished"
		exec.SizeBytes = size
		return exec, nil
	}
	// Attach replicas for the response.
	if list, lerr := a.Store.ListBackupExecutions(ctx, teamID, exec.ResourceType, exec.ResourceID); lerr == nil {
		for i := range list {
			if list[i].ID == exec.ID {
				return &list[i], nil
			}
		}
	}
	return out, nil
}

// --- restore-from-S3 ------------------------------------------------

type restoreFromS3Request struct {
	ExecutionID string `json:"execution_id"`
	S3StorageID string `json:"s3_storage_id"`
	Confirm     bool   `json:"confirm"`
}

// downloadBackupFromS3 validates the request against the recorded
// replica (never a user-supplied object key), downloads the object to
// destPath on the remote host, and returns the execution. The caller
// restores from destPath — the existing restore paths decrypt and
// authenticate the file before applying it — and removes destPath.
func (a *API) downloadBackupFromS3(ctx context.Context, client *ssh.Client, teamID uuid.UUID, resourceType string, resourceID uuid.UUID, req restoreFromS3Request, destPathFor func(filename string) string) (*store.BackupExecution, string, error) {
	if !req.Confirm {
		return nil, "", fmt.Errorf("confirm=true is required: restoring overwrites current data")
	}
	eid, err := uuid.Parse(strings.TrimSpace(req.ExecutionID))
	if err != nil {
		return nil, "", fmt.Errorf("execution_id required")
	}
	storageID, err := uuid.Parse(strings.TrimSpace(req.S3StorageID))
	if err != nil {
		return nil, "", fmt.Errorf("s3_storage_id required")
	}
	ex, err := a.Store.GetBackupExecution(ctx, teamID, eid)
	if err != nil {
		return nil, "", err
	}
	if ex.ResourceType != resourceType || ex.ResourceID != resourceID {
		return nil, "", fmt.Errorf("execution does not belong to this resource")
	}
	if ex.Status != "finished" {
		return nil, "", fmt.Errorf("only finished backups can be restored")
	}
	if !safeBackupFilename(ex.Filename) {
		return nil, "", fmt.Errorf("backup filename is not safe")
	}
	// The replica row is the only source of the object key, and it
	// must be the canonical key for this resource+file.
	list, err := a.Store.ListBackupExecutions(ctx, teamID, resourceType, resourceID)
	if err != nil {
		return nil, "", err
	}
	objectKey := ""
	for _, e := range list {
		if e.ID != eid {
			continue
		}
		for _, rep := range e.S3Replicas {
			if rep.S3StorageID != nil && *rep.S3StorageID == storageID && rep.Uploaded {
				objectKey = rep.ObjectKey
			}
		}
	}
	if objectKey == "" {
		return nil, "", fmt.Errorf("this backup has no uploaded replica in that S3 storage")
	}
	if want := backupObjectKey(resourceType, resourceID, ex.Filename); objectKey != want {
		return nil, "", fmt.Errorf("recorded S3 object key does not match this backup")
	}
	creds, _, err := a.s3CredsFor(ctx, teamID, storageID)
	if err != nil {
		return nil, "", err
	}
	destPath := destPathFor(ex.Filename)
	if err := backup.DownloadRemoteFromS3(client, objectKey, destPath, creds); err != nil {
		return nil, "", fmt.Errorf("%s", backup.RedactS3Message(err.Error()))
	}
	return ex, destPath, nil
}

// s3RestoreTempPath is where an S3 download lands before restore: a
// per-execution subdir of the backup root, preserving the filename
// (restore dispatch keys off its extension).
func s3RestoreTempPath(resourceType string, resourceID uuid.UUID, filename string) string {
	stamp := strconv.FormatInt(time.Now().UnixNano(), 36)
	switch resourceType {
	case "application":
		return "/data/dockfin/backups/applications/" + resourceID.String() + "/.s3-restore-" + stamp + "/" + filename
	case "service":
		return "/data/dockfin/backups/services/" + resourceID.String() + "/.s3-restore-" + stamp + "/" + filename
	default:
		return "/data/dockfin/backups/.s3-restore-" + stamp + "/" + filename
	}
}

func removeRemotePath(client *ssh.Client, p string) {
	if client == nil || p == "" {
		return
	}
	_, _, _ = sshx.RunArgs(client, "rm", "-rf", p)
}

// --- volume backup specs -------------------------------------------

func appComposeProject(appID uuid.UUID) string { return "dockfin-" + appID.String()[:8] }
func serviceComposeProject(svcID uuid.UUID) string {
	return "dockfin-svc-" + svcID.String()[:8]
}

// allowedVolumesForRestore unions discovered volumes with compose
// candidates (a candidate whose volume was deleted in a disaster may
// still be restored into; it is recreated labelled for this project).
func allowedVolumesForRestore(client *ssh.Client, project string, composeDocs ...string) (discovered, allowed []string) {
	discovered, _ = backup.DiscoverNamedVolumes(client, project, composeDocs...)
	seen := map[string]struct{}{}
	for _, v := range append(discovered, backup.ComposeVolumeCandidates(project, composeDocs...)...) {
		if _, dup := seen[v]; !dup {
			seen[v] = struct{}{}
			allowed = append(allowed, v)
		}
	}
	return discovered, allowed
}

var errNoAppVolumes = fmt.Errorf("this application has no persistent volumes to back up — add a volume or deploy a compose stack with named volumes first")

// appHasBackupVolumes reports whether a manual backup would find
// anything, so callers can reject up front instead of recording a
// failed execution (and a dashboard "Needs attention" entry).
func appHasBackupVolumes(client *ssh.Client, app *store.Application) (bool, error) {
	hostPaths := backup.FilterExistingPaths(client,
		[]string{"/data/dockfin/applications/" + app.ID.String() + "/volumes"})
	if len(hostPaths) > 0 {
		return true, nil
	}
	volumes, err := backup.DiscoverNamedVolumes(client, appComposeProject(app.ID), app.DockerCompose, app.DockerComposeRaw)
	if err != nil {
		return false, err
	}
	return len(volumes) > 0, nil
}

// createAppVolumeBackup archives the app's host volume root plus every
// named Docker volume of its compose project.
func createAppVolumeBackup(client *ssh.Client, app *store.Application, archivePath string) ([]string, error) {
	hostPaths := backup.FilterExistingPaths(client,
		[]string{"/data/dockfin/applications/" + app.ID.String() + "/volumes"})
	volumes, err := backup.DiscoverNamedVolumes(client, appComposeProject(app.ID), app.DockerCompose, app.DockerComposeRaw)
	if err != nil {
		return nil, err
	}
	if len(hostPaths) == 0 && len(volumes) == 0 {
		return nil, errNoAppVolumes
	}
	if err := backup.CreateVolumeArchive(client, archivePath, hostPaths, volumes); err != nil {
		return nil, err
	}
	return volumes, nil
}

// createServiceVolumeBackup archives the service host dir plus every
// named Docker volume of its compose project.
func createServiceVolumeBackup(client *ssh.Client, svc *store.Service, archivePath string) ([]string, error) {
	hostPaths := backup.FilterExistingPaths(client,
		[]string{"/data/dockfin/services/" + svc.ID.String()})
	volumes, err := backup.DiscoverNamedVolumes(client, serviceComposeProject(svc.ID), svc.DockerCompose, svc.DockerComposeRaw)
	if err != nil {
		return nil, err
	}
	if len(hostPaths) == 0 && len(volumes) == 0 {
		return nil, fmt.Errorf("no service files or named volumes found on server — deploy first")
	}
	if err := backup.CreateVolumeArchive(client, archivePath, hostPaths, volumes); err != nil {
		return nil, err
	}
	return volumes, nil
}

// --- stop / start stack around restore ------------------------------

func runningProjectContainers(client *ssh.Client, project string, extraNames ...string) []string {
	seen := map[string]struct{}{}
	var out []string
	if o, _, err := sshx.RunArgs(client, "docker", "ps",
		"--filter", "label=com.docker.compose.project="+project,
		"--format", "{{.Names}}"); err == nil {
		for _, line := range strings.Split(o, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				seen[line] = struct{}{}
				out = append(out, line)
			}
		}
	}
	for _, name := range extraNames {
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		if o, _, err := sshx.RunArgs(client, "docker", "inspect", "-f", "{{.State.Running}}", name); err == nil &&
			strings.TrimSpace(o) == "true" {
			seen[name] = struct{}{}
			out = append(out, name)
		}
	}
	return out
}

func dockerStopStart(client *ssh.Client, action string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	args := append([]string{"docker", action}, names...)
	_, errOut, err := sshx.RunArgs(client, args...)
	if err != nil {
		return fmt.Errorf("docker %s: %v %s", action, err, strings.TrimSpace(errOut))
	}
	return nil
}

// restoreAppVolumeArchive validates the archive, stops the app stack
// if running, restores, and restarts it if it was running.
func (a *API) restoreAppVolumeArchive(ctx context.Context, client *ssh.Client, app *store.Application, archivePath, targetVolume string) (*backup.ArchiveInfo, error) {
	project := appComposeProject(app.ID)
	discovered, allowed := allowedVolumesForRestore(client, project, app.DockerCompose, app.DockerComposeRaw)
	opts := backup.RestoreOptions{
		ValidateOptions: backup.ValidateOptions{
			AllowedHostPrefixes: []string{"/data/dockfin/applications/" + app.ID.String()},
			AllowedVolumes:      allowed,
			Project:             project,
		},
		TargetVolume: strings.TrimSpace(targetVolume),
	}
	info, err := backup.ValidateRemoteVolumeArchive(client, archivePath, opts.ValidateOptions)
	if err != nil {
		return nil, err
	}
	if info.Kind == backup.ArchivePlain && opts.TargetVolume == "" && len(discovered) == 1 {
		opts.TargetVolume = discovered[0]
	}
	if info.Kind == backup.ArchivePlain && opts.TargetVolume == "" {
		return info, fmt.Errorf("plain volume archive: specify target_volume (one of this app's named volumes)")
	}
	if opts.TargetVolume != "" && !containsString(allowed, opts.TargetVolume) {
		return info, fmt.Errorf("target_volume %q is not one of this app's named volumes", opts.TargetVolume)
	}
	running := runningProjectContainers(client, project, "dockfin-"+app.ID.String())
	wasRunning := len(running) > 0
	if wasRunning {
		if _, err := a.runAppComposeAction(client, app, "stop"); err != nil {
			if serr := dockerStopStart(client, "stop", running); serr != nil {
				return info, fmt.Errorf("stop application before restore: %w", serr)
			}
		}
		_ = a.Store.UpdateApplicationStatus(ctx, app.ID, "exited")
	}
	info, err = backup.RestoreVolumeArchive(client, archivePath, opts)
	if err != nil {
		if wasRunning {
			_ = a.startAppStack(client, app, running)
		}
		return info, err
	}
	if wasRunning {
		if serr := a.startAppStack(client, app, running); serr != nil {
			return info, fmt.Errorf("restored, but restarting the application failed: %w", serr)
		}
		_ = a.Store.UpdateApplicationStatus(ctx, app.ID, "running")
	}
	return info, nil
}

func (a *API) startAppStack(client *ssh.Client, app *store.Application, containers []string) error {
	if _, err := a.runAppComposeAction(client, app, "start"); err == nil {
		return nil
	}
	return dockerStopStart(client, "start", containers)
}

// restoreServiceVolumeArchive is restoreAppVolumeArchive for services.
func (a *API) restoreServiceVolumeArchive(ctx context.Context, client *ssh.Client, svc *store.Service, archivePath, targetVolume string) (*backup.ArchiveInfo, error) {
	project := serviceComposeProject(svc.ID)
	discovered, allowed := allowedVolumesForRestore(client, project, svc.DockerCompose, svc.DockerComposeRaw)
	opts := backup.RestoreOptions{
		ValidateOptions: backup.ValidateOptions{
			AllowedHostPrefixes: []string{"/data/dockfin/services/" + svc.ID.String()},
			AllowedVolumes:      allowed,
			Project:             project,
		},
		TargetVolume: strings.TrimSpace(targetVolume),
	}
	info, err := backup.ValidateRemoteVolumeArchive(client, archivePath, opts.ValidateOptions)
	if err != nil {
		return nil, err
	}
	if info.Kind == backup.ArchivePlain && opts.TargetVolume == "" && len(discovered) == 1 {
		opts.TargetVolume = discovered[0]
	}
	if info.Kind == backup.ArchivePlain && opts.TargetVolume == "" {
		return info, fmt.Errorf("plain volume archive: specify target_volume (one of this service's named volumes)")
	}
	if opts.TargetVolume != "" && !containsString(allowed, opts.TargetVolume) {
		return info, fmt.Errorf("target_volume %q is not one of this service's named volumes", opts.TargetVolume)
	}
	running := runningProjectContainers(client, project)
	wasRunning := len(running) > 0
	composePath := "/data/dockfin/services/" + svc.ID.String() + "/docker-compose.yml"
	if wasRunning {
		if _, errOut, err := sshx.RunArgs(client, "docker", "compose", "-p", project, "-f", composePath, "stop"); err != nil {
			_ = errOut
			if serr := dockerStopStart(client, "stop", running); serr != nil {
				return info, fmt.Errorf("stop service before restore: %w", serr)
			}
		}
		_ = a.Store.UpdateServiceStatus(ctx, svc.ID, "exited")
	}
	info, err = backup.RestoreVolumeArchive(client, archivePath, opts)
	if err != nil {
		if wasRunning {
			_ = startServiceStack(client, project, composePath, running)
		}
		return info, err
	}
	if wasRunning {
		if serr := startServiceStack(client, project, composePath, running); serr != nil {
			return info, fmt.Errorf("restored, but restarting the service failed: %w", serr)
		}
		_ = a.Store.UpdateServiceStatus(ctx, svc.ID, "running")
	}
	return info, nil
}

func startServiceStack(client *ssh.Client, project, composePath string, containers []string) error {
	if _, _, err := sshx.RunArgs(client, "docker", "compose", "-p", project, "-f", composePath, "start"); err == nil {
		return nil
	}
	return dockerStopStart(client, "start", containers)
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// --- streaming multipart import -------------------------------------

type uploadResult struct {
	Fields   map[string]string
	Filename string // sanitised leaf name of the uploaded file
	Size     int64
	Head     []byte
	Archive  *backup.ArchiveInfo // set when tar validation ran
}

func (u *uploadResult) boolField(name string, def bool) bool {
	v, ok := u.Fields[name]
	if !ok {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off", "":
		return false
	default:
		return def
	}
}

type headCapture struct {
	buf   []byte
	limit int
}

func (h *headCapture) Write(p []byte) (int, error) {
	if len(h.buf) < h.limit {
		n := h.limit - len(h.buf)
		if n > len(p) {
			n = len(p)
		}
		h.buf = append(h.buf, p[:n]...)
	}
	return len(p), nil
}

// sanitiseUploadFilename reduces an uploaded name to a safe leaf,
// preserving a recognised extension. It never returns a path.
func sanitiseUploadFilename(name string) string {
	name = path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	var b strings.Builder
	for _, c := range name {
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.'
		if ok {
			b.WriteRune(c)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), ".-")
	for strings.Contains(out, "..") {
		out = strings.ReplaceAll(out, "..", ".")
	}
	if len(out) > 120 {
		ext := ""
		lower := strings.ToLower(out)
		for _, e := range []string{".tar.gz", ".tgz", ".sql", ".dump", ".backup", ".pgdump", ".rdb", ".aof", ".archive"} {
			if strings.HasSuffix(lower, e) {
				ext = out[len(out)-len(e):]
				break
			}
		}
		out = out[:120-len(ext)] + ext
	}
	return out
}

// uniqueImportFilename prefixes an upload name so an import can never
// clobber an existing backup file.
func uniqueImportFilename(leaf string) string {
	return "import-" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + leaf
}

// receiveMultipartUpload streams the single `file` part of a multipart
// request to destPath on the remote host in bounded memory, enforcing
// backup.MaxImportBytes. When validateTar is set the stream is also
// validated as a volume archive (entry safety/classification) while it
// uploads. Other form fields are collected (small, capped). On any
// error the remote file is removed. Authz must happen before calling
// this — the body is consumed here.
func receiveMultipartUpload(r *http.Request, client *ssh.Client, destFor func(leaf string) (string, error), validateTar func(leaf string) bool) (*uploadResult, string, error) {
	// Bound the whole body, not just the file part: non-file parts were
	// discarded unbounded on Close, so a huge form field could stream
	// forever past the 2 GiB file cap.
	r.Body = http.MaxBytesReader(nil, r.Body, backup.MaxImportBytes+(1<<20))
	ct := r.Header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || mediaType != "multipart/form-data" {
		return nil, "", fmt.Errorf("content-type must be multipart/form-data")
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, "", fmt.Errorf("invalid multipart body")
	}
	res := &uploadResult{Fields: map[string]string{}}
	destPath := ""
	parts := 0
	for {
		parts++
		if parts > 32 {
			if destPath != "" {
				removeRemotePath(client, destPath)
			}
			return nil, "", fmt.Errorf("too many form parts")
		}
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			if destPath != "" {
				removeRemotePath(client, destPath)
			}
			return nil, "", fmt.Errorf("read multipart body: %w", err)
		}
		if part.FormName() != "file" {
			value, rerr := io.ReadAll(io.LimitReader(part, 4097))
			if rerr == nil && len(value) > 4096 {
				rerr = fmt.Errorf("form field too large")
			}
			_ = part.Close()
			if rerr != nil {
				if destPath != "" {
					removeRemotePath(client, destPath)
				}
				return nil, "", fmt.Errorf("read form field: %w", rerr)
			}
			res.Fields[part.FormName()] = strings.TrimSpace(string(value))
			continue
		}
		if destPath != "" {
			_ = part.Close()
			removeRemotePath(client, destPath)
			return nil, "", fmt.Errorf("exactly one file part is allowed")
		}
		leaf := sanitiseUploadFilename(part.FileName())
		if leaf == "" {
			_ = part.Close()
			return nil, "", fmt.Errorf("uploaded file has no usable filename")
		}
		dest, derr := destFor(leaf)
		if derr != nil {
			_ = part.Close()
			return nil, "", derr
		}
		destPath = dest
		res.Filename = leaf
		head := &headCapture{limit: 64 << 10}
		src := io.TeeReader(part, head)
		var pipeW *io.PipeWriter
		archiveCh := make(chan error, 1)
		if validateTar != nil && validateTar(leaf) {
			var pipeR *io.PipeReader
			pipeR, pipeW = io.Pipe()
			go func() {
				info, verr := backup.ValidateVolumeArchive(pipeR, backup.ValidateOptions{})
				if verr != nil {
					// Drain so the upload can finish; the error is
					// reported and the remote file removed.
					_, _ = io.Copy(io.Discard, pipeR)
				}
				res.Archive = info
				archiveCh <- verr
			}()
			src = io.TeeReader(src, pipeW)
		}
		size, werr := sshx.WriteFileStreamPrivate(client, destPath, src, backup.MaxImportBytes)
		if pipeW != nil {
			_ = pipeW.Close()
			if verr := <-archiveCh; verr != nil && werr == nil {
				werr = verr
			}
		}
		_ = part.Close()
		res.Size = size
		res.Head = head.buf
		if werr != nil {
			removeRemotePath(client, destPath)
			return nil, "", werr
		}
		if size == 0 {
			removeRemotePath(client, destPath)
			return nil, "", fmt.Errorf("uploaded file is empty")
		}
	}
	if destPath == "" {
		return nil, "", fmt.Errorf("file part required")
	}
	return res, destPath, nil
}

func isMultipart(r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mediaType == "multipart/form-data"
}
