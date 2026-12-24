package backup

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// Screenshot High 2: the production panel has no docker.sock, so
// docker-exec detection always failed and instance backup could not be
// configured. A non-local DB host that answers must resolve to TCP.
func TestResolveInstanceTargetTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skipf("loopback alias unavailable: %v", err)
	}
	defer ln.Close()
	// Fake pg_dump so LookPath succeeds without postgresql-client here.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pg_dump"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	// 127.0.0.2 is non-local per the resolver but still loopback-routable.
	target, err := ResolveInstanceTarget("postgres://dockfin:pw@127.0.0.2:"+port+"/dockfin", "")
	if err != nil {
		t.Fatal(err)
	}
	if !target.TCP || target.Host != "127.0.0.2" || target.Port != port || target.Label != "127.0.0.2" {
		t.Fatalf("target = %+v", target)
	}
}

func TestParseDatabaseTarget(t *testing.T) {
	host, port := ParseDatabaseTarget("postgres://dockfin:pw@postgres:5433/dockfin")
	if host != "postgres" || port != "5433" {
		t.Fatalf("host=%q port=%q", host, port)
	}
	host, port = ParseDatabaseTarget("postgres://dockfin:pw@postgres/dockfin")
	if host != "postgres" || port != "5432" {
		t.Fatalf("host=%q port=%q", host, port)
	}
}
