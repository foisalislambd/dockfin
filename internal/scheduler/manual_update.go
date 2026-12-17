package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/dockfin/dockfin/internal/store"
)

// UpdaterInfo is the operator-facing state of the dockfin-updater helper,
// shown in Settings → Updates. It never carries the shared token.
type UpdaterInfo struct {
	Configured   bool   `json:"configured"`
	Healthy      bool   `json:"healthy"`
	State        string `json:"state"` // healthy | unreachable | not_configured
	Message      string `json:"message"`
	HelperStatus string `json:"helper_status,omitempty"`
	HelperImage  string `json:"helper_image,omitempty"`
}

// ProbeUpdater checks the helper live: health endpoint first, then its
// persisted status record (best effort).
func ProbeUpdater(ctx context.Context) UpdaterInfo {
	url := updaterURL()
	if url == "" {
		return UpdaterInfo{
			State:   "not_configured",
			Message: "Updater helper is not configured (legacy install). Re-run the installer to add the dockfin-updater helper; until then auto-update uses the legacy in-panel path if a Docker socket is mounted.",
		}
	}
	if err := checkUpdaterHealth(ctx); err != nil {
		return UpdaterInfo{
			Configured: true,
			State:      "unreachable",
			Message:    updaterUnreachableMessage(url, err),
		}
	}
	info := UpdaterInfo{
		Configured: true,
		Healthy:    true,
		State:      "healthy",
		Message:    "Updater helper is reachable and the token matches.",
	}
	if code, data, err := updaterRequest(ctx, http.MethodGet, "/status", nil, 5*time.Second); err == nil && code == http.StatusOK {
		var st updaterStatusResponse
		if json.Unmarshal(data, &st) == nil {
			info.HelperStatus = st.Status
			info.HelperImage = st.Image
		}
	}
	return info
}

// ErrUpdateBusy is returned when an update is already in flight (this
// process or the helper answering 409).
var ErrUpdateBusy = errors.New("an update is already in progress")

// ErrUpdaterUnavailable is returned when a manual update cannot start
// because the helper is unreachable or not configured.
var ErrUpdaterUnavailable = errors.New("updater helper unavailable")

// TriggerManualUpdate starts an immediate update through the helper,
// regardless of the auto-update schedule/enabled flag (the operator
// clicked "Update now"). Single-flight via autoUpdateInFlight plus the
// helper's own 409. The pull can take minutes, so it runs in a goroutine
// and progress lands in the instance auto-update status, same as the
// scheduled path. Returns the image being pulled.
func TriggerManualUpdate(ctx context.Context, st *store.Store) (string, error) {
	url := updaterURL()
	if url == "" {
		return "", fmt.Errorf("%w: not configured — re-run the installer to add the dockfin-updater helper", ErrUpdaterUnavailable)
	}
	if err := checkUpdaterHealth(ctx); err != nil {
		msg := updaterUnreachableMessage(url, err)
		_ = st.SetAutoUpdateStatus(ctx, "failed", msg)
		return "", fmt.Errorf("%w: %s", ErrUpdaterUnavailable, msg)
	}
	if !autoUpdateInFlight.CompareAndSwap(false, true) {
		return "", ErrUpdateBusy
	}
	settings, err := st.GetInstanceSettings(ctx)
	if err != nil {
		autoUpdateInFlight.Store(false)
		return "", err
	}
	image := updateImageRef(settings.DockerRegistryURL, settings.UpdateChannel)
	if err := st.SetAutoUpdateStatus(ctx, "running", "manual update to "+image); err != nil {
		autoUpdateInFlight.Store(false)
		return "", err
	}
	go func() {
		defer autoUpdateInFlight.Store(false)
		bg := context.Background()
		status, msg := performAutoUpdateViaHelper(bg, url, image)
		_ = st.SetAutoUpdateStatus(bg, status, msg)
	}()
	return image, nil
}
