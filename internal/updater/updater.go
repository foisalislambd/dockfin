// Package updater implements the dockfin-updater helper service.
//
// The helper is the only control-plane container that mounts
// /var/run/docker.sock. It runs the same image as the panel via the
// `dockfin updater` subcommand and exposes a tiny token-authenticated HTTP
// API the panel's scheduler uses for auto-update: pull the new panel image
// and recreate the compose stack. It deliberately accepts nothing else —
// the image reference is allowlisted to the official dockfin repositories,
// so a compromised panel cannot turn the helper into a general
// docker.sock proxy.
package updater

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Interface contract with the compose stack / installer (worker B):
//
//   - Service name: dockfin-updater, same image as the panel, command
//     `dockfin updater`.
//   - Env: DOCKFIN_UPDATER_TOKEN (>= MinTokenLength chars, shared with the
//     panel), DOCKFIN_UPDATER_ADDR (default DefaultAddr), DOCKFIN_DIR
//     (compose project directory inside the helper, default DefaultDir —
//     the host compose dir must be mounted there, read-write).
//   - The panel reaches it at DOCKFIN_UPDATER_URL (e.g.
//     http://dockfin-updater:8090) with the same token.
const (
	// DefaultAddr is the listen address when DOCKFIN_UPDATER_ADDR is unset.
	DefaultAddr = ":8090"
	// DefaultDir is the compose directory when DOCKFIN_DIR is unset. The
	// installer mounts the host compose project dir here in the helper.
	DefaultDir = "/host/dockfin"
	// MinTokenLength is the minimum accepted DOCKFIN_UPDATER_TOKEN length.
	MinTokenLength = 32
	// StatusFileName is the persisted last-status file inside the compose
	// directory. It survives the helper being recreated by its own update.
	StatusFileName = ".updater-status.json"
	// ComposeFileName is the compose file rewritten on update.
	ComposeFileName = "docker-compose.yml"
)

// Status values reported by GET /status and persisted to StatusFileName.
// "busy" is only returned (HTTP 409) by POST /update, never persisted.
const (
	StatusIdle       = "idle"
	StatusPulling    = "pulling"
	StatusRecreating = "recreating"
	StatusFinished   = "finished"
	StatusFailed     = "failed"
	StatusBusy       = "busy"
)

// Status is the helper's last-update record, persisted across recreates so
// the panel can reconcile its auto-update status after it restarts.
type Status struct {
	Status string    `json:"status"`
	Image  string    `json:"image,omitempty"`
	Log    string    `json:"log,omitempty"`
	Error  string    `json:"error,omitempty"`
	At     time.Time `json:"at,omitempty"`
}

// Runner executes a docker command in dir and returns its combined output.
// Injectable for tests; the default runs the real docker CLI.
type Runner func(ctx context.Context, dir string, args ...string) (string, error)

func defaultRunner(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Dir = dir
	// Cap retained output: a chatty pull must not OOM the helper.
	buf := &tailBuffer{max: 256 << 10}
	cmd.Stdout = buf
	cmd.Stderr = buf
	err := cmd.Run()
	return buf.String(), err
}

