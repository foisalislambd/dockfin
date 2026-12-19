package httpapi

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/testkit"
)

func TestComposeProjectVolumePruneArgs(t *testing.T) {
	args := composeProjectVolumePruneArgs("dockfin-svc-abcd1234")
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "volume prune") || !strings.Contains(joined, "--all") {
		t.Fatalf("named compose volumes need prune --all: %v", args)
	}
	if !strings.Contains(joined, "label=com.docker.compose.project=dockfin-svc-abcd1234") {
		t.Fatalf("must filter by compose project: %v", args)
	}
	if strings.Contains(joined, "dockfin-svc-other") {
		t.Fatal("must not mention another project")
	}
}

// A deployed app whose server record is gone must NOT be silently
// DB-deleted (containers would orphan while Dockfin claims deleted):
// cleanup errors, the tombstone stays for retry/forget. A never-deployed
// app with no server deletes cleanly.
func TestCleanupApplicationNoServerGuard(t *testing.T) {
	st := testkit.OpenStore(t)
	ctx := context.Background()
	_, team, err := st.CreateUserWithPersonalTeam(ctx, "del-guard@example.com", "Tester", "hash")
	if err != nil {
		t.Fatal(err)
	}
	proj, env, err := st.CreateProject(ctx, team.ID, "p", "desc")
	if err != nil {
		t.Fatal(err)
	}
	_ = proj
	api := &API{Store: st}

	deployed, err := st.CreateApplication(ctx, &store.Application{
		TeamID: team.ID, EnvironmentID: env.ID, Name: "was-live", BuildPack: "dockercompose",
	})
	if err != nil {
		t.Fatal(err)
	}
	err = api.cleanupApplication(ctx, team.ID, deployed.ID, store.DeletionPayload{
		ResourceType: "application", ResourceID: deployed.ID.String(), WasDeployed: true,
	})
	if !errors.Is(err, errNoServerRecorded) {
		t.Fatalf("err = %v, want errNoServerRecorded", err)
	}
	if _, err := st.GetApplicationAny(ctx, team.ID, deployed.ID); err != nil {
		t.Fatalf("row must remain for retry/forget: %v", err)
	}

	fresh, err := st.CreateApplication(ctx, &store.Application{
		TeamID: team.ID, EnvironmentID: env.ID, Name: "never-live", BuildPack: "dockerfile",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := api.cleanupApplication(ctx, team.ID, fresh.ID, store.DeletionPayload{
		ResourceType: "application", ResourceID: fresh.ID.String(), WasDeployed: false,
	}); err != nil {
		t.Fatalf("never-deployed cleanup: %v", err)
	}
	if _, err := st.GetApplicationAny(ctx, team.ID, fresh.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("fresh row should be gone, err=%v", err)
	}
}
