// Package database starts and stops managed database containers on remote Docker
// hosts over SSH. The control-plane Postgres pool is in package db.
package database

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/dockfin/dockfin/internal/store"
	"golang.org/x/crypto/ssh"
)

const hostDatabasesRoot = "/data/dockfin/databases"

var (
	// An image is a positional docker argument: it must never look like a flag
	// (for example --privileged or -v/:/host), a shell fragment, or a mount.
	dbImageRE   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,200}(@sha256:[a-f0-9]{64})?$`)
	dbNetworkRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	envKeyRE    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*$`)
)

// safeIDSegment keeps an id to one path segment under a fixed root. Anything
// else collapses to "invalid" so a crafted id cannot escape via "..", a
// separator, a colon (docker -v field), or whitespace/control characters.
func safeIDSegment(id string) string {
	if id == "" || id == "." || id == ".." || strings.Contains(id, "..") ||
		strings.ContainsAny(id, "/\\:\x00\n\r\t ") {
		return "invalid"
	}
	return id
}

func validEngine(engine string) bool {
	switch engine {
	case "postgresql", "mysql", "mariadb", "mongodb", "redis", "keydb", "dragonfly", "clickhouse", "sqlite":
		return true
	default:
		return false
	}
}

func validateDBImage(image string) error {
	if image == "" || strings.Contains(image, "..") || strings.Contains(image, "//") ||
		strings.HasSuffix(image, ":") || strings.HasSuffix(image, "/") || strings.HasSuffix(image, "-") ||
		strings.HasSuffix(image, ".") || !dbImageRE.MatchString(image) {
		return fmt.Errorf("database image must be a registry reference, without spaces")
	}
	return nil
}

func validateDBNetwork(network string) error {
	// "host" would put the database in the host network namespace, bypassing
	// the public/private port choice; "none"/"bridge" are not destination
	// networks either. The name is also a docker argument value.
	if network == "host" || network == "none" || network == "bridge" || !dbNetworkRE.MatchString(network) {
		return fmt.Errorf("database network is not allowed")
	}
	return nil
}

// reservedEnvKeys can turn off authentication, move the data directory, or
// hijack the entrypoint, so a resource/project env var must not set them on a
// managed database. Engine credentials are appended after user env, but these
// keys are not overridden by that ordering.
var reservedEnvKeys = map[string]bool{
	"POSTGRES_HOST_AUTH_METHOD": true, "POSTGRES_INITDB_ARGS": true,
	"POSTGRES_INITDB_WALDIR": true, "PGDATA": true, "PGHOST": true,
	"MYSQL_ALLOW_EMPTY_PASSWORD": true, "MYSQL_ROOT_HOST": true,
	"MARIADB_ALLOW_EMPTY_ROOT_PASSWORD": true, "MARIADB_ROOT_HOST": true,
	"MONGO_INITDB_ROOT_USERNAME": true, "MONGO_INITDB_ROOT_PASSWORD": true,
	"CLICKHOUSE_USER": true, "CLICKHOUSE_PASSWORD": true,
	"CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT": true,
	"SQLITE_DATABASES":                     true,
	"LD_PRELOAD":                           true, "LD_LIBRARY_PATH": true, "PATH": true,
}

func validateExtraEnv(extraEnv []string) error {
	if len(extraEnv)%2 != 0 {
		return fmt.Errorf("database environment must be -e KEY=value pairs")
	}
	for i := 0; i < len(extraEnv); i += 2 {
		if extraEnv[i] != "-e" {
			return fmt.Errorf("database environment must be -e KEY=value pairs")
		}
		key, _, ok := strings.Cut(extraEnv[i+1], "=")
		if !ok || !envKeyRE.MatchString(key) {
			return fmt.Errorf("database environment key %q is not allowed", key)
		}
		if reservedEnvKeys[key] || strings.HasSuffix(key, "_PASSWORD_FILE") {
			return fmt.Errorf("database environment key %s is reserved", key)
		}
		if strings.ContainsRune(extraEnv[i+1], 0) {
			return fmt.Errorf("database environment value must not contain NUL")
		}
	}
	return nil
}