// tailBuffer keeps only the last max bytes written.
type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = append([]byte{}, t.buf[len(t.buf)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return string(t.buf) }

var tagPattern = regexp.MustCompile(`^(?:latest|next|nightly|v?\d+\.\d+\.\d+(?:[-.][A-Za-z0-9.]+)?)$`)

// allowedRepos are the only image repositories the helper will ever pull.
var allowedRepos = []string{
	"ghcr.io/foisalislambd/dockfin",
	"docker.io/foisalislambd/dockfin",
	"foisalislambd/dockfin",
}

// ValidateImage reports whether ref is an official dockfin image reference
// with an allowed tag. Digests, registry ports, extra path segments,
// whitespace and shell metacharacters are all rejected by construction:
// the reference must be exactly <allowed repo>:<allowed tag>.
func ValidateImage(ref string) error {
	for _, repo := range allowedRepos {
		if strings.HasPrefix(ref, repo+":") {
			tag := strings.TrimPrefix(ref, repo+":")
			if tagPattern.MatchString(tag) {
				return nil
			}
			return fmt.Errorf("image tag %q is not allowed (want latest, next, nightly or a semver tag)", tag)
		}
	}
	return fmt.Errorf("image %q is not allowed (want ghcr.io/foisalislambd/dockfin:<tag> or docker.io/foisalislambd/dockfin:<tag>)", ref)
}

var composeImageLine = regexp.MustCompile(`(?m)^(\s*image:\s*)(?:["']?)([^\s"']*dockfin[^\s"']*)(?:["']?)(\s*)$`)

// RewriteComposeImage points every dockfin service (the panel and the
// dockfin-updater helper, which run the same image) at the target image
// reference. Other services (postgres, …) are untouched. Returns the new
// content and whether anything changed.
func RewriteComposeImage(content, image string) (string, bool) {
	changed := false
	out := composeImageLine.ReplaceAllStringFunc(content, func(m string) string {
		parts := composeImageLine.FindStringSubmatch(m)
		if len(parts) != 4 {
			return m
		}
		// Only the control-plane image itself: a service image that merely
		// contains "dockfin" (dockfin-backup, mydockfin, …) must not be
		// rewritten to the panel image.
		if !IsDockfinImage(parts[2]) {
			return m
		}
		if parts[2] == image {
			return m
		}
		changed = true
		return parts[1] + image + parts[3]
	})
	return out, changed
}

// IsDockfinImage reports whether ref names the dockfin control-plane image
// (any registry/tag), as opposed to an unrelated image containing the word.
func IsDockfinImage(ref string) bool {
	base := ref
	if i := strings.IndexAny(base, ":@"); i >= 0 {
		// Keep a registry port (host:5000/…) intact: only strip the tag
		// when the colon comes after the last slash.
		if j := strings.LastIndex(base, "/"); i > j {
			base = base[:i]
		} else if k := strings.LastIndex(base, ":"); k > j {
			base = base[:k]
		}
	}
	return base == "dockfin" || strings.HasSuffix(base, "/foisalislambd/dockfin")
}

// composeHasDockfinImage reports whether content has at least one dockfin
// image line (so an update would actually change the panel/helper).
func composeHasDockfinImage(content string) bool {
	for _, m := range composeImageLine.FindAllStringSubmatch(content, -1) {
		if len(m) == 4 && IsDockfinImage(m[2]) {
			return true
		}
	}
	return false
}

// Server is the updater helper HTTP service.
type Server struct {
	token  string
	dir    string
	runner Runner
	logger *slog.Logger

	// mu is the single-flight update lock: held from POST /update through
	// the background recreate, so a second update gets 409 busy.
	mu sync.Mutex

	statusMu sync.Mutex
	status   Status

	// recreateDelay lets the 202 response flush before `compose up -d`
	// recreates this very process. Tests shrink it.
	recreateDelay time.Duration
	pullTimeout   time.Duration
	upTimeout     time.Duration
	now           func() time.Time
}

// New builds a Server, loading any persisted status from dir. The token
// must be at least MinTokenLength characters; a nil runner uses the real
// docker CLI.
func New(token, dir string, runner Runner) (*Server, error) {
	if len(token) < MinTokenLength {
		return nil, fmt.Errorf("DOCKFIN_UPDATER_TOKEN must be at least %d characters", MinTokenLength)
	}
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("updater compose directory is empty")
	}
	if runner == nil {
		runner = defaultRunner
	}
	s := &Server{
		token:         token,
		dir:           dir,
		runner:        runner,
		logger:        slog.Default(),
		status:        Status{Status: StatusIdle},
		recreateDelay: 500 * time.Millisecond,
		pullTimeout:   15 * time.Minute,
		upTimeout:     15 * time.Minute,
		now:           time.Now,
	}
	if err := s.loadStatus(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Server) statusPath() string { return filepath.Join(s.dir, StatusFileName) }

func (s *Server) loadStatus() error {
	// Capped read: a planted huge status file in the mounted install
	// dir must not OOM the helper at startup.
	f, err := os.Open(s.statusPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read updater status: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(f, 64<<10))
	f.Close()
	if err != nil {
		return fmt.Errorf("read updater status: %w", err)
	}
	var st Status
	if err := json.Unmarshal(data, &st); err != nil {
		// A corrupt/truncated status record must not brick the helper
		// forever (it is the only update path): start idle and let the
		// next persist overwrite it.
		if s.logger != nil {
			s.logger.Warn("updater status unreadable; starting idle", "err", err)
		}
		s.status = Status{Status: StatusIdle}
		return nil
	}
	if st.Status == "" {
		st.Status = StatusIdle
	}
	s.status = st
	return nil
}

// persist records st in memory and atomically on disk (tmp + rename, 0600)
// so the record survives this process being recreated by its own update.
func (s *Server) persist(st Status) error {
	st.At = s.now().UTC()
	st.Log = trimLog(st.Log)
	// Held across the file write: currentStatus() then never observes a
	// status that is not yet the persisted record, and concurrent persists
	// cannot rename an older record over a newer one.
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.status = st
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, ".updater-status-*.tmp")
	if err != nil {
		return fmt.Errorf("write updater status: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("write updater status: %w", err)
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return fmt.Errorf("write updater status: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("write updater status: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write updater status: %w", err)
	}
	if err := os.Rename(tmpName, s.statusPath()); err != nil {
		return fmt.Errorf("write updater status: %w", err)
	}
	return nil
}

func (s *Server) currentStatus() Status {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	return s.status
}

// Handler returns the authenticated HTTP API:
//
//	GET  /healthz  -> {"status":"ok"}
//	GET  /status   -> last Status record
//	POST /update   -> {"image":"ghcr.io/foisalislambd/dockfin:latest"}
//	                  202 recreating / 409 busy / 400 invalid / 502 failed
//
// Every route requires Authorization: Bearer <token>.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(w, http.StatusUnauthorized, Status{Status: "unauthorized", Error: "missing or invalid bearer token"})
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/healthz":
			writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		case r.Method == http.MethodGet && r.URL.Path == "/status":
			writeJSON(w, http.StatusOK, s.currentStatus())
		case r.Method == http.MethodPost && r.URL.Path == "/update":
			s.handleUpdate(w, r)
		case r.URL.Path == "/healthz" || r.URL.Path == "/status" || r.URL.Path == "/update":
			writeJSON(w, http.StatusMethodNotAllowed, Status{Status: "method_not_allowed", Error: r.Method + " not allowed on " + r.URL.Path})
		default:
			writeJSON(w, http.StatusNotFound, Status{Status: "not_found", Error: "unknown route " + r.URL.Path})
		}
	})
}

