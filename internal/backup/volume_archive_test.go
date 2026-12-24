package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
)

// Migration shapes a user brings from Coolify/another host: an app tier
// plus Postgres, with data in named volumes (uploads/models/pgdata)
// and a Postgres dump to import. Mock fixtures only — no real secrets.
var migrationShapes = []struct {
	name    string
	compose string
	volumes []string // compose volume keys
}{
	{
		name: "backend+ocr+postgres",
		compose: `
services:
  backend:
    image: example/backend:latest
    volumes:
      - uploads:/app/uploads
  ocr-worker:
    image: example/ocr:latest
    volumes:
      - ocr-models:/models
      - uploads:/app/uploads:ro
  postgres:
    image: postgres:16
    environment:
      POSTGRES_PASSWORD: mock-only
    volumes:
      - pgdata:/var/lib/postgresql/data
volumes:
  uploads:
  ocr-models:
  pgdata:
`,
		volumes: []string{"uploads", "ocr-models", "pgdata"},
	},
	{
		name: "frontend+backend+postgres",
		compose: `
services:
  frontend:
    image: example/frontend:latest
  backend:
    image: example/backend:latest
    volumes:
      - uploads:/app/uploads
  postgres:
    image: postgres:16
    volumes:
      - pgdata:/var/lib/postgresql/data
volumes:
  uploads:
  pgdata:
`,
		volumes: []string{"uploads", "pgdata"},
	},
	{
		name: "web+api+postgres",
		compose: `
services:
  web:
    image: example/web:latest
    volumes:
      - type: volume
        source: web-cache
        target: /cache
  api:
    image: example/api:latest
    volumes:
      - uploads:/data/uploads
  postgres:
    image: postgres:16
    volumes:
      - pgdata:/var/lib/postgresql/data
volumes:
  web-cache:
  uploads:
  pgdata:
    name: shared-pgdata
`,
		volumes: []string{"web-cache", "uploads", "pgdata"},
	},
}

func TestMigrationShapeVolumeCandidates(t *testing.T) {
	for _, shape := range migrationShapes {
		t.Run(shape.name, func(t *testing.T) {
			project := "dockfin-svc-abcd1234"
			got := ComposeVolumeCandidates(project, shape.compose)
			for _, key := range shape.volumes {
				// Even explicit `name: shared-pgdata` in raw compose resolves
				// to the project volume PrepareCompose actually deploys.
				want := project + "_" + key
				found := false
				for _, g := range got {
					if g == want {
						found = true
					}
				}
				if !found {
					t.Fatalf("candidates %v missing %q", got, want)
				}
			}
		})
	}
}

type tarEntry struct {
	name string
	body string
	typ  byte
	link string
}

func makeTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
			if strings.HasSuffix(e.name, "/") {
				typ = tar.TypeDir
			}
		}
		hdr := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: typ, Linkname: e.link}
		if typ == tar.TypeDir {
			hdr.Mode = 0o755
			hdr.Size = 0
		}
		if typ == tar.TypeSymlink || typ == tar.TypeLink {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Size > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestValidateDockfinArchiveMigrationShape(t *testing.T) {
	svcID := "abcd1234-0000-4000-8000-000000000000"
	project := "dockfin-svc-abcd1234"
	entries := []tarEntry{
		{name: "dockfin-backup.json", body: `{"version":2}`},
		{name: "host/data/dockfin/services/" + svcID + "/docker-compose.yml", body: "services: {}"},
	}
	for _, vol := range []string{"uploads", "ocr-models", "pgdata"} {
		entries = append(entries, tarEntry{
			name: "volumes/" + project + "_" + vol + "/file.txt", body: "mock",
		})
	}
	info, err := ValidateVolumeArchive(bytes.NewReader(makeTarGz(t, entries)), ValidateOptions{
		AllowedHostPrefixes: []string{"/data/dockfin/services/" + svcID},
		Project:             project,
	})
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != ArchiveDockfin || len(info.Volumes) != 3 || len(info.HostPaths) != 1 {
		t.Fatalf("info=%+v", info)
	}
}

func TestValidatePlainUploadsArchive(t *testing.T) {
	// A bare uploads-volume tarball, as exported from another host.
	data := makeTarGz(t, []tarEntry{
		{name: "./", typ: tar.TypeDir},
		{name: "./photo-1.jpg", body: "mock-jpeg"},
		{name: "docs/report.pdf", body: "mock-pdf"},
	})
	info, err := ValidateVolumeArchive(bytes.NewReader(data), ValidateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != ArchivePlain {
		t.Fatalf("kind=%s", info.Kind)
	}
}

func TestValidateArchiveRejectsEscapes(t *testing.T) {
	svcID := "abcd1234-0000-4000-8000-000000000000"
	opts := ValidateOptions{
		AllowedHostPrefixes: []string{"/data/dockfin/services/" + svcID},
		AllowedVolumes:      []string{"dockfin-svc-abcd1234_uploads"},
		Project:             "dockfin-svc-abcd1234",
	}
	cases := map[string][]tarEntry{
		"traversal":        {{name: "../etc/passwd", body: "x"}},
		"absolute":         {{name: "/etc/passwd", body: "x"}},
		"nested traversal": {{name: "volumes/dockfin-svc-abcd1234_uploads/../../etc/passwd", body: "x"}},
		"symlink escape": {
			{name: "volumes/dockfin-svc-abcd1234_uploads/link", typ: tar.TypeSymlink, link: "/etc"},
			{name: "volumes/dockfin-svc-abcd1234_uploads/link/passwd", body: "x"},
		},
		"symlink dotdot":   {{name: "a/link", typ: tar.TypeSymlink, link: "../.."}},
		"hardlink":         {{name: "a", typ: tar.TypeLink, link: "/etc/passwd"}},
		"device":           {{name: "dev", typ: tar.TypeChar}},
		"fifo":             {{name: "pipe", typ: tar.TypeFifo}},
		"foreign volume":   {{name: "volumes/other-tenant_pgdata/x", body: "x"}},
		"foreign host":     {{name: "host/data/dockfin/services/other-id/docker-compose.yml", body: "x"}},
		"host outside":     {{name: "host/etc/passwd", body: "x"}},
		"legacy foreign":   {{name: "data/dockfin/applications/other-id/volumes/x", body: "x"}},
		"mixed layouts":    {{name: "dockfin-backup.json", body: "{}"}, {name: "random.txt", body: "x"}},
		"backslash escape": {{name: `..\etc\passwd`, body: "x"}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ValidateVolumeArchive(bytes.NewReader(makeTarGz(t, entries)), opts); err == nil {
				t.Fatalf("accepted %s", name)
			}
		})
	}
	// A relative in-tree symlink is fine (common in app volumes).
	ok := makeTarGz(t, []tarEntry{
		{name: "volumes/dockfin-svc-abcd1234_uploads/current", typ: tar.TypeSymlink, link: "releases/v1"},
		{name: "volumes/dockfin-svc-abcd1234_uploads/releases/v1/a.txt", body: "x"},
	})
	if _, err := ValidateVolumeArchive(bytes.NewReader(ok), opts); err != nil {
		t.Fatalf("in-tree symlink rejected: %v", err)
	}
}

func TestValidateLegacyArchive(t *testing.T) {
	svcID := "abcd1234-0000-4000-8000-000000000000"
	data := makeTarGz(t, []tarEntry{
		{name: "data/dockfin/services/" + svcID + "/docker-compose.yml", body: "x"},
	})
	info, err := ValidateVolumeArchive(bytes.NewReader(data), ValidateOptions{
		AllowedHostPrefixes: []string{"/data/dockfin/services/" + svcID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != ArchiveLegacy || len(info.HostPaths) != 1 {
		t.Fatalf("info=%+v", info)
	}
}

func TestCreateRestoreArchiveCmds(t *testing.T) {
	project := "dockfin-svc-abcd1234"
	vols := []string{project + "_uploads", project + "_pgdata"}
	cmd, err := createVolumeArchiveCmd(
		"/data/dockfin/backups/services/abcd1234/svc-1.tar.gz",
		[]string{"/data/dockfin/services/abcd1234-0000-4000-8000-000000000000"},
		vols, []byte(`{"version":2}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, vol := range vols {
		if !strings.Contains(cmd, "'"+vol+"':/data:ro") {
			t.Fatalf("create cmd missing helper mount for %s:\n%s", vol, cmd)
		}
	}
	if _, err := createVolumeArchiveCmd("/etc/x.tar.gz", nil, vols, nil); err == nil {
		t.Fatal("accepted archive outside backup dir")
	}
	if _, err := createVolumeArchiveCmd("/data/dockfin/backups/x.tar.gz", nil, []string{"/etc"}, nil); err == nil {
		t.Fatal("accepted host path as volume name")
	}
	if _, err := createVolumeArchiveCmd("/data/dockfin/backups/x.tar.gz",
		[]string{"/etc"}, nil, nil); err == nil {
		t.Fatal("accepted host path outside resource trees")
	}

	info := &ArchiveInfo{Kind: ArchiveDockfin, Volumes: vols,
		HostPaths: []string{"/data/dockfin/services/abcd1234-0000-4000-8000-000000000000"}}
	rcmd, err := restoreVolumeArchiveCmd("/data/dockfin/backups/services/abcd1234/svc-1.tar.gz", info,
		RestoreOptions{ValidateOptions: ValidateOptions{Project: project}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rcmd, "rm -rf /data/*") || !strings.Contains(rcmd, "docker volume create") {
		t.Fatalf("restore cmd missing clear/recreate:\n%s", rcmd)
	}
	// Plain archive without target must fail; with an allowed target it
	// restores into that volume only.
	plain := &ArchiveInfo{Kind: ArchivePlain}
	if _, err := restoreVolumeArchiveCmd("/data/dockfin/backups/x.tar.gz", plain,
		RestoreOptions{ValidateOptions: ValidateOptions{Project: project}}); err == nil {
		t.Fatal("plain archive without target accepted")
	}
	if _, err := restoreVolumeArchiveCmd("/data/dockfin/backups/x.tar.gz", plain,
		RestoreOptions{ValidateOptions: ValidateOptions{Project: project}, TargetVolume: "other_pgdata"}); err == nil {
		t.Fatal("plain archive into foreign volume accepted")
	}
}

func TestS3DownloadCmdValidation(t *testing.T) {
	creds := S3Creds{Endpoint: "https://s3.example.com", Bucket: "backups", AccessKey: "ak", SecretKey: "sk"}
	cmd, err := s3DownloadCmd("backups/services/id/svc-1.tar.gz",
		"/data/dockfin/backups/services/id/.s3-restore-x/svc-1.tar.gz", creds)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cmd, "cp dockfin/") || !strings.Contains(cmd, ".s3-dl-tmp") {
		t.Fatalf("cmd=%s", cmd)
	}
	for _, tc := range []struct{ key, path string }{
		{"../secret", "/data/dockfin/backups/x.tar.gz"},
		{"backups//x", "/data/dockfin/backups/x.tar.gz"},
		{"backups/x", "/etc/passwd"},
		{"backups/x", "/data/dockfin/backups/../etc/passwd"},
	} {
		if _, err := s3DownloadCmd(tc.key, tc.path, creds); err == nil {
			t.Fatalf("accepted key=%q path=%q", tc.key, tc.path)
		}
	}
	if err := DownloadRemoteFromS3(nil, "backups/x", "/data/dockfin/backups/x", creds); err == nil {
		t.Fatal("nil client accepted")
	}
}

func TestValidateDumpFormatMigration(t *testing.T) {
	// Postgres from each migration shape: custom-format and plain SQL.
	if err := ValidateDumpFormat("postgresql", "pg.dump", []byte("PGDMP\x01\x0e\x00mock")); err != nil {
		t.Fatal(err)
	}
	if err := ValidateDumpFormat("postgresql", "pg.sql",
		[]byte("-- PostgreSQL database dump\nCREATE TABLE uploads (id int);\n")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		engine, name string
		head         []byte
	}{
		{"postgresql", "pg.dump", []byte("CREATE TABLE t (id int);")},
		{"postgresql", "pg.sql", []byte("<html>404</html>")},
		{"postgresql", "pg.sql", []byte{0x00, 0x01, 0x02}},
		{"postgresql", "pg.tar.gz", []byte{0x1f, 0x8b, 0x08}},
		{"mysql", "db.sql", []byte("-- MySQL dump\nCREATE TABLE t (id int);")},
		{"mysql", "db.dump", []byte("PGDMP")},
		{"redis", "cache.rdb", []byte("REDIS0011mock")},
		{"redis", "cache.rdb", []byte("not redis")},
		{"mongodb", "db.archive", []byte{0x6d, 0xe2, 0x99, 0x81, 0x00}},
		{"clickhouse", "ch.tar.gz", []byte{0x1f, 0x8b, 0x08, 0x00}},
		{"sqlite", "app.tar.gz", []byte("plain")},
	} {
		err := ValidateDumpFormat(tc.engine, tc.name, tc.head)
		shouldPass := (tc.engine == "mysql" && tc.name == "db.sql") ||
			(tc.engine == "redis" && tc.name == "cache.rdb" && strings.HasPrefix(string(tc.head), "REDIS")) ||
			tc.engine == "mongodb" || tc.engine == "clickhouse"
		if shouldPass && err != nil {
			t.Fatalf("%s %s: %v", tc.engine, tc.name, err)
		}
		if !shouldPass && err == nil {
			t.Fatalf("%s %s accepted bad head %q", tc.engine, tc.name, tc.head)
		}
	}
}
