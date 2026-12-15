package httpapi

import (
	"testing"

	"github.com/google/uuid"
)

func TestEnvironmentNetworkNameHelper(t *testing.T) {
	if got := environmentNetworkName(uuid.Nil); got != "" {
		t.Fatalf("nil environment id must not invent a network: %q", got)
	}
	id := uuid.MustParse("11111111-2222-3333-4444-555555555555")
	if got, want := environmentNetworkName(id), "dockfin-env-11111111-2222-3333-4444-555555555555"; got != want {
		t.Fatalf("env network: %q want %q", got, want)
	}
}
