package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dockfin/dockfin/internal/updater"
)

// defaultUpdateImage is the control-plane image repository (without tag).
const defaultUpdateImage = "ghcr.io/foisalislambd/dockfin"

// dockerSocketPath is the host socket that must be mounted into the control-plane
// container for legacy self-update to work. New installs instead run the
// dockfin-updater helper (the only socket holder) and set DOCKFIN_UPDATER_URL.
const dockerSocketPath = "/var/run/docker.sock"

// updateTagForChannel maps the instance update channel to an image tag.
func updateTagForChannel(channel string) string {
	switch strings.TrimSpace(strings.ToLower(channel)) {
	case "next":
		return "next"
	case "nightly":
		return "nightly"
	default:
		return "latest"
	}
}

// updateImageRef builds the fully-qualified image reference for a channel.
// registry is the instance docker_registry_url (docker.io or ghcr.io).
func updateImageRef(registry, channel string) string {
	repo := defaultUpdateImage
	if host := strings.TrimSpace(registry); host != "" && host != "ghcr.io" {
		host = strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://")
		repo = strings.TrimRight(host, "/") + "/foisalislambd/dockfin"
	}
	return repo + ":" + updateTagForChannel(channel)
}

// autoUpdateDir is the compose project directory on the host.
func autoUpdateDir() string {
	if d := strings.TrimSpace(os.Getenv("DOCKFIN_DIR")); d != "" {
		return d
	}
	return "/data/dockfin"
}

// updaterURL is the dockfin-updater helper base URL, e.g.
// http://dockfin-updater:8090. Empty means legacy in-panel socket update.
func updaterURL() string {
	raw := strings.TrimRight(strings.TrimSpace(os.Getenv("DOCKFIN_UPDATER_URL")), "/")
	if raw == "" {
		return ""
	}
	// The updater bearer token rides on every call: never send it in
	// plaintext to a routable host. Plain http is only for the
	// compose-internal helper (single-label service name) or loopback.
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	if u.Scheme == "http" {
		host := u.Hostname()
		if host != "localhost" && strings.Contains(host, ".") {
			if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
				return ""
			}
		}
	}
	return raw
}

func updaterToken() string {
	return os.Getenv("DOCKFIN_UPDATER_TOKEN")
}

// autoUpdateAllowed: the updater helper is configured, or (legacy) a usable
// docker socket is mounted, or an explicit opt-in for environments where
// the socket lives elsewhere.
func autoUpdateAllowed() bool {
	if updaterURL() != "" || os.Getenv("DOCKFIN_AUTO_UPDATE") == "1" {
		return true
	}
	_, err := os.Stat(dockerSocketPath)
	return err == nil
}

// rewriteComposeImage points the dockfin service at the target image reference.
// Kept as a thin wrapper over the updater package (which owns the logic now
// that the helper performs the rewrite) so existing callers/tests are stable.
func rewriteComposeImage(content, image string) (string, bool) {
	return updater.RewriteComposeImage(content, image)
}

func isDockfinImage(ref string) bool {
	return updater.IsDockfinImage(ref)
}

// autoUpdateInFlight is set while this process is performing an update, so
// reconcile does not fight its own in-flight attempt. Package-level because
// the update goroutine outlives a single tick.
var autoUpdateInFlight atomic.Bool

// updaterHTTPClient is the client for helper calls; per-request timeouts are
// set via context. Tests point DOCKFIN_UPDATER_URL at an httptest server.
var updaterHTTPClient = &http.Client{}

type updaterStatusResponse struct {
	Status string    `json:"status"`
	Image  string    `json:"image"`
	Log    string    `json:"log"`
	Error  string    `json:"error"`
	At     time.Time `json:"at"`
}

// updaterHTTPError is a non-2xx answer from the helper (as opposed to the
// helper being unreachable at the network level).
type updaterHTTPError struct {
	Code int
	Body string
}

func (e *updaterHTTPError) Error() string {
	return fmt.Sprintf("updater helper answered HTTP %d: %s", e.Code, trimLog(e.Body))
}

