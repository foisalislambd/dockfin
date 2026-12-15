package deploy

import (
	"strings"
	"testing"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

func TestBuilderNamePerAppAndPreview(t *testing.T) {
	team := uuid.New()
	app := &store.Application{ID: uuid.New()}
	prod := builderNameFor(Request{TeamID: team, App: app})
	again := builderNameFor(Request{TeamID: team, App: app})
	if prod != again {
		t.Fatalf("builder name not stable: %q vs %q", prod, again)
	}
	otherApp := builderNameFor(Request{TeamID: team, App: &store.Application{ID: uuid.New()}})
	if otherApp == prod {
		t.Fatal("different apps share a builder (cache poisoning across tenants)")
	}
	otherTeam := builderNameFor(Request{TeamID: uuid.New(), App: app})
	if otherTeam == prod {
		t.Fatal("different teams share a builder")
	}
	preview := builderNameFor(Request{TeamID: team, App: app, PullRequestID: 7})
	if preview == prod {
		t.Fatal("PR preview shares the production builder/cache")
	}
	if !strings.HasPrefix(prod, "dockfin-bk-") {
		t.Fatalf("unexpected builder name %q", prod)
	}
}

func TestRailpackInstallScriptPinnedAndVerified(t *testing.T) {
	s := railpackInstallScript()
	for _, want := range []string{
		railpackVersion,
		railpackChecksums["x86_64"],
		railpackChecksums["aarch64"],
		"sha256sum -c",
		"--proto '=https'",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("install script missing %q", want)
		}
	}
	for _, banned := range []string{"railpack.com/install.sh", "| bash -", "latest"} {
		if strings.Contains(s, banned) {
			t.Errorf("install script must not contain %q", banned)
		}
	}
}

func TestBuildkitImagePinnedByDigest(t *testing.T) {
	if !strings.Contains(buildkitImage, "@sha256:") || strings.HasSuffix(buildkitImage, ":latest") {
		t.Fatalf("buildkit image not digest-pinned: %q", buildkitImage)
	}
}

func TestDockerBuildPrefix(t *testing.T) {
	if got := strings.Join(dockerBuildPrefix(""), " "); got != "docker build" {
		t.Fatalf("fallback prefix = %q", got)
	}
	got := strings.Join(dockerBuildPrefix("dockfin-bk-x"), " ")
	if got != "docker buildx build --builder dockfin-bk-x --load --provenance=false" {
		t.Fatalf("builder prefix = %q", got)
	}
}
