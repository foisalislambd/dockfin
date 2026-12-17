package deploy

import (
	"strings"
	"testing"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

func TestApplicationContainerNamesIncludesCustomAndCandidate(t *testing.T) {
	app := &store.Application{
		ID:                               uuid.New(),
		IsConsistentContainerNameEnabled: true,
		CustomInternalName:               "my-web",
	}
	names := ApplicationContainerNames(app)
	joined := strings.Join(names, ",")
	for _, want := range []string{"dockfin-" + app.ID.String(), "dockfin-my-web", "dockfin-my-web-new"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("names %v missing %s", names, want)
		}
	}
	if got := ComposeProjectName(app.ID, 0); got != "dockfin-"+app.ID.String()[:8] {
		t.Fatalf("project %q", got)
	}
	if got := ComposeProjectName(app.ID, 7); got != "dockfin-"+app.ID.String()[:8]+"-pr-7" {
		t.Fatalf("preview project %q", got)
	}
	teamA, teamB := uuid.New(), uuid.New()
	if BuilderName(teamA, app.ID, 0) == BuilderName(teamB, app.ID, 0) {
		t.Fatal("builder name must be team-scoped")
	}
}
