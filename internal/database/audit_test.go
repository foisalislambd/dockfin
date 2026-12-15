package database

import (
	"strings"
	"testing"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

func TestInitAndSSLDirsRejectTraversal(t *testing.T) {
	for _, id := range []string{"../../etc", "../applications", "a/b", `a\b`, "a:b", "", "..", "a b"} {
		if got := InitDir(id); got != "/data/dockfin/database-init/invalid" {
			t.Fatalf("InitDir(%q) = %s", id, got)
		}
		if got := sslDir(id); got != "/data/dockfin/database-ssl/invalid" {
			t.Fatalf("sslDir(%q) = %s", id, got)
		}
		if got := HostDataDir(id); !strings.HasSuffix(got, "/invalid") {
			t.Fatalf("HostDataDir(%q) = %s", id, got)
		}
	}
}

func TestCoversAndReservesRelativeAndParent(t *testing.T) {
	if !CoversDataDir("mysql", "var/lib/mysql") {
		t.Fatal("relative mount that becomes the data dir was accepted")
	}
	if !ReservesInitDir("/") || !ReservesInitDir("docker-entrypoint-initdb.d") {
		t.Fatal("parent/relative init mount was accepted")
	}
	if ReservesInitDir("/etc/postgresql") {
		t.Fatal("unrelated path was reserved")
	}
}

func TestClickHousePasswordIsApplied(t *testing.T) {
	env := strings.Join(engineEnv("clickhouse", "s3cret"), " ")
	if !strings.Contains(env, "CLICKHOUSE_PASSWORD=s3cret") {
		t.Fatalf("clickhouse env %q does not apply the password", env)
	}
}

func TestValidateImageNetworkEnvMount(t *testing.T) {
	for _, image := range []string{"--privileged", "-v/:/host", "--network=host", "postgres:16-alpine ", "img:", "a//b", ""} {
		if err := validateDBImage(image); err == nil {
			t.Fatalf("image %q accepted", image)
		}
	}
	digest := "postgres@sha256:" + strings.Repeat("a", 64)
	for _, image := range []string{"postgres:16-alpine", "ghcr.io/acme/db:1.2", "localhost:5000/db", digest} {
		if err := validateDBImage(image); err != nil {
			t.Fatalf("image %q rejected: %v", image, err)
		}
	}
	for _, network := range []string{"host", "none", "bridge", "--privileged", "a b", ""} {
		if err := validateDBNetwork(network); err == nil {
			t.Fatalf("network %q accepted", network)
		}
	}
	if err := validateDBNetwork("dockfin"); err != nil {
		t.Fatal(err)
	}
	for _, env := range [][]string{
		{"--privileged"},
		{"-e", "POSTGRES_HOST_AUTH_METHOD=trust"},
		{"-e", "MYSQL_ALLOW_EMPTY_PASSWORD=yes"},
		{"-e", "LD_PRELOAD=/tmp/x.so"},
		{"-e", "CLICKHOUSE_PASSWORD=x"},
		{"-e", "9BAD=x"},
		{"-e", "NOEQUALS"},
	} {
		if err := validateExtraEnv(env); err == nil {
			t.Fatalf("env %v accepted", env)
		}
	}
	if err := validateExtraEnv([]string{"-e", "EXTRA=1", "-e", "POSTGRES_DB=app"}); err != nil {
		t.Fatal(err)
	}
	id := "11111111-1111-1111-1111-111111111111"
	badMounts := []BindMount{
		{Host: "/data/x", Container: "/var/lib/postgresql/data:ro"},
		{Host: "/data/x:/etc", Container: "/mnt"},
		{Host: "/data/dockfin/github-runners", Container: "/mnt"},
		{Host: "/data/dockfin/databases/other", Container: "/mnt"},
		{Host: "/run/docker.sock", Container: "/mnt"},
		{Host: "/data/x", Container: "/etc/mysql/certs"},
		{Host: "/data/dockfin/database-files/other-id/x", Container: "/mnt"},
		{Host: "relative", Container: "/mnt"},
		{Host: "/data/x", Container: "/"},
	}
	for _, m := range badMounts {
		if err := validateBindMount(id, "postgresql", m); err == nil {
			t.Fatalf("mount %+v accepted", m)
		}
	}
	own := BindMount{Host: "/data/dockfin/database-files/" + id + "/conf", Container: "/etc/postgresql/conf.d"}
	if err := validateBindMount(id, "postgresql", own); err != nil {
		t.Fatal(err)
	}
}

func TestStartValidatesBeforeRemote(t *testing.T) {
	// A nil client proves validation happens before any SSH side effect:
	// every case must fail on validation, not on the connection.
	port := 0
	cases := []struct {
		name     string
		db       *store.Database
		network  string
		password string
		env      []string
		tls      *TLSMaterial
		mounts   []BindMount
	}{
		{"image flag", &store.Database{ID: uuid.New(), Engine: "redis", Image: "-v/:/host"}, "dockfin", "pw", nil, nil, nil},
		{"host network", &store.Database{ID: uuid.New(), Engine: "postgresql"}, "host", "pw", nil, nil, nil},
		{"empty redis password", &store.Database{ID: uuid.New(), Engine: "redis"}, "dockfin", "", nil, nil, nil},
		{"unknown engine", &store.Database{ID: uuid.New(), Engine: "whatever", Image: "alpine"}, "dockfin", "pw", nil, nil, nil},
		{"public port zero", &store.Database{ID: uuid.New(), Engine: "postgresql", IsPublic: true, PublicPort: &port}, "dockfin", "pw", nil, nil, nil},
		{"public port missing", &store.Database{ID: uuid.New(), Engine: "postgresql", IsPublic: true}, "dockfin", "pw", nil, nil, nil},
		{"reserved env", &store.Database{ID: uuid.New(), Engine: "postgresql"}, "dockfin", "pw", []string{"-e", "POSTGRES_HOST_AUTH_METHOD=trust"}, nil, nil},
		{"mount colon bypass", &store.Database{ID: uuid.New(), Engine: "postgresql"}, "dockfin", "pw", nil, nil,
			[]BindMount{{Host: "/data/x", Container: "/var/lib/postgresql/data:ro"}}},
		{"tls incomplete", &store.Database{ID: uuid.New(), Engine: "postgresql", EnableSSL: true}, "dockfin", "pw", nil,
			&TLSMaterial{Cert: []byte("c")}, nil},
		{"tls unsupported engine", &store.Database{ID: uuid.New(), Engine: "clickhouse"}, "dockfin", "pw", nil,
			&TLSMaterial{CACert: []byte("a"), Cert: []byte("c"), Key: []byte("k")}, nil},
	}
	for _, tc := range cases {
		if err := Start(nil, tc.db, tc.network, tc.password, tc.env, tc.tls, tc.mounts, nil); err == nil {
			t.Fatalf("%s: Start accepted invalid input", tc.name)
		}
	}
}

func TestSqliteSidecarAndDataDirID(t *testing.T) {
	for _, name := range []string{"app.db-wal", "app.db-shm", "app-journal", "app."} {
		if _, err := NormalizeSqliteDatabases(name); err == nil {
			t.Fatalf("sqlite name %q accepted", name)
		}
	}
	if _, ok := SqliteDataDirID("/data/dockfin/databases/a:b"); ok {
		t.Fatal("colon id accepted")
	}
	if _, ok := SqliteDataDirID("/data/dockfin/databases/a b"); ok {
		t.Fatal("space id accepted")
	}
}

func TestCacheFlushRejectsFlagContainer(t *testing.T) {
	for _, container := range []string{"--user=root", "-e", "a b", "a:b", ""} {
		if _, err := CacheFlushArgs("redis", container, "pw"); err == nil {
			t.Fatalf("container %q accepted", container)
		}
	}
}