func coversPath(mount, target string) bool {
	mount = path.Clean(mount)
	target = path.Clean(target)
	if mount == "/" {
		return true
	}
	return mount == target || strings.HasPrefix(mount, target+"/") || strings.HasPrefix(target, mount+"/")
}

func validateBindMount(dbID, engine string, m BindMount) error {
	host, container := m.Host, m.Container
	// A colon in either side is spliced into -v host:container and can add a
	// mount option or retarget the mount (for example over the data dir),
	// bypassing the CoversDataDir check on the raw string.
	for _, p := range []string{host, container} {
		if p == "" || p == "/" || !path.IsAbs(p) || path.Clean(p) != p ||
			strings.ContainsAny(p, ":\x00\n\r") {
			return fmt.Errorf("mount path %q is not allowed", p)
		}
	}
	if CoversDataDir(engine, container) {
		return fmt.Errorf("mount path %s covers the database data directory", container)
	}
	if ReservesInitDir(container) {
		return fmt.Errorf("mount path %s is reserved for database init scripts", container)
	}
	for _, certDir := range []string{
		"/var/lib/postgresql/certs", "/etc/mysql/certs", "/etc/redis/certs",
		"/etc/keydb/certs", "/etc/dragonfly/certs", "/etc/mongo/certs",
	} {
		if coversPath(container, certDir) {
			return fmt.Errorf("mount path %s covers the database certificate directory", container)
		}
	}
	if strings.HasSuffix(strings.ToLower(host), "/docker.sock") {
		return fmt.Errorf("docker.sock bind mounts are not allowed")
	}
	for _, root := range []string{
		"/data/dockfin/databases", "/data/dockfin/database-ssl",
		"/data/dockfin/database-init", "/data/dockfin/ca",
		"/data/dockfin/proxy", "/data/dockfin/backups",
		"/data/dockfin/services", "/data/dockfin/applications",
		"/data/dockfin/github-runners",
	} {
		if host == root || strings.HasPrefix(host, root+"/") {
			return fmt.Errorf("host path %s is reserved", host)
		}
	}
	if host == "/data/dockfin/log-drain.env" {
		return fmt.Errorf("host path %s is reserved", host)
	}
	if strings.HasPrefix(host, "/data/dockfin/database-files/") {
		own := "/data/dockfin/database-files/" + safeIDSegment(dbID)
		if host != own && !strings.HasPrefix(host, own+"/") {
			return fmt.Errorf("host path belongs to another database")
		}
	}
	return nil
}

// HostDataDir returns the durable bind-mount directory for a managed database.
// The id is one path segment. ".." and separators cannot escape the databases root.
func HostDataDir(dbID string) string {
	id := safeIDSegment(dbID)
	dir := path.Join(hostDatabasesRoot, id)
	if dir != hostDatabasesRoot+"/"+id {
		return hostDatabasesRoot + "/invalid"
	}
	return dir
}

// ContainerName returns the Docker container name for a managed database.
func ContainerName(dbID string) string {
	return "dockfin-db-" + dbID
}

// EngineDataPath is the in-container directory that must persist across recreates.
func EngineDataPath(engine string) string {
	return engineDataPath(engine)
}

// CoversDataDir reports whether a container path is the data directory, inside it, or a parent of it.
func CoversDataDir(engine, mount string) bool {
	data := path.Clean(engineDataPath(engine))
	if !path.IsAbs(mount) {
		// Callers prefix a relative mount with "/", so "var/lib/mysql" would
		// land on the data directory after that rewrite.
		return true
	}
	mount = path.Clean(mount)
	if mount == "/" || data == "/" {
		return true
	}
	return coversPath(mount, data)
}

// engineDataPath is the in-container directory that must persist across recreates.
func engineDataPath(engine string) string {
	switch engine {
	case "postgresql":
		return "/var/lib/postgresql/data"
	case "mysql", "mariadb":
		return "/var/lib/mysql"
	case "mongodb":
		return "/data/db"
	case "redis", "keydb", "dragonfly":
		return "/data"
	case "clickhouse":
		return "/var/lib/clickhouse"
	case "sqlite":
		return sqliteDataDir
	default:
		return "/data"
	}
}

