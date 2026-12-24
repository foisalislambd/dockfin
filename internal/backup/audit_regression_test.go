package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestRestoreCommandsPropagateFailure(t *testing.T) {
	redis := restoreRedisCmd("dockfin-db-1", "/data/dockfin/backups/x.rdb", "/data/dump.rdb")
	if !strings.Contains(redis, "rc=$?") || !strings.Contains(redis, "exit $rc") {
		t.Fatalf("redis restore masks copy failure: %s", redis)
	}
	cmd, err := restoreContainerDirCmd("dockfin-db-1", "/data/dockfin/backups/x.tar.gz", "/data")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"rc=$?", "exit $rc", "tar tzf", ".[!.]*"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("restore cmd missing %q: %s", want, cmd)
		}
	}
	// Archive must be listed/validated before the data dir is wiped.
	if strings.Index(cmd, "tar tzf") > strings.Index(cmd, "rm -rf") {
		t.Fatalf("archive validated after rm: %s", cmd)
	}
	if _, err := restoreContainerDirCmd("c", "/etc/x.tar.gz", "/data"); err == nil {
		t.Fatal("restore accepted dump outside backup dir")
	}
	if _, err := dumpContainerDirCmd("c", "/data", "/etc:/evil/x.tar.gz"); err == nil {
		t.Fatal("dump accepted colon mount injection path")
	}
}

func TestRestorePostgresFailsOnSQLError(t *testing.T) {
	if cmd := restorePostgresCmd("c", "p", "/data/dockfin/backups/x.sql"); !strings.Contains(cmd, "ON_ERROR_STOP=1") {
		t.Fatalf("psql restore without ON_ERROR_STOP: %s", cmd)
	}
	if cmd := restorePostgresCmd("c", "p", "/data/dockfin/backups/x.dump"); !strings.Contains(cmd, "--exit-on-error") {
		t.Fatalf("pg_restore without --exit-on-error: %s", cmd)
	}
}

func TestDumpCommandsPrivatePerms(t *testing.T) {
	for name, cmd := range map[string]string{
		"postgres": dumpPostgresCmd("c", "p", "/data/dockfin/backups/x.dump"),
		"mysql":    dumpMySQLCmd("c", "p", "/data/dockfin/backups/x.sql"),
		"redis":    dumpRedisCmd("c", "p", "/data/dockfin/backups/x.rdb"),
	} {
		if !strings.HasPrefix(cmd, "umask 077") {
			t.Fatalf("%s dump may be world-readable: %s", name, cmd)
		}
	}
	if cmd := dumpMySQLCmd("c", "p", "/data/dockfin/backups/x.sql"); !strings.Contains(cmd, "test -s") {
		t.Fatalf("mysql dump accepts empty output: %s", cmd)
	}
}

func TestArchivePathsRejectTraversal(t *testing.T) {
	for _, got := range []string{
		AppVolumeArchivePath("../other", "a.tar.gz"),
		AppVolumeArchivePath("app1", "../../etc/passwd"),
		ServiceVolumeArchivePath("../other", "a.tar.gz"),
		ServiceVolumeArchivePath("svc1", "a/b.tar.gz"),
	} {
		if strings.Contains(got, "..") || !strings.HasSuffix(got, "/invalid") {
			t.Fatalf("traversal path built: %s", got)
		}
	}
}

func TestRetentionRejectsCollidingPrefix(t *testing.T) {
	client := &ssh.Client{}
	if err := EnforceRemoteRetention(client, "postgresql", "a/b", 3); err == nil {
		t.Fatal("retention accepted id that strips to another resource prefix")
	}
	if err := EnforceAppBackupRetention(client, "../other", 3); err == nil {
		t.Fatal("app retention accepted traversal id")
	}
	if err := EnforceServiceBackupRetention(client, "../other", 3); err == nil {
		t.Fatal("service retention accepted traversal id")
	}
}

func TestS3UploadCmdValidation(t *testing.T) {
	creds := S3Creds{Endpoint: "https://s3.example.com", Bucket: "backups", AccessKey: "ak", SecretKey: "sk"}
	if _, err := s3UploadCmd("/data/dockfin/backups/db/x.dump", "backups/db/x.dump", creds); err != nil {
		t.Fatal(err)
	}
	bad := []struct {
		remote, key string
		creds       S3Creds
	}{
		{"/data/dockfin/backups/../../etc/passwd", "k", creds},
		{"/etc/passwd", "k", creds},
		{"/data/dockfin/backups/x.dump", "../other-team/x.dump", creds},
		{"/data/dockfin/backups/x.dump", "", creds},
		{"/data/dockfin/backups/x.dump", "k", S3Creds{Endpoint: "https://s3.example.com", Bucket: "other/bucket", AccessKey: "ak", SecretKey: "sk"}},
		{"/data/dockfin/backups/x.dump", "k", S3Creds{Endpoint: "https://evil.example.com@s3.example.com", Bucket: "b", AccessKey: "ak", SecretKey: "sk"}},
	}
	for i, tc := range bad {
		if _, err := s3UploadCmd(tc.remote, tc.key, tc.creds); err == nil {
			t.Fatalf("case %d accepted", i)
		}
	}
	// Uppercase scheme must not produce https://HTTPS://…
	upper := creds
	upper.Endpoint = "HTTPS://s3.example.com/"
	cmd, err := s3UploadCmd("/data/dockfin/backups/x.dump", "k", upper)
	if err != nil || strings.Contains(cmd, "HTTPS://") {
		t.Fatalf("uppercase endpoint: %v %s", err, cmd)
	}
}