// updaterRequest calls the helper with the shared bearer token and returns
// the status code and (size-limited) body.
func updaterRequest(ctx context.Context, method, path string, payload any, timeout time.Duration) (int, []byte, error) {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, updaterURL()+path, body)
	if err != nil {
		return 0, nil, err
	}
	if tok := updaterToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := updaterHTTPClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
}

// checkUpdaterHealth verifies the helper is reachable and the token matches
// before an update minute is claimed, so a dead helper fails visibly in the
// auto-update status instead of silently never updating.
func checkUpdaterHealth(ctx context.Context) error {
	code, data, err := updaterRequest(ctx, http.MethodGet, "/healthz", nil, 5*time.Second)
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return &updaterHTTPError{Code: code, Body: string(data)}
	}
	return nil
}

// updaterUnreachableMessage is the operator-facing status text when the
// helper cannot be reached or rejects us. It must stay actionable: the fix
// is re-running the installer (adds/refreshes the helper) or inspecting the
// helper container.
func updaterUnreachableMessage(url string, err error) string {
	var httpErr *updaterHTTPError
	if errors.As(err, &httpErr) {
		return fmt.Sprintf("updater helper at %s rejected the request (HTTP %d) — check DOCKFIN_UPDATER_TOKEN matches on panel and dockfin-updater, or re-run the installer; check: docker compose ps dockfin-updater", url, httpErr.Code)
	}
	return fmt.Sprintf("updater helper unreachable at %s — auto-update cannot run; re-run the installer or check: docker compose ps dockfin-updater (%v)", url, err)
}

func (r *Runner) runAutoUpdate(ctx context.Context, minute time.Time) {
	st, err := r.Store.GetInstanceSettings(ctx)
	if err != nil {
		return
	}
	// Reconcile a previous update first, every tick and before the
	// frequency/enabled checks: after the panel restarts mid-update its
	// status is stuck at "running" until the helper's record is folded in.
	r.reconcileAutoUpdate(ctx, st.AutoUpdateLastStatus, st.AutoUpdateLastAt, minute)
	if !st.IsAutoUpdateEnabled {
		return
	}
	if !Matches(st.AutoUpdateFrequency, minute) {
		return
	}
	ran, err := r.Store.AutoUpdateRanThisMinute(ctx, minute)
	if err != nil || ran {
		return
	}
	if autoUpdateInFlight.Load() {
		return // this process is already performing an update
	}
	if url := updaterURL(); url != "" {
		if st.AutoUpdateLastStatus == "running" && st.AutoUpdateLastAt != nil &&
			minute.Sub(*st.AutoUpdateLastAt) <= 30*time.Minute {
			// A previous attempt is still being carried out by the helper
			// (e.g. the panel restarted mid-pull). Reconcile above folds in
			// the outcome; starting another would only earn a 409 and
			// overwrite the status with a misleading failure.
			return
		}
		// Health-check BEFORE claiming the minute: a dead helper must be
		// visible as failed, never as a phantom "running".
		if err := checkUpdaterHealth(ctx); err != nil {
			_ = r.Store.SetAutoUpdateStatus(ctx, "failed", updaterUnreachableMessage(url, err))
			r.Logger.Error("auto-update helper unreachable", "url", url, "err", err)
			return
		}
	} else if !autoUpdateAllowed() {
		_ = r.Store.SetAutoUpdateStatus(ctx, "skipped",
			"auto-update helper not configured and docker socket not available — re-run the installer to add the dockfin-updater helper, or mount /var/run/docker.sock / set DOCKFIN_AUTO_UPDATE=1")
		return
	}
	image := updateImageRef(st.DockerRegistryURL, st.UpdateChannel)
	// CAS + atomic minute claim: manual update racing this tick, or another replica, must not both start.
	if !autoUpdateInFlight.CompareAndSwap(false, true) {
		return
	}
	claimed, err := r.Store.ClaimAutoUpdateMinute(ctx, minute, "updating to "+image)
	if err != nil {
		autoUpdateInFlight.Store(false)
		r.Logger.Error("auto-update claim", "err", err)
		return
	}
	if !claimed {
		autoUpdateInFlight.Store(false)
		return
	}
	go func() {
		defer autoUpdateInFlight.Store(false)
		defer func() {
			if rec := recover(); rec != nil {
				r.Logger.Error("auto-update panic", "panic", rec)
			}
		}()
		bg := context.Background()
		status, msg := r.performAutoUpdate(bg, image)
		_ = r.Store.SetAutoUpdateStatus(bg, status, msg)
		r.Logger.Info("auto-update finished", "image", image, "status", status)
	}()
}

