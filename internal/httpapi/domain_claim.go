package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/dockfin/dockfin/internal/proxy"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

// Domain ownership: a hostname may be claimed by exactly one resource in
// the whole instance. Without this, any tenant could set their FQDN to
// another tenant's domain; Traefik then has two Host routers for the same
// name and routing (and Let's Encrypt issuance) is nondeterministic — a
// cross-tenant traffic/data leak.
//
// Two layers: assertDomainAvailable is the friendly handler-side check
// (read-then-write) over applications, services, service_domains and
// previews; store.ClaimDomains on the domain_claims table (migration
// 00047, backfilled from existing FQDNs) is the atomic backstop wired into
// every domain write path below, so concurrent claims cannot both win.

var errDomainClaimed = errors.New("domain is already in use by another resource")

func hostsFromFQDN(fqdn string) []string {
	var hosts []string
	for _, entry := range proxy.SplitDomainEntries(fqdn) {
		h := strings.ToLower(strings.TrimSpace(proxy.HostFromDomainEntry(entry)))
		h = strings.TrimSuffix(h, ".")
		if h != "" {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// hostsConflict reports whether two claimed hosts collide, treating a
// wildcard claim (*.example.com) as covering every subdomain.
func hostsConflict(a, b string) bool {
	if a == b {
		return true
	}
	if strings.HasPrefix(a, "*.") && strings.HasSuffix(b, a[1:]) && b != a[2:] {
		return true
	}
	if strings.HasPrefix(b, "*.") && strings.HasSuffix(a, b[1:]) && a != b[2:] {
		return true
	}
	return false
}

// assertDomainAvailable rejects fqdn hosts already claimed by a different
// resource. excludeKind/excludeID identify the resource being updated
// ("application", "service", "service_domain", "preview"; uuid.Nil on
// create). For service domains the parent service's own FQDN claim is
// also excluded via excludeServiceID.
func (a *API) assertDomainAvailable(r *http.Request, fqdn, excludeKind string, excludeID uuid.UUID) error {
	want := hostsFromFQDN(fqdn)
	if len(want) == 0 {
		return nil
	}
	// The panel's own hostname/IP is not in the claims table, but a
	// tenant router for the same Host would race the panel route in
	// Traefik and could intercept panel logins. Reserve it here.
	var panelHosts []string
	if a.Cfg != nil {
		panelHosts = append(panelHosts, hostsFromFQDN(a.Cfg.PublicURL)...)
		if ip := strings.TrimSpace(a.Cfg.PublicIP); ip != "" {
			panelHosts = append(panelHosts, strings.ToLower(ip))
		}
	}
	if st, err := a.Store.GetInstanceSettings(r.Context()); err == nil && st != nil {
		panelHosts = append(panelHosts, hostsFromFQDN(st.PublicURL)...)
		if ip := strings.TrimSpace(st.PublicIPv4); ip != "" {
			panelHosts = append(panelHosts, strings.ToLower(ip))
		}
	}
	for _, have := range panelHosts {
		for _, w := range want {
			if hostsConflict(w, have) {
				return errDomainClaimed
			}
		}
	}
	// Duplicates within the request itself are fine (same resource).
	rows, err := a.Store.Pool.Query(r.Context(), `
		SELECT 'application', id, COALESCE(fqdn,'') FROM applications WHERE deleted_at IS NULL AND COALESCE(fqdn,'') <> ''
		UNION ALL
		SELECT 'service', id, COALESCE(fqdn,'') FROM services WHERE deleted_at IS NULL AND COALESCE(fqdn,'') <> ''
		UNION ALL
		SELECT 'service_domain', sd.id, COALESCE(sd.host,'') FROM service_domains sd
		  JOIN services sv ON sv.id = sd.service_id AND sv.deleted_at IS NULL
		  WHERE COALESCE(sd.host,'') <> ''
		UNION ALL
		SELECT 'preview', id, COALESCE(fqdn,'') FROM application_previews WHERE deleted_at IS NULL AND COALESCE(fqdn,'') <> ''`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, claimed string
		var id uuid.UUID
		if err := rows.Scan(&kind, &id, &claimed); err != nil {
			return err
		}
		if kind == excludeKind && id == excludeID {
			continue
		}
		for _, have := range hostsFromFQDN(claimed) {
			for _, w := range want {
				if hostsConflict(w, have) {
					return errDomainClaimed
				}
			}
		}
	}
	return rows.Err()
}

func (a *API) checkDomainClaim(w http.ResponseWriter, r *http.Request, fqdn, excludeKind string, excludeID uuid.UUID) bool {
	if err := a.assertDomainAvailable(r, fqdn, excludeKind, excludeID); err != nil {
		if errors.Is(err, errDomainClaimed) {
			writeError(w, http.StatusConflict, errDomainClaimed.Error())
		} else {
			mapStoreErr(w, err)
		}
		return false
	}
	return true
}

// claimableHosts filters fqdn hosts to those the claims table can hold.
// Hosts NormalizeDomainHost rejects (single-label names, underscores, ...)
// stay covered by assertDomainAvailable only; claiming them would 409
// previously-valid resources.
func claimableHosts(fqdn string) []string {
	var out []string
	for _, h := range hostsFromFQDN(fqdn) {
		if store.NormalizeDomainHost(h) != "" {
			out = append(out, h)
		}
	}
	return out
}

// claimDomainsErr atomically claims fqdn's hosts for a resource, replacing
// its previous claims. ErrConflict means another resource won the host.
// Service claims subsume the service's service_domain claims (the aggregate
// FQDN is what Traefik serves), so stale child claims — e.g. from the
// migration backfill — are dropped first instead of conflicting with the
// service itself.
func (a *API) claimDomainsErr(ctx context.Context, teamID uuid.UUID, kind string, id uuid.UUID, fqdn string) error {
	// Panel host reservation lives here too, not only in
	// assertDomainAvailable: preview FQDNs (template-generated) and
	// other non-handler paths claim through this function and must
	// not route the panel hostname to a tenant container.
	var panelHosts []string
	if a.Cfg != nil {
		panelHosts = append(panelHosts, hostsFromFQDN(a.Cfg.PublicURL)...)
		if ip := strings.TrimSpace(a.Cfg.PublicIP); ip != "" {
			panelHosts = append(panelHosts, strings.ToLower(ip))
		}
	}
	if a.Store != nil {
		if st, err := a.Store.GetInstanceSettings(ctx); err == nil && st != nil {
			panelHosts = append(panelHosts, hostsFromFQDN(st.PublicURL)...)
			if ip := strings.TrimSpace(st.PublicIPv4); ip != "" {
				panelHosts = append(panelHosts, strings.ToLower(ip))
			}
		}
	}
	for _, have := range panelHosts {
		for _, w := range hostsFromFQDN(fqdn) {
			if hostsConflict(w, have) {
				return store.ErrConflict
			}
		}
	}
	if kind == "service" {
		if _, err := a.Store.Pool.Exec(ctx, `
			DELETE FROM domain_claims
			WHERE resource_type = 'service_domain'
			  AND resource_id IN (SELECT id FROM service_domains WHERE service_id = $1)`, id); err != nil {
			return err
		}
	}
	return a.Store.ClaimDomains(ctx, teamID, kind, id, claimableHosts(fqdn))
}

// claimDomains is claimDomainsErr with HTTP error mapping: 409 on conflict.
func (a *API) claimDomains(w http.ResponseWriter, r *http.Request, teamID uuid.UUID, kind string, id uuid.UUID, fqdn string) bool {
	if err := a.claimDomainsErr(r.Context(), teamID, kind, id, fqdn); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeError(w, http.StatusConflict, errDomainClaimed.Error())
		} else {
			mapStoreErr(w, err)
		}
		return false
	}
	return true
}

// releaseDomainClaims drops a deleted resource's claims, including child
// claims (a service's service_domains, an application's previews).
// Best-effort: the resource is already tombstoned/gone, and a leftover row
// only blocks reuse of that host until cleaned up.
func (a *API) releaseDomainClaims(ctx context.Context, kind string, id uuid.UUID) {
	_ = a.Store.ReleaseDomainClaims(ctx, kind, id)
	switch kind {
	case "service":
		_, _ = a.Store.Pool.Exec(ctx, `
			DELETE FROM domain_claims
			WHERE resource_type = 'service_domain'
			  AND resource_id IN (SELECT id FROM service_domains WHERE service_id = $1)`, id)
	case "application":
		_, _ = a.Store.Pool.Exec(ctx, `
			DELETE FROM domain_claims
			WHERE resource_type = 'preview'
			  AND resource_id IN (SELECT id FROM application_previews WHERE application_id = $1)`, id)
	}
}
