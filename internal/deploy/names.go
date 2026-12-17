package deploy

import (
	"fmt"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

// ApplicationContainerNames returns every container name a production
// deploy of this app may have created: the uuid name, the custom
// consistent name (when enabled), and the cutover candidate. Delete
// cleanup removes all of them; removing only the uuid name orphaned
// custom-named containers.
func ApplicationContainerNames(app *store.Application) []string {
	if app == nil {
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	for _, name := range []string{
		containerName(app),
		containerNameFor(Request{App: app}),
		containerNameFor(Request{App: app}) + "-new",
		containerName(app) + "-new",
	} {
		if name == "" || name == "-new" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

// ComposeProjectName is the docker compose project for an application
// (or its PR preview) deploy.
func ComposeProjectName(appID uuid.UUID, prID int) string {
	if prID > 0 {
		return fmt.Sprintf("dockfin-%s-pr-%d", appID.String()[:8], prID)
	}
	return "dockfin-" + appID.String()[:8]
}

// BuilderName is the per-application BuildKit builder identity, exported
// so delete cleanup can remove the builder and its cache.
func BuilderName(teamID, appID uuid.UUID, prID int) string {
	return builderNameFor(Request{
		TeamID:        teamID,
		App:           &store.Application{ID: appID},
		PullRequestID: prID,
	})
}
