package services

import (
	"sort"
	"strings"

	"github.com/dockfin/dockfin/internal/proxy"
	"github.com/dockfin/dockfin/internal/store"
)

// PublishedServiceDomains is the host list the proxy should serve.
// Custom domains replace magic domains on the same unit's router, because
// a mixed list disables Let's Encrypt; a magic host on a different unit
// still publishes (per-unit routers keep the classes apart). Order is
// oldest first so the first saved domain stays the primary host.
func PublishedServiceDomains(domains []store.ServiceDomain) []store.ServiceDomain {
	customUnits := map[string]bool{}
	for _, d := range domains {
		if strings.TrimSpace(d.Host) != "" && !proxy.IsMagicDomainHost(d.Host) {
			customUnits[strings.TrimSpace(d.UnitName)] = true
		}
	}
	var chosen []store.ServiceDomain
	for _, d := range domains {
		if strings.TrimSpace(d.Host) == "" {
			continue
		}
		if proxy.IsMagicDomainHost(d.Host) && customUnits[strings.TrimSpace(d.UnitName)] {
			continue
		}
		chosen = append(chosen, d)
	}
	sort.SliceStable(chosen, func(i, j int) bool {
		return chosen[i].CreatedAt.Before(chosen[j].CreatedAt)
	})
	return chosen
}