func TestTarBuildersRejectEscape(t *testing.T) {
	if _, err := tarNamedDockerVolumeCmd("/etc", "/data/dockfin/backups/x.tar.gz"); err == nil {
		t.Fatal("volume name /etc accepted as host bind mount")
	}
	if _, err := tarNamedDockerVolumeCmd("vol:ro", "/data/dockfin/backups/x.tar.gz"); err == nil {
		t.Fatal("volume name with colon accepted")
	}
	if err := TarHostPaths(nil, "/data/dockfin/backups/x.tar.gz", []string{"/data/dockfin/applications/a/volumes/../../b"}); err == nil {
		t.Fatal("tar source with .. accepted")
	}
	if err := TarHostPaths(nil, "/etc/cron.d/x.tar.gz", []string{"/data/dockfin/applications/a"}); err == nil {
		t.Fatal("tar output outside backup dir accepted")
	}
	if err := UntarHostPaths(nil, "/etc/passwd.tar.gz"); err == nil {
		t.Fatal("untar archive outside backup dir accepted")
	}
	if cmd := untarHostPathsCmd("/data/dockfin/backups/x.tar.gz"); !strings.Contains(cmd, "tar tzf") {
		t.Fatalf("untar does not validate entries: %s", cmd)
	}
	if _, err := ListDockerImages(nil, "-q"); err == nil {
		t.Fatal("image prefix flag injection accepted")
	}
}

func TestDumpInstanceLocalRejectsTraversalFilename(t *testing.T) {
	for _, name := range []string{"../../etc/pg-dump-dockfin-x.sql", "pg-dump-dockfin-x.sql/../../y", "other.sql"} {
		if _, _, err := DumpInstanceLocal(t.TempDir(), "postgres", "u", "p", "db", name); err == nil {
			t.Fatalf("accepted filename %q", name)
		}
	}
}

func TestParseDatabaseURLDbSegment(t *testing.T) {
	u, _, d, err := ParseDatabaseURL("postgres://:pw@localhost/mydb/extra")
	if err != nil || u != "dockfin" || d != "mydb" {
		t.Fatalf("%q %q %v", u, d, err)
	}
}

func TestLocalRetentionTieBreakAndSuffix(t *testing.T) {
	dir := t.TempDir()
	dumpDir := InstanceDumpDir(dir)
	if err := os.MkdirAll(dumpDir, 0o750); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, name := range []string{
		"pg-dump-dockfin-20260101-000000-1.sql",
		"pg-dump-dockfin-20260101-000000-2.sql",
		"pg-dump-dockfin-notes.txt",
	} {
		path := filepath.Join(dumpDir, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := EnforceLocalRetention(dir, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dumpDir, "pg-dump-dockfin-20260101-000000-2.sql")); err != nil {
		t.Fatal("newest (name tie-break) dump deleted")
	}
	if _, err := os.Stat(filepath.Join(dumpDir, "pg-dump-dockfin-20260101-000000-1.sql")); err == nil {
		t.Fatal("older dump kept")
	}
	if _, err := os.Stat(filepath.Join(dumpDir, "pg-dump-dockfin-notes.txt")); err != nil {
		t.Fatal("non-dump file deleted by retention")
	}
}

func TestDefaultFilenamesSafeAndUnique(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		name := DefaultFilename("postgresql", "abc")
		if !SafeFilename(name) {
			t.Fatalf("unsafe filename %q", name)
		}
		seen[name] = true
	}
	if len(seen) < 2 {
		t.Fatal("same-second backup filenames collide")
	}
	if !SafeFilename(DefaultAppBackupFilename("abcdefgh")) || !SafeFilename(DefaultServiceBackupFilename("abcdefgh")) {
		t.Fatal("app/service filename unsafe")
	}
}

func TestRestoreCommandsRejectLinkEntries(t *testing.T) {
	// Symlink/hardlink/device/fifo entries must be rejected before
	// extraction: name checks alone allow a -> /etc then a/passwd.
	for name, cmd := range map[string]string{
		"host": untarHostPathsCmd("/data/dockfin/backups/x.tar.gz"),
	} {
		if !strings.Contains(cmd, "tar tzvf") || !strings.Contains(cmd, "'^[lhcbp]'") {
			t.Fatalf("%s untar does not reject link entries: %s", name, cmd)
		}
	}
	cmd, err := restoreContainerDirCmd("dockfin-db-1", "/data/dockfin/backups/x.tar.gz", "/data")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cmd, "tar tzvf") || !strings.Contains(cmd, "'^[lhcbp]'") {
		t.Fatalf("container-dir restore does not reject link entries: %s", cmd)
	}
}

func TestRedisDumpWaitsForBgsave(t *testing.T) {
	cmd := dumpRedisCmd("c", "p", "/data/dockfin/backups/x.rdb")
	for _, want := range []string{"BGSAVE", "rdb_bgsave_in_progress:0", "rdb_last_bgsave_status:ok"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("redis dump missing %q: %s", want, cmd)
		}
	}
	if strings.Contains(cmd, "sleep 1;") && !strings.Contains(cmd, "INFO persistence") {
		t.Fatalf("redis dump still sleeps instead of polling: %s", cmd)
	}
}