// authorized compares bearer tokens in constant time. Both sides are hashed
// first so neither length nor prefix leaks through timing.
func (s *Server) authorized(r *http.Request) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return false
	}
	gotHash := sha256.Sum256([]byte(got))
	wantHash := sha256.Sum256([]byte(s.token))
	return subtle.ConstantTimeCompare(gotHash[:], wantHash[:]) == 1
}

type updateRequest struct {
	Image string `json:"image"`
}

func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	var req updateRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, Status{Status: "invalid", Error: "invalid request body: " + err.Error()})
		return
	}
	// Exactly one JSON object, nothing trailing.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, Status{Status: "invalid", Error: "invalid request body: trailing data"})
		return
	}
	if err := ValidateImage(req.Image); err != nil {
		writeJSON(w, http.StatusBadRequest, Status{Status: "invalid", Image: req.Image, Error: err.Error()})
		return
	}
	if !s.mu.TryLock() {
		writeJSON(w, http.StatusConflict, Status{Status: StatusBusy, Image: req.Image, Error: "an update is already in progress"})
		return
	}
	transferred := false
	defer func() {
		if rec := recover(); rec != nil {
			s.logger.Error("updater update panic", "panic", rec)
			if !transferred {
				_ = s.persist(Status{Status: StatusFailed, Image: req.Image, Error: fmt.Sprintf("updater panic: %v", rec)})
				s.mu.Unlock()
				writeJSON(w, http.StatusInternalServerError, Status{Status: StatusFailed, Image: req.Image, Error: "updater panic"})
			}
		}
	}()
	// From here the lock is ours. On the 202 path ownership transfers to
	// the recreate goroutine; every other path unlocks before returning.
	image := req.Image

	prevCompose, err := s.rewriteCompose(image)
	if err != nil {
		s.fail(w, image, "", err)
		return
	}
	// Until the pull succeeds the compose file must not keep pointing
	// at the new image: a host reboot / manual `compose up` after a
	// failed pull would try to start an unavailable or broken image
	// and the panel would not come back. Restore on every fail path.
	restoreCompose := func() {
		if prevCompose != nil {
			if rerr := writeFileAtomic(filepath.Join(s.dir, ComposeFileName), prevCompose, 0o644); rerr != nil {
				s.logger.Error("updater restore compose failed", "err", rerr)
			}
		}
	}
	// Persist before pulling: if the status file is unwritable the update
	// record would be lost when the stack recreates, so fail visibly now
	// instead of recreating with no trace.
	if err := s.persist(Status{Status: StatusPulling, Image: image}); err != nil {
		restoreCompose()
		s.fail(w, image, "", err)
		return
	}

	// The pull must finish even if the panel disconnects or restarts, so it
	// is detached from the request context (but still time-bounded).
	pullCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), s.pullTimeout)
	out, err := s.runner(pullCtx, s.dir, "compose", "pull")
	cancel()
	if err != nil {
		restoreCompose()
		s.fail(w, image, out, fmt.Errorf("docker compose pull: %w", err))
		return
	}
	// Checkpoint "recreating" BEFORE responding: `compose up -d` below
	// recreates the panel and this helper, so this record (plus the 202)
	// is what the restarted panel reconciles from.
	if err := s.persist(Status{Status: StatusRecreating, Image: image, Log: out}); err != nil {
		restoreCompose()
		s.fail(w, image, out, err)
		return
	}
	s.logger.Info("updater pulled image, recreating containers", "image", image)
	transferred = true
	go s.recreate(image, out)
	writeJSON(w, http.StatusAccepted, Status{Status: StatusRecreating, Image: image, Log: trimLog(out), At: s.currentStatus().At})
}