// VolumeArgs returns docker run -v flags for durable storage (exported for tests).
func VolumeArgs(dbID, engine string) []string {
	return []string{"-v", HostDataDir(dbID) + ":" + engineDataPath(engine)}
}

// BindMount is an extra host file or directory mounted into the database container.
type BindMount struct {
	Host      string
	Container string
}

// Start launches a managed database container on the remote host with a durable bind mount.
func Start(client *ssh.Client, db *store.Database, network, password string, extraEnv []string, tls *TLSMaterial, mounts []BindMount, scripts []InitScript) error {
	// Validate everything before any remote side effect. In particular a bad
	// mount/env/image must not be found after the old container is removed or
	// after its TLS files have been replaced or deleted.
	if db == nil {
		return fmt.Errorf("database is required")
	}
	if !validEngine(db.Engine) {
		return fmt.Errorf("unsupported database engine %q", db.Engine)
	}
	if err := validateDBNetwork(network); err != nil {
		return err
	}
	image := strings.TrimSpace(db.Image)
	if image == "" {
		image = store.DefaultDBImage(db.Engine)
	}
	if err := validateDBImage(image); err != nil {
		return err
	}
	var sqliteFiles string
	if db.Engine == "sqlite" {
		if db.IsPublic {
			return fmt.Errorf("sqlite is a file and is not published on a port")
		}
		files, err := SqliteDatabases(db.EngineConfig)
		if err != nil {
			return err
		}
		sqliteFiles = files
	} else {
		// An empty password is unauthenticated Redis/KeyDB/Dragonfly (no
		// --requirepass is added) and a broken or passwordless init for the
		// other engines, so refuse to start rather than publish it.
		if password == "" {
			return fmt.Errorf("database password is required")
		}
		if strings.ContainsAny(password, "\x00\n\r") {
			return fmt.Errorf("database password must not contain control characters")
		}
	}
	if db.IsPublic {
		if db.PublicPort == nil || *db.PublicPort < 1 || *db.PublicPort > 65535 {
			return fmt.Errorf("public_port must be 1-65535")
		}
		if defaultPort(db.Engine) == 0 {
			return fmt.Errorf("engine %s cannot be published on a port", db.Engine)
		}
	}
	if db.EnableSSL && tls == nil {
		return fmt.Errorf("database ssl is enabled but no certificate was provided")
	}
	if tls != nil && !SSLSupported(db.Engine) {
		return fmt.Errorf("ssl is not supported for %s", db.Engine)
	}
	if tls != nil && (len(tls.CACert) == 0 || len(tls.Cert) == 0 || len(tls.Key) == 0) {
		return fmt.Errorf("database ssl material is incomplete")
	}
	if err := validateExtraEnv(extraEnv); err != nil {
		return err
	}
	for _, m := range mounts {
		if err := validateBindMount(db.ID.String(), db.Engine, m); err != nil {
			return err
		}
	}
	scripts, err := NormalizeInitScripts(db.Engine, scripts)
	if err != nil {
		return err
	}

	if err := sshx.EnsureNetwork(client, network); err != nil {
		return err
	}
	if err := sshx.EnsureDataDirs(client); err != nil {
		return err
	}
	hostDir := HostDataDir(db.ID.String())
	if err := prepareHostDir(client, hostDir); err != nil {
		return err
	}
	if err := installTLS(client, db.ID.String(), db.Engine, image, tls); err != nil {
		return err
	}
	if err := InstallInitScripts(client, db.ID.String(), db.Engine, scripts); err != nil {
		return err
	}

	name := ContainerName(db.ID.String())
	_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", name)

	args := []string{
		"docker", "run", "-d",
		"--name", name,
		"--restart", "unless-stopped",
		"--network", network,
	}
	args = append(args, VolumeArgs(db.ID.String(), db.Engine)...)
	if tls != nil {
		args = append(args, sslVolumeArgs(db.ID.String(), db.Engine)...)
	}
	for _, m := range mounts {
		args = append(args, "-v", m.Host+":"+m.Container)
	}
	args = append(args, InitVolumeArgs(db.ID.String(), scripts)...)
	// User env first, then engine credentials. Docker keeps the last -e, so a
	// remote secret cannot replace the password Dockfin stored for this database.
	args = append(args, extraEnv...)
	args = append(args, engineEnv(db.Engine, password)...)
	if db.Engine == "sqlite" {
		args = append(args,
			"-e", "SQLITE_DATABASES="+sqliteFiles,
			"--health-cmd", "healthcheck.sh",
			"--health-interval", "15s",
			"--health-timeout", "5s",
			"--health-retries", "5",
			"--health-start-period", "5s",
		)
	}
	if db.IsPublic && db.PublicPort != nil {
		args = append(args, "-p", fmt.Sprintf("%d:%d", *db.PublicPort, defaultPort(db.Engine)))
	}
	args = append(args, image)
	cmd := engineCmd(db.Engine, password)
	if tls != nil {
		cmd = appendSSLCommand(db.Engine, cmd)
	}
	args = append(args, cmd...)

	_, errOut, err := sshx.RunArgs(client, args...)
	if err != nil {
		return fmt.Errorf("start database: %v %s", err, errOut)
	}
	return nil
}

