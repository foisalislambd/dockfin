package storetests

import (
	"testing"

	"github.com/dockfin/dockfin/internal/store"
)

// Preview production-network access defaults off, round-trips through the
// store (dedicated setter + advanced settings), and preview env vars
// override production for previews while public/fork previews see only
// preview vars (never production secrets).
func TestPreviewProdNetworkToggleAndEnvOverrides(t *testing.T) {
	w := newWorld(t, "preview-net@example.com", "preview-net")
	ctx := t.Context()
	st := w.st
	app := w.app(t, "web", "dockerfile")

	fresh, err := st.GetApplication(ctx, w.team.ID, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.PreviewCanAccessProductionNetwork {
		t.Fatal("preview production network access must default off")
	}
	if err := st.SetApplicationPreviewProdNetworkAccess(ctx, w.team.ID, app.ID, true); err != nil {
		t.Fatal(err)
	}
	fresh, err = st.GetApplication(ctx, w.team.ID, app.ID)
	if err != nil || !fresh.PreviewCanAccessProductionNetwork {
		t.Fatalf("toggle on not persisted: %+v %v", fresh, err)
	}
	// Advanced-settings path (dashboard PATCH) preserves/updates it too.
	if err := st.SetApplicationAdvancedSettings(ctx, w.team.ID, app.ID, store.ApplicationAdvancedSettings{
		CustomDockerRestartPolicy: "unless-stopped", DockerImagesToKeep: 2, LogsLineLimit: 100,
		PreviewCanAccessProductionNetwork: false,
	}); err != nil {
		t.Fatal(err)
	}
	fresh, err = st.GetApplication(ctx, w.team.ID, app.ID)
	if err != nil || fresh.PreviewCanAccessProductionNetwork {
		t.Fatalf("toggle off via advanced settings not persisted: %+v %v", fresh, err)
	}

	// Preview env override: preview DATABASE_URL (test DB) wins for
	// previews; production keeps its own; fork/public previews get only
	// preview vars.
	for _, in := range []store.UpsertEnvVarInput{
		{Key: "DATABASE_URL", Value: "postgres://prod-db/app", Runtime: true},
		{Key: "PROD_SECRET", Value: "prod-only", Runtime: true},
		{Key: "DATABASE_URL", Value: "postgres://test-db/app", Runtime: true, IsPreview: true},
	} {
		if _, err := st.UpsertEnvVar(ctx, w.team.ID, "application", app.ID, in); err != nil {
			t.Fatal(err)
		}
	}
	envID := w.env.ID
	prod, err := st.ResolvedEnvMap(ctx, w.team.ID, "application", app.ID, nil, &envID, nil)
	if err != nil || prod["DATABASE_URL"] != "postgres://prod-db/app" {
		t.Fatalf("prod env %#v %v", prod, err)
	}
	preview, err := st.ResolvedEnvMapPreview(ctx, w.team.ID, "application", app.ID, nil, &envID, nil)
	if err != nil || preview["DATABASE_URL"] != "postgres://test-db/app" {
		t.Fatalf("preview env must override with test DB: %#v %v", preview, err)
	}
	fork, err := st.ResolvedEnvMapPreviewOnly(ctx, w.team.ID, "application", app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fork["DATABASE_URL"] != "postgres://test-db/app" {
		t.Fatalf("fork preview env %#v", fork)
	}
	if _, leaked := fork["PROD_SECRET"]; leaked {
		t.Fatalf("fork preview must never see production secrets: %#v", fork)
	}
}