// fail persists a failed status, releases the single-flight lock and
// answers 502 with the log tail so the panel can surface it verbatim.
func (s *Server) fail(w http.ResponseWriter, image, log string, err error) {
	st := Status{Status: StatusFailed, Image: image, Log: log, Error: err.Error()}
	if perr := s.persist(st); perr != nil {
		s.logger.Error("updater persist failed status", "err", perr)
	}
	s.logger.Error("updater update failed", "image", image, "err", err)
	s.mu.Unlock()
	st.Log = trimLog(log)
	st.At = s.currentStatus().At
	writeJSON(w, http.StatusBadGateway, st)
}

// recreate runs `docker compose up -d` after a short delay so the 202
// response flushes first. This process is usually killed mid-command when
// compose recreates the helper; the persisted "recreating" status is the
// record. If the command returns and we are still alive, persist the
// outcome. Holds the single-flight lock throughout.
func (s *Server) recreate(image, pullLog string) {
	defer s.mu.Unlock()
	defer func() {
		if rec := recover(); rec != nil {
			s.logger.Error("updater recreate panic", "panic", rec)
			_ = s.persist(Status{Status: StatusFailed, Image: image, Log: pullLog, Error: fmt.Sprintf("updater panic: %v", rec)})
		}
	}()
	if s.recreateDelay > 0 {
		time.Sleep(s.recreateDelay)
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.upTimeout)
	defer cancel()
	out, err := s.runner(ctx, s.dir, "compose", "up", "-d")
	log := strings.TrimSpace(pullLog) + "\n" + strings.TrimSpace(out)
	if err != nil {
		st := Status{Status: StatusFailed, Image: image, Log: log, Error: fmt.Sprintf("docker compose up -d: %v", err)}
		if perr := s.persist(st); perr != nil {
			s.logger.Error("updater persist failed status", "err", perr)
		}
		s.logger.Error("updater recreate failed", "image", image, "err", err)
		return
	}
	if err := s.persist(Status{Status: StatusFinished, Image: image, Log: log}); err != nil {
		s.logger.Error("updater persist finished status", "err", err)
	}
	s.logger.Info("updater recreate finished", "image", image)
}

// rewriteCompose points the compose file's dockfin image lines at image.
// No change (already on that image) leaves the file untouched. Returns
// the previous content (nil when unchanged) so the caller can roll back
// if the pull fails.
func (s *Server) rewriteCompose(image string) ([]byte, error) {
	path := filepath.Join(s.dir, ComposeFileName)
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", ComposeFileName, err)
	}
	content, err := io.ReadAll(io.LimitReader(f, 4<<20))
	f.Close()
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", ComposeFileName, err)
	}
	if !composeHasDockfinImage(string(content)) {
		return nil, fmt.Errorf("no dockfin image line found in %s — refusing to update", ComposeFileName)
	}
	next, changed := RewriteComposeImage(string(content), image)
	if !changed {
		return nil, nil
	}
	if err := writeFileAtomic(path, []byte(next), 0o644); err != nil {
		return nil, err
	}
	return content, nil
}

// writeFileAtomic writes via a temp file in the same directory + rename,
// falling back to a direct write if the rename fails (e.g. the compose
// file itself is bind-mounted, where rename cannot replace it).
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	// Preserve a stricter existing mode: an operator compose file at
	// 0600 (inline secrets) must not be widened to 0644 by an update.
	if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 == 0 {
		perm = fi.Mode().Perm()
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".dockfin-compose-*.tmp")
	if err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		// Direct-write fallback must not follow a planted symlink
		// out of the install dir.
		if fi, lerr := os.Lstat(path); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("write %s: refusing to follow symlink", filepath.Base(path))
		}
		if werr := os.WriteFile(path, data, perm); werr != nil {
			return fmt.Errorf("write %s: %w", filepath.Base(path), werr)
		}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func trimLog(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 4000 {
		return strings.ToValidUTF8(s[len(s)-4000:], "")
	}
	return s
}

// Run serves the updater helper on addr until ctx is cancelled, then shuts
// down gracefully. It needs no database or master key — only the token and
// the compose directory.
func Run(ctx context.Context, addr, token, dir string) error {
	s, err := New(token, dir, nil)
	if err != nil {
		return err
	}
	if strings.TrimSpace(addr) == "" {
		addr = DefaultAddr
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// No WriteTimeout: POST /update legitimately holds the response
		// open for the whole image pull (up to pullTimeout).
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 16 << 10,
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("updater listen %s: %w", addr, err)
	}
	slog.Info("dockfin updater listening", "addr", ln.Addr().String(), "dir", dir)
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}
