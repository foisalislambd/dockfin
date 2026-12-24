// Package paneltls manages panel HTTPS: https://<public-ip>/ with a
// Let's Encrypt IP-address certificate (shortlived profile, ~160h), or
// https://<panel-domain>/ with a classic certificate.
//
// Design (verified on a real VPS): Traefik owns host :80/:443 and its
// ACME HTTP-01 handler intercepts every /.well-known/acme-challenge/
// request, answering 404 for tokens it did not create — so a separate
// panel ACME client cannot validate through it. Traefik v3.6 supports
// ACME issuance profiles, therefore issuance/renewal is delegated to a
// dedicated Traefik resolver (letsencrypt-ip, profile=shortlived, own
// acme-ip.json storage) and this package only keeps the route synced
// (via SSH, like the existing panel-domain route) and probes the
// served certificate for Settings status. Plain HTTP :8000 always
// stays up as fallback; nobody can be locked out by a cert failure.
package paneltls

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Status struct {
	Enabled     bool       `json:"enabled"`
	State       string     `json:"state"` // disabled|waiting|issuing|active|failed|invalid_ip
	Identifier  string     `json:"identifier,omitempty"`
	IsIP        bool       `json:"is_ip"`
	URL         string     `json:"url,omitempty"`
	Issuer      string     `json:"issuer,omitempty"`
	NotAfter    *time.Time `json:"not_after,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	LastAttempt *time.Time `json:"last_attempt,omitempty"`
}

type Manager struct {
	Dir        string // data dir; toggle persisted under Dir/tls
	Identifier string // public IP or panel domain
	Enabled    bool   // initial value; use SetEnabled at runtime
	Logger     *slog.Logger
	// SyncRoute writes the Traefik HTTPS route for the identifier
	// (proxy.EnsurePanelHTTPSRoute over SSH to the local server).
	SyncRoute func(ctx context.Context, identifier string) error
	// RemoveRoute drops the route when disabled.
	RemoveRoute func(ctx context.Context) error
	// ProbeAddr overrides the TLS probe target (tests); default
	// identifier:443.
	ProbeAddr string

	enabled atomic.Bool
	// removalPending: toggle is off but the HTTPS route may still be
	// live (removal failed, or persisted-off across a restart). Run
	// retries removal until it succeeds.
	removalPending atomic.Bool
	initOnce       sync.Once
	status         atomic.Pointer[Status]
	busy           atomic.Bool
}

var ErrBusy = errors.New("panel HTTPS sync already in progress")

func (m *Manager) log() *slog.Logger {
	if m.Logger != nil {
		return m.Logger
	}
	return slog.Default()
}

func (m *Manager) IsEnabled() bool {
	m.initOnce.Do(func() { m.enabled.Store(m.Enabled) })
	return m.enabled.Load()
}

func (m *Manager) SetEnabled(v bool) {
	m.initOnce.Do(func() {})
	m.enabled.Store(v)
	if v {
		m.setStatus(func(s *Status) {
			if s.State == "disabled" || s.State == "" {
				s.State = "waiting"
			}
		})
	}
}

// SetEnabledPersist toggles panel HTTPS and persists the choice in the
// data volume so it survives restarts/upgrades.
func (m *Manager) SetEnabledPersist(ctx context.Context, v bool) error {
	val := "0"
	if v {
		val = "1"
	}
	dir := filepath.Join(m.Dir, "tls")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "enabled"), []byte(val), 0o600); err != nil {
		return err
	}
	m.SetEnabled(v)
	if v {
		m.removalPending.Store(false)
	}
	if !v && m.RemoveRoute != nil {
		if err := m.RemoveRoute(ctx); err != nil {
			m.removalPending.Store(true)
			// The HTTPS redirect route is still live while the toggle
			// says disabled; surface it so the admin can retry instead
			// of being silently locked behind a broken cert.
			m.setStatus(func(s *Status) { s.State = "failed"; s.LastError = err.Error() })
			return err
		}
		m.removalPending.Store(false)
		m.setStatus(func(s *Status) { s.State = "disabled"; s.URL = "" })
	}
	return nil
}

// Load applies the persisted toggle, if any.
func (m *Manager) Load() {
	f, err := os.Open(filepath.Join(m.Dir, "tls", "enabled"))
	if err != nil {
		if !m.IsEnabled() {
			// No persisted toggle and HTTPS defaults off: a route
			// synced by a previous configuration may still exist.
			// Removal is idempotent; retry it from Run.
			m.removalPending.Store(true)
		}
		return
	}
	defer f.Close()
	raw := make([]byte, 64)
	n, _ := f.Read(raw)
	enabled := strings.TrimSpace(string(raw[:n])) == "1"
	m.SetEnabled(enabled)
	if !enabled {
		// A route synced before shutdown may still be live; removal
		// is idempotent, so retry it from Run.
		m.removalPending.Store(true)
	}
}

// ValidPublicIP reports whether s is a globally routable IP literal.
// Private/reserved/loopback addresses cannot get a public certificate.
func ValidPublicIP(s string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil || addr.Is4In6() {
		// ::ffff:1.2.3.4 is not an IP SAN Let's Encrypt will issue for.
		return false
	}
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	// netip counts CGNAT (100.64.0.0/10) and documentation ranges as
	// global; Let's Encrypt will not issue for them.
	for _, prefix := range []string{"100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24",
		"198.51.100.0/24", "203.0.113.0/24", "198.18.0.0/15", "240.0.0.0/4",
		"2001:db8::/32"} {
		if p, err := netip.ParsePrefix(prefix); err == nil && p.Contains(addr) {
			return false
		}
	}
	return true
}

func (m *Manager) isIP() bool { return net.ParseIP(strings.TrimSpace(m.Identifier)) != nil }

func (m *Manager) setStatus(mut func(*Status)) {
	for {
		old := m.status.Load()
		next := Status{Enabled: m.IsEnabled(), Identifier: m.Identifier, IsIP: m.isIP()}
		if old != nil {
			next = *old
			next.Enabled = m.IsEnabled()
			next.Identifier = m.Identifier
			next.IsIP = m.isIP()
		}
		mut(&next)
		if m.status.CompareAndSwap(old, &next) {
			return
		}
	}
}

func (m *Manager) Status() Status {
	if !m.IsEnabled() {
		// A failed route removal must stay visible: reporting plain
		// "disabled" while the HTTPS redirect route is still live
		// hides a lockout behind a broken cert.
		if m.removalPending.Load() {
			st := Status{Enabled: false, State: "disabled", Identifier: m.Identifier, IsIP: m.isIP(),
				LastError: "panel HTTPS route removal is pending; the HTTPS route may still be live"}
			if prev := m.status.Load(); prev != nil && prev.LastError != "" {
				// An actual removal failure (not just a persisted-off
				// retry armed at load) is a failed state.
				st.State = "failed"
				st.LastError = prev.LastError
			}
			return st
		}
		return Status{Enabled: false, State: "disabled", Identifier: m.Identifier, IsIP: m.isIP()}
	}
	if st := m.status.Load(); st != nil {
		return *st
	}
	return Status{Enabled: true, State: "waiting", Identifier: m.Identifier, IsIP: m.isIP()}
}

// syncDelay picks the next sync cadence from the current state.
// While a certificate is still issuing (fresh install: Traefik needs
// ~a minute for ACME, then the default-cert files must be synced),
// retry quickly so https://<ip>/ becomes warning-free within a
// minute or two of install. Once active, settle to a slow cadence
// that only keeps default-cert files synced after Traefik renewals.
func syncDelay(state string, ensureErr error) time.Duration {
	if ensureErr != nil {
		return 2 * time.Minute // proxy/SSH may still be coming up
	}
	switch state {
	case "active":
		return 15 * time.Minute
	case "disabled", "invalid_ip":
		return 15 * time.Minute
	default: // waiting, issuing, failed
		return 30 * time.Second
	}
}

// Run keeps the route synced and the status probed until ctx ends.
// Sync is idempotent; probing is a single TLS handshake.
func (m *Manager) Run(ctx context.Context) {
	for {
		delay := 15 * time.Minute
		if m.IsEnabled() {
			err := m.Ensure(ctx, false)
			if err != nil && ctx.Err() == nil {
				m.log().Warn("panel HTTPS", "err", err)
			}
			delay = syncDelay(m.Status().State, err)
		} else if m.removalPending.Load() && m.RemoveRoute != nil {
			if err := m.RemoveRoute(ctx); err != nil {
				if ctx.Err() == nil {
					m.log().Warn("panel HTTPS route removal retry", "err", err)
				}
				delay = 2 * time.Minute
			} else {
				m.removalPending.Store(false)
				m.setStatus(func(s *Status) { s.State = "disabled"; s.URL = ""; s.LastError = "" })
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// Ensure syncs the Traefik route and probes the served certificate.
// Traefik issues/renews the certificate itself once the route exists;
// a probe that finds no matching cert yet reports "issuing". force is
// the admin "renew now" action: it resyncs the route and reprobes
// immediately instead of waiting for the Run cadence, but it cannot
// force Traefik to reissue before its own renewal window.
func (m *Manager) Ensure(ctx context.Context, _ bool) error {
	if !m.IsEnabled() {
		return errors.New("panel HTTPS is disabled")
	}
	identifier := strings.TrimSpace(m.Identifier)
	if identifier == "" {
		m.setStatus(func(s *Status) {
			s.State = "invalid_ip"
			s.LastError = "no public IP or panel domain configured"
		})
		return errors.New("no public IP or panel domain configured for panel HTTPS")
	}
	if m.isIP() && !ValidPublicIP(identifier) {
		m.setStatus(func(s *Status) {
			s.State = "invalid_ip"
			s.LastError = identifier + " is not a public IP; set DOCKFIN_PUBLIC_IP to the server's public address (NAT setups need ports 80/443 reachable at that IP)"
		})
		return fmt.Errorf("%s is not a public IP", identifier)
	}
	if !m.busy.CompareAndSwap(false, true) {
		return ErrBusy
	}
	defer m.busy.Store(false)
	now := time.Now()
	m.setStatus(func(s *Status) { s.LastAttempt = &now })
	if m.SyncRoute != nil {
		if err := m.SyncRoute(ctx, identifier); err != nil {
			m.setStatus(func(s *Status) {
				if s.State != "active" {
					s.State = "failed"
				}
				s.LastError = err.Error()
			})
			return err
		}
	}
	return m.probe(ctx, identifier)
}

func (m *Manager) probe(ctx context.Context, identifier string) error {
	addr := m.ProbeAddr
	if addr == "" {
		addr = net.JoinHostPort(identifier, "443")
	}
	// Full verification: Go sends no SNI for IP literals (matching
	// browsers, hence the default-cert sync) but still verifies the
	// IP SAN against ServerName. "active" therefore means a browser
	// would accept the certificate without a warning.
	dialer := &tls.Dialer{Config: &tls.Config{
		ServerName: identifier,
		MinVersion: tls.VersionTLS12,
	}}
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := dialer.DialContext(probeCtx, "tcp", addr)
	if err != nil {
		m.setStatus(func(s *Status) {
			s.State = "issuing"
			s.LastError = "certificate not served yet: " + err.Error()
		})
		return nil // route synced; Traefik may still be issuing
	}
	defer conn.Close()
	state := conn.(*tls.Conn).ConnectionState()
	if len(state.PeerCertificates) == 0 {
		m.setStatus(func(s *Status) { s.State = "issuing"; s.LastError = "no certificate served yet" })
		return nil
	}
	leaf := state.PeerCertificates[0]
	matched := false
	if ip := net.ParseIP(identifier); ip != nil {
		for _, san := range leaf.IPAddresses {
			if san.Equal(ip) {
				matched = true
			}
		}
	} else {
		for _, san := range leaf.DNSNames {
			if strings.EqualFold(san, identifier) {
				matched = true
			}
		}
	}
	na := leaf.NotAfter
	if !matched || time.Now().After(leaf.NotAfter) {
		m.setStatus(func(s *Status) {
			s.State = "issuing"
			s.Issuer = leaf.Issuer.CommonName
			s.NotAfter = &na
			s.LastError = "served certificate does not match " + identifier + " yet (issuance in progress)"
		})
		return nil
	}
	host := identifier
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	m.setStatus(func(s *Status) {
		s.State = "active"
		s.Issuer = leaf.Issuer.CommonName
		s.NotAfter = &na
		s.URL = "https://" + host + "/"
		s.LastError = ""
	})
	return nil
}
