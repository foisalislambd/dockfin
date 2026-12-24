package sshx

import "testing"

func TestReservedNetworkName(t *testing.T) {
	for _, n := range []string{"host", "bridge", "none", "ingress", "docker_gwbridge", "dockfin-build-net", "HOST"} {
		if !ReservedNetworkName(n) {
			t.Errorf("%q must be reserved", n)
		}
		if err := EnsureNetwork(nil, n); err == nil {
			t.Errorf("EnsureNetwork(%q) must refuse before dialing", n)
		}
	}
	for _, n := range []string{"dockfin", "dockfin-env-123e4567-e89b-12d3-a456-426614174000", "my-net"} {
		if ReservedNetworkName(n) {
			t.Errorf("%q must not be reserved", n)
		}
	}
}
