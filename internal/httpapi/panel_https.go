package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/dockfin/dockfin/internal/paneltls"
	"github.com/dockfin/dockfin/internal/proxy"
	"github.com/dockfin/dockfin/internal/sshdial"
)

// SyncPanelHTTPSRoute writes the Traefik panel HTTPS route over SSH;
// Traefik then issues/renews the Let's Encrypt certificate itself.
func (a *API) SyncPanelHTTPSRoute(ctx context.Context, identifier string) error {
	if a.Queue == nil || a.Queue.SSH == nil {
		return fmt.Errorf("ssh pool not configured")
	}
	teamID, serverID, err := a.Store.SelfServerRef(ctx, a.Cfg.PublicIP)
	if err != nil {
		return fmt.Errorf("no local server yet — register/bootstrap first")
	}
	client, err := sshdial.DialClient(ctx, a.Store, a.Queue.SSH, teamID, serverID)
	if err != nil {
		return fmt.Errorf("ssh dial local server: %w", err)
	}
	if err := proxy.EnsurePanelHTTPSRoute(client, identifier, a.Cfg.AcmeEmail); err != nil {
		return err
	}
	if net.ParseIP(identifier) != nil {
		// No SNI for IP literals: install as Traefik default cert.
		// Not-yet-issued is fine; the hourly sync retries.
		_, _ = proxy.SyncPanelHTTPSDefaultCert(client, identifier)
	}
	return nil
}

// RemovePanelHTTPSRoute drops the Traefik panel HTTPS route.
func (a *API) RemovePanelHTTPSRoute(ctx context.Context) error {
	if a.Queue == nil || a.Queue.SSH == nil {
		return fmt.Errorf("ssh pool not configured")
	}
	teamID, serverID, err := a.Store.SelfServerRef(ctx, a.Cfg.PublicIP)
	if err != nil {
		return fmt.Errorf("no local server yet")
	}
	client, err := sshdial.DialClient(ctx, a.Store, a.Queue.SSH, teamID, serverID)
	if err != nil {
		return err
	}
	return proxy.RemovePanelHTTPSRoute(client)
}

func (a *API) handlePanelHTTPSStatus(w http.ResponseWriter, r *http.Request) {
	if !a.requireInstanceAdmin(w, r) {
		return
	}
	if a.PanelTLS == nil {
		writeJSON(w, http.StatusOK, paneltls.Status{Enabled: false, State: "disabled"})
		return
	}
	st := a.PanelTLS.Status()
	// Refresh in the background when issuance may have completed since
	// the last probe, so Settings does not show a stale "issuing".
	if st.Enabled && (st.State != "active" || st.LastAttempt == nil ||
		time.Since(*st.LastAttempt) > 15*time.Minute) {
		go func() { _ = a.PanelTLS.Ensure(context.Background(), false) }()
	}
	writeJSON(w, http.StatusOK, st)
}

func (a *API) handlePanelHTTPSRenew(w http.ResponseWriter, r *http.Request) {
	if !a.requireInstanceAdmin(w, r) {
		return
	}
	if a.PanelTLS == nil {
		writeError(w, http.StatusConflict, "panel HTTPS is not configured")
		return
	}
	// Issuance can take a minute (ACME validation); run it in the
	// background and let the UI poll status.
	go func() {
		if err := a.PanelTLS.Ensure(context.Background(), true); err != nil &&
			!errors.Is(err, paneltls.ErrBusy) && a.Logger != nil {
			a.Logger.Warn("panel HTTPS renew", "err", err)
		}
	}()
	writeJSON(w, http.StatusAccepted, a.PanelTLS.Status())
}

func (a *API) handlePanelHTTPSToggle(w http.ResponseWriter, r *http.Request) {
	if !a.requireInstanceAdmin(w, r) {
		return
	}
	if a.PanelTLS == nil {
		writeError(w, http.StatusConflict, "panel HTTPS is not configured")
		return
	}
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := a.PanelTLS.SetEnabledPersist(r.Context(), body.Enabled); err != nil {
		writeError(w, http.StatusInternalServerError, "could not persist HTTPS setting")
		return
	}
	if body.Enabled {
		go func() {
			_ = a.PanelTLS.Ensure(context.Background(), false)
		}()
	}
	writeJSON(w, http.StatusOK, a.PanelTLS.Status())
}