// reconcileAutoUpdate folds the helper's persisted record into the instance
// auto-update status when the panel restarted (or is still running) with a
// "running" status from an update the helper carried out.
func (r *Runner) reconcileAutoUpdate(ctx context.Context, lastStatus string, lastAt *time.Time, now time.Time) {
	url := updaterURL()
	if url == "" || lastStatus != "running" || autoUpdateInFlight.Load() {
		return
	}
	code, data, err := updaterRequest(ctx, http.MethodGet, "/status", nil, 5*time.Second)
	if err == nil && code != http.StatusOK {
		err = &updaterHTTPError{Code: code, Body: string(data)}
	}
	var helper *updaterStatusResponse
	if err == nil {
		var parsed updaterStatusResponse
		if jerr := json.Unmarshal(data, &parsed); jerr != nil {
			err = jerr
		} else {
			helper = &parsed
		}
	}
	status, msg, apply := reconcileDecision(url, lastAt, helper, err, now)
	if !apply {
		return
	}
	if err := r.Store.SetAutoUpdateStatus(ctx, status, msg); err != nil {
		r.Logger.Error("auto-update reconcile", "err", err)
		return
	}
	r.Logger.Info("auto-update reconciled from updater helper", "status", status)
}

// reconcileDecision is the pure core of reconcileAutoUpdate, split out for
// tests. helper is nil when the status fetch failed (err set).
func reconcileDecision(url string, lastAt *time.Time, helper *updaterStatusResponse, fetchErr error, now time.Time) (string, string, bool) {
	if fetchErr != nil {
		// The helper may simply be mid-recreate itself. Only give up (and
		// say so visibly) once "running" is clearly stale.
		if lastAt != nil && now.Sub(*lastAt) > 30*time.Minute {
			return "failed", updaterUnreachableMessage(url, fetchErr), true
		}
		return "", "", false
	}
	if helper == nil {
		return "", "", false
	}
	// Ignore a record that long predates this attempt (e.g. the panel was
	// restarted between claiming "running" and the POST reaching the
	// helper, whose file still holds last cycle's outcome). The slack is
	// generous because the DB "running" timestamp is refreshed when the
	// 202 lands, just after the helper persists "recreating".
	if lastAt != nil && !helper.At.IsZero() && helper.At.Before(lastAt.Add(-30*time.Minute)) {
		return "", "", false
	}
	switch helper.Status {
	case updater.StatusRecreating, updater.StatusFinished:
		return "finished", trimLog(fmt.Sprintf("updated to %s via updater helper (panel restarted)\n%s", helper.Image, helper.Log)), true
	case updater.StatusFailed:
		detail := helper.Error
		if helper.Log != "" {
			detail = strings.TrimSpace(detail + "\n" + helper.Log)
		}
		return "failed", trimLog(fmt.Sprintf("auto-update via updater helper failed for %s\n%s", helper.Image, detail)), true
	default:
		// idle / pulling / anything else: the attempt may still be in
		// flight; leave "running" alone.
		return "", "", false
	}
}

func (r *Runner) performAutoUpdate(ctx context.Context, image string) (string, string) {
	if err := updater.ValidateImage(image); err != nil {
		return "failed", "refusing auto-update: " + err.Error()
	}
	if url := updaterURL(); url != "" {
		return performAutoUpdateViaHelper(ctx, url, image)
	}
	return r.performAutoUpdateLegacy(ctx, image)
}

