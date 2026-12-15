package httpapi

import (
	"net/http"

	"github.com/google/uuid"
)

// isInstanceAdmin reports whether the caller administers the instance itself,
// as opposed to one team. Instance-wide state (instance settings, OAuth
// providers, instance backup, passkey/image-scan policy) must not be
// reachable merely by being owner of some team: every account owns a personal
// team, so a team-admin check would let any invited member reconfigure the
// whole instance from their own team context.
//
// The authoritative source is users.is_instance_admin (migration 00047):
// backfilled to the oldest team's owner, set for the first registered user,
// and managed via store.SetInstanceAdmin. Any lookup error fails closed.
//
// Migration safety: if NO user carries the flag (e.g. the backfill found no
// owner because the oldest team's owner had been deleted before upgrade),
// fall back to the pre-00047 heuristic — owner/admin of the oldest team —
// so the operator is not locked out of their own instance. The fallback is
// only consulted while zero instance admins exist; as soon as one user is
// flagged it can never grant access again.
func (a *API) isInstanceAdmin(r *http.Request) bool {
	user := currentUser(r)
	if user == nil || user.ID == uuid.Nil || a.Store == nil || a.Store.Pool == nil {
		return false
	}
	ok, err := a.Store.IsInstanceAdmin(r.Context(), user.ID)
	if err != nil {
		return false // fail closed
	}
	if ok {
		return true
	}
	var admins int
	if err := a.Store.Pool.QueryRow(r.Context(),
		`SELECT count(*) FROM users WHERE is_instance_admin`).Scan(&admins); err != nil || admins > 0 {
		return false
	}
	// Zero flagged admins: legacy heuristic, see comment above.
	var legacy bool
	err = a.Store.Pool.QueryRow(r.Context(), `
		SELECT EXISTS (
			SELECT 1 FROM team_members tm
			WHERE tm.user_id = $1
			  AND tm.role IN ('owner', 'admin')
			  AND tm.team_id = (SELECT id FROM teams ORDER BY created_at ASC, id ASC LIMIT 1)
		)`, user.ID).Scan(&legacy)
	return err == nil && legacy
}

func (a *API) requireInstanceAdmin(w http.ResponseWriter, r *http.Request) bool {
	if a.isInstanceAdmin(r) {
		return true
	}
	writeError(w, http.StatusForbidden, "instance admin or owner role required")
	return false
}