func Stop(client *ssh.Client, dbID string) error {
	name := ContainerName(dbID)
	_, errOut, err := sshx.RunArgs(client, "docker", "rm", "-f", name)
	if err != nil {
		return fmt.Errorf("stop database: %v %s", err, errOut)
	}
	return nil
}

// RemoveData deletes the durable host data directory for a managed database.
func RemoveData(client *ssh.Client, dbID string) error {
	return runRemote(client, "remove database data", "rm", "-rf", HostDataDir(dbID))
}

func defaultPort(engine string) int {
	switch engine {
	case "postgresql":
		return 5432
	case "mysql", "mariadb":
		return 3306
	case "mongodb":
		return 27017
	case "redis", "keydb", "dragonfly":
		return 6379
	case "clickhouse":
		return 8123
	default:
		return 0
	}
}

func engineEnv(engine, password string) []string {
	switch engine {
	case "postgresql":
		return []string{"-e", "POSTGRES_PASSWORD=" + password, "-e", "POSTGRES_USER=dockfin", "-e", "POSTGRES_DB=dockfin"}
	case "mysql", "mariadb":
		return []string{"-e", "MYSQL_ROOT_PASSWORD=" + password, "-e", "MYSQL_DATABASE=dockfin"}
	case "mongodb":
		return []string{"-e", "MONGO_INITDB_ROOT_USERNAME=dockfin", "-e", "MONGO_INITDB_ROOT_PASSWORD=" + password}
	case "clickhouse":
		// Without this the generated password was never applied and the
		// default user had no password, including on a public port.
		return []string{"-e", "CLICKHOUSE_USER=default", "-e", "CLICKHOUSE_PASSWORD=" + password}
	case "redis", "keydb", "dragonfly":
		// Password is applied via engineCmd (--requirepass); official images ignore REDIS_PASSWORD alone.
		return nil
	default:
		return nil
	}
}

func appendSSLCommand(engine string, cmd []string) []string {
	extra := sslCommand(engine)
	if len(extra) == 0 {
		return cmd
	}
	switch engine {
	case "redis", "keydb", "dragonfly":
		return append(cmd, extra...)
	default:
		return extra
	}
}

// engineCmd returns the container command override (after the image).
func engineCmd(engine, password string) []string {
	switch engine {
	case "redis":
		args := []string{"redis-server", "--appendonly", "yes", "--dir", "/data"}
		if password != "" {
			args = append(args, "--requirepass", password)
		}
		return args
	case "keydb":
		args := []string{"keydb-server", "--appendonly", "yes", "--dir", "/data"}
		if password != "" {
			args = append(args, "--requirepass", password)
		}
		return args
	case "dragonfly":
		// Official dragonfly image ENTRYPOINT is already "dragonfly"; only pass flags.
		args := []string{"--dir", "/data"}
		if password != "" {
			args = append(args, "--requirepass", password)
		}
		return args
	default:
		return nil
	}
}