// performAutoUpdateViaHelper asks the dockfin-updater helper to pull and
// recreate. The helper answers 202 once the image is pulled and the
// recreate is checkpointed; this panel is then recreated, so "running" is
// the honest status until reconcile (after restart) or a later tick folds
// in the helper's record.
func performAutoUpdateViaHelper(ctx context.Context, url, image string) (string, string) {
	// Client timeout must outlast the helper's 15m pull timeout.
	code, data, err := updaterRequest(ctx, http.MethodPost, "/update",
		map[string]string{"image": image}, 20*time.Minute)
	if err != nil {
		return "failed", updaterUnreachableMessage(url, err)
	}
	var resp updaterStatusResponse
	_ = json.Unmarshal(data, &resp)
	detail := strings.TrimSpace(resp.Error + "\n" + resp.Log)
	if detail == "" {
		detail = strings.TrimSpace(string(data))
	}
	switch code {
	case http.StatusAccepted:
		return "running", trimLog(fmt.Sprintf("pulled %s, recreating containers via updater helper\n%s", image, resp.Log))
	case http.StatusConflict:
		return "failed", trimLog("updater helper busy — an update is already in progress, try again later\n" + detail)
	default:
		return "failed", trimLog(fmt.Sprintf("updater helper update failed (HTTP %d)\n%s", code, detail))
	}
}

// performAutoUpdateLegacy is the pre-helper path: the panel itself holds
// docker.sock and runs compose pull/up in the host compose directory.
func (r *Runner) performAutoUpdateLegacy(ctx context.Context, image string) (string, string) {
	if err := updater.ValidateImage(image); err != nil {
		return "failed", "refusing auto-update: " + err.Error()
	}
	dir := autoUpdateDir()
	composePath := dir + "/docker-compose.yml"
	if content, err := os.ReadFile(composePath); err == nil {
		if next, changed := rewriteComposeImage(string(content), image); changed {
			if err := os.WriteFile(composePath, []byte(next), 0o644); err != nil {
				return "failed", fmt.Sprintf("rewrite compose image: %v", err)
			}
		}
	}
	var log strings.Builder
	out, err := runDockerCommand(ctx, dir, "compose", "pull")
	log.WriteString(strings.TrimSpace(out) + "\n")
	if err != nil {
		return "failed", fmt.Sprintf("docker compose pull: %v\n%s", err, trimLog(log.String()))
	}
	// `up -d` recreates this very container, so the process is usually killed
	// before it returns. Checkpoint the status first so the post-restart UI
	// shows the recreate rather than a phantom failure.
	_ = r.Store.SetAutoUpdateStatus(ctx, "running", trimLog("pulled "+image+", recreating containers\n"+log.String()))
	out, err = runDockerCommand(ctx, dir, "compose", "up", "-d")
	log.WriteString(strings.TrimSpace(out) + "\n")
	if err != nil {
		return "failed", fmt.Sprintf("docker compose up -d: %v\n%s", err, trimLog(log.String()))
	}
	return "finished", trimLog("updated to " + image + "\n" + log.String())
}

func runDockerCommand(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Dir = dir
	// Scrub panel secrets from the child environment and cap output:
	// compose interpolation only needs PATH/HOME plus the project .env.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	var buf bytes.Buffer
	cmd.Stdout = &cappedWriter{w: &buf, max: 1 << 20}
	cmd.Stderr = cmd.Stdout
	err := cmd.Run()
	return buf.String(), err
}

func trimLog(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 4000 {
		return strings.ToValidUTF8(s[len(s)-4000:], "")
	}
	return s
}

// cappedWriter discards output past max bytes so a chatty docker
// command cannot exhaust panel memory.
type cappedWriter struct {
	w   *bytes.Buffer
	max int
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if room := c.max - c.w.Len(); room > 0 {
		if len(p) > room {
			c.w.Write(p[:room])
		} else {
			c.w.Write(p)
		}
	}
	return len(p), nil
}
