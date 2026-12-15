package envvars_test

import (
	"testing"

	"github.com/dockfin/dockfin/internal/envvars"
)

func TestResolveSpacesDottedAndNoChaining(t *testing.T) {
	scopes := map[string]map[string]string{
		"team":    {"DB.USER": "app", "CHAIN": "{{project.SECRET}}"},
		"project": {"SECRET": "s3cret"},
	}
	if got := envvars.Resolve("{{ team.DB.USER }}", scopes); got != "app" {
		t.Fatalf("spaces/dotted key: %q", got)
	}
	// Single pass: a shared value containing a placeholder is not expanded.
	if got := envvars.Resolve("{{team.CHAIN}}", scopes); got != "{{project.SECRET}}" {
		t.Fatalf("chained resolve must not expand: %q", got)
	}
}
