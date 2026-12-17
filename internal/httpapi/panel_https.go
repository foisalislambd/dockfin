package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/bootstrap"
	"github.com/dockfin/dockfin/internal/paneltls"
	"github.com/dockfin/dockfin/internal/proxy"
	"github.com/dockfin/dockfin/internal/sshdial"
	"github.com/dockfin/dockfin/internal/sshx"
	"golang.org/x/crypto/ssh"
)

// dialSelfHost opens SSH to the install host. After first register the
// bootstrapped server row exists and the normal pooled dial (pinned
// host key) is used. Before any user registers there is no server row
// yet, but panel HTTPS must already work from the install moment, so
// fall back to the same bootstrap keypair the installer seeded and
// pre-authorized on the host — the exact credential first-register
// bootstrap would use minutes later. No docker.sock is involved; this
// is the panel's existing SSH-to-host trust path, just earlier.
func (a *API) dialSelfHost(ctx context.Context) (client *ssh.Client, proxyType string, err error) {
	if a.Queue == nil || a.Queue.SSH == nil {
		return nil, "", fmt.Errorf("ssh pool not configured")
	}
	if teamID, serverID, refErr := a.Store.SelfServerRef(ctx, a.Cfg.PublicIP); refErr == nil {
		client, err = sshdial.DialClient(ctx, a.Store, a.Queue.SSH, teamID, serverID)
		if err != nil {
			return nil, "", fmt.Errorf("ssh dial local server: %w", err)
		}
		if srv, getErr := a.Store.GetServer(ctx, teamID, serverID); getErr == nil {
			proxyType = srv.ProxyType
		}
		return client, proxyType, nil
	}
	// Pre-register bootstrap path.
	if !a.Cfg.BootstrapSelf {
		return nil, "", fmt.Errorf("no local server yet and bootstrap disabled (DOCKFIN_BOOTSTRAP_SELF=0)")
	}
	publicIP := a.resolvedPublicIP()
	if publicIP == "" {
		return nil, "", fmt.Errorf("could not detect public IP — set DOCKFIN_PUBLIC_IP")
	}
	privPEM, pubAuth, err := bootstrap.EnsureKeyPair(a.Cfg.DataDir)
	if err != nil {
		return nil, "", fmt.Errorf("ssh key: %w", err)
	}
	sshUser := a.Cfg.BootstrapSSHUser
	if sshUser == "" {
		sshUser = bootstrap.DefaultSSHUser
	}
	sshPort := a.Cfg.BootstrapSSHPort
	if sshPort <= 0 {
		sshPort = bootstrap.DefaultSSHPort
	}
	// Dedupe record in the data volume; the host's authorized_keys was
	// seeded by the installer with this same key.
	if err := bootstrap.AuthorizePublicKey(sshUser, pubAuth); err != nil {
		return nil, "", fmt.Errorf("authorize ssh key for %s: %w", sshUser, err)
	}
	res, err := a.Queue.SSH.Dial(sshx.Target{
		Host:       publicIP,
		Port:       sshPort,
		User:       sshUser,
		PrivateKey: []byte(privPEM),
	})
	if err != nil {
		return nil, "", fmt.Errorf("ssh dial install host (pre-register): %w", err)
	}
	return res.Client, "traefik", nil
}

// SyncPanelHTTPSRoute writes the Traefik panel HTTPS route over SSH;
// Traefik then issues/renews the Let's Encrypt certificate itself.
// On a fresh install the proxy does not exist until first register, so
// start it here — that is what makes https://<ip>/ live from the
// install moment. Idempotent: a running proxy is left alone, and
// first-register bootstrap later finds it already running.
func (a *API) SyncPanelHTTPSRoute(ctx context.Context, identifier string) error {
	client, proxyType, err := a.dialSelfHost(ctx)
	if err != nil {
		return err
	}
	if strings.EqualFold(proxyType, "caddy") {
		return fmt.Errorf("panel HTTPS needs the Traefik proxy (this server uses Caddy)")
	}
	if proxy.ProxyStatus(client) != "running" {
		if err := sshx.EnsureDataDirs(client); err != nil {
			return err
		}
		if err := proxy.StartTraefik(client, a.Cfg.TraefikImage, "dockfin", a.Cfg.AcmeEmail); err != nil {
			return fmt.Errorf("start proxy for panel HTTPS: %w", err)
		}
		_ = proxy.EnsureProxyJoinedResourceNetworks(client)
	}
	if err := proxy.EnsurePanelHTTPSRoute(client, identifier, a.Cfg.AcmeEmail); err != nil {
		return err
	}
	if net.ParseIP(identifier) != nil {
		// No SNI for IP literals: install as Traefik default cert.
		// Not-yet-issued is fine; the sync loop retries quickly until
		// the certificate is served, then settles to a slow cadence.
		_, _ = proxy.SyncPanelHTTPSDefaultCert(client, identifier)
	}
	return nil
}

// RemovePanelHTTPSRoute drops the Traefik panel HTTPS route.
func (a *API) RemovePanelHTTPSRoute(ctx context.Context) error {
	client, _, err := a.dialSelfHost(ctx)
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
