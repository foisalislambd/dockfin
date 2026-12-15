package services

import (
	"testing"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

func TestServiceEnvironmentNetwork(t *testing.T) {
	if got := serviceEnvironmentNetwork(nil); got != "" {
		t.Fatalf("nil service: %q", got)
	}
	if got := serviceEnvironmentNetwork(&store.Service{}); got != "" {
		t.Fatalf("nil environment id must not invent a network: %q", got)
	}
	svc := &store.Service{EnvironmentID: uuid.MustParse("11111111-2222-3333-4444-555555555555")}
	if got, want := serviceEnvironmentNetwork(svc), "dockfin-env-11111111-2222-3333-4444-555555555555"; got != want {
		t.Fatalf("env network: %q want %q", got, want)
	}
}

func TestComposeNeedsEnvNetworkReprepare(t *testing.T) {
	envNet := "dockfin-env-11111111-2222-3333-4444-555555555555"
	cases := []struct {
		name    string
		compose string
		envNet  string
		want    bool
	}{
		{"stored pre-isolation compose", "services:\n  web:\n    networks: [dockfin]\n", envNet, true},
		{"stored compose already isolated", "networks:\n  " + envNet + ":\n    external: true\n", envNet, false},
		{"empty compose handled elsewhere", "", envNet, false},
		{"no env network", "services: {}\n", "", false},
	}
	for _, tc := range cases {
		if got := composeNeedsEnvNetworkReprepare(tc.compose, tc.envNet); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}
