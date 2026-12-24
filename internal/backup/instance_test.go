package backup

import (
	"strings"
	"testing"
)

func TestParseDatabaseURL(t *testing.T) {
	u, p, d, err := ParseDatabaseURL("postgres://dockfin:secret@127.0.0.1:5432/dockfin?sslmode=disable")
	if err != nil || u != "dockfin" || p != "secret" || d != "dockfin" {
		t.Fatalf("got %q %q %q %v", u, p, d, err)
	}
}

func TestInstanceDumpFilenameUnique(t *testing.T) {
	a := InstanceDumpFilename()
	b := InstanceDumpFilename()
	if a == b {
		t.Fatalf("expected unique filenames, got %q", a)
	}
	if !strings.HasPrefix(a, "pg-dump-dockfin-") || !strings.HasSuffix(a, ".sql") {
		t.Fatalf("unexpected format: %q", a)
	}
}

func TestPgIdentQuotes(t *testing.T) {
	if pgIdent(`dockfin`) != `"dockfin"` {
		t.Fatal(pgIdent("dockfin"))
	}
	if pgIdent(`a"b`) != `"a""b"` {
		t.Fatal(pgIdent(`a"b`))
	}
}

func TestDetectAndDump(t *testing.T) {
	c, err := DetectPostgresContainer("")
	if err != nil {
		t.Skip("no postgres container:", err)
	}
	dir := t.TempDir()
	fn := InstanceDumpFilename()
	path, size, err := DumpInstanceLocal(dir, c, "dockfin", "dockfin", "dockfin", fn)
	if err != nil {
		t.Fatal(err)
	}
	if size <= 0 {
		t.Fatalf("expected size > 0, path=%s", path)
	}
	t.Log("ok", path, size)
}

func TestDetectPostgresContainerPrefersRunning(t *testing.T) {
	running, err := DetectPostgresContainer("")
	if err != nil {
		t.Skip(err)
	}
	// A configured-but-not-running container must fail closed, never
	// fall through to some other (possibly tenant) postgres container.
	if _, err := DetectPostgresContainer("definitely-not-a-real-container-xyz"); err == nil {
		t.Fatal("expected error for non-running configured container")
	}
	out, err := DetectPostgresContainer(running)
	if err != nil || out != running {
		t.Fatalf("preferred running container: got=%q running=%q err=%v", out, running, err)
	}
}
