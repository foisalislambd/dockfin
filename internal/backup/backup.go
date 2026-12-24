package backup

import (
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/sshx"
	"golang.org/x/crypto/ssh"
)

// secretStdin encodes a secret for readSecretPrefix. Secrets travel on
// the SSH session's stdin, never in the remote command string, so they
// do not appear in the host process list (ps) or docker argv.
func secretStdin(secret string) []byte {
	return []byte(base64.StdEncoding.EncodeToString([]byte(secret)) + "\n")
}

// readSecretPrefix is a shell prefix that reads one base64 line from
// stdin into the named exported variable. docker exec/run then pass it
// by name only (-e VAR), keeping the value out of every argv.
func readSecretPrefix(varName string) string {
	return "umask 077; IFS= read -r __df_b64; " + varName + `=$(printf %s "$__df_b64" | base64 -d); export ` + varName + "; unset __df_b64; "
}

// DumpPostgres runs pg_dump -Fc (custom format) inside a database container.
func dumpPostgresCmd(container, password, outPath string) string {
	return readSecretPrefix("PGPASSWORD") + fmt.Sprintf(
		`umask 077 && mkdir -p /data/dockfin/backups && docker exec -e PGPASSWORD %s pg_dump -Fc -U dockfin dockfin > %s && test -s %s`,
		shellQuote(container), shellQuote(outPath), shellQuote(outPath),
	)
}

func DumpPostgres(client *ssh.Client, container, password, outPath string) error {
	cmd := dumpPostgresCmd(container, password, outPath)
	_, errOut, err := sshx.RunWithStdin(client, cmd, secretStdin(password))
	if err != nil {
		return fmt.Errorf("pg_dump: %v %s", err, errOut)
	}
	return nil
}

// DumpMySQL runs mysqldump inside a MySQL/MariaDB container.
func dumpMySQLCmd(container, password, outPath string) string {
	return readSecretPrefix("MYSQL_PWD") + fmt.Sprintf(
		`umask 077 && mkdir -p /data/dockfin/backups && docker exec -e MYSQL_PWD %s mysqldump -uroot --single-transaction --routines --triggers --events dockfin > %s && test -s %s`,
		shellQuote(container), shellQuote(outPath), shellQuote(outPath),
	)
}

func DumpMySQL(client *ssh.Client, container, password, outPath string) error {
	cmd := dumpMySQLCmd(container, password, outPath)
	_, errOut, err := sshx.RunWithStdin(client, cmd, secretStdin(password))
	if err != nil {
		return fmt.Errorf("mysqldump: %v %s", err, errOut)
	}
	return nil
}

func dumpRedisCmd(container, password, outPath string) string {
	c := shellQuote(container)
	out := shellQuote(outPath)
	auth := ""
	prefix := ""
	if password != "" {
		auth = "-e REDISCLI_AUTH "
		prefix = readSecretPrefix("REDISCLI_AUTH")
	}
	// BGSAVE must actually start and finish: ignoring its result and
	// sleeping 1s copies whatever stale dump.rdb was already there and
	// reports it as a fresh backup. Poll INFO persistence until the
	// save completes successfully (bounded), then copy the RDB.
	return prefix + fmt.Sprintf(
		`umask 077 && mkdir -p /data/dockfin/backups && `+
			`cli=$(docker exec %s sh -c 'command -v redis-cli || command -v keydb-cli') && test -n "$cli" && `+
			`docker exec %s%s $cli BGSAVE | grep -Eq 'Background saving started|OK' && `+
			`for i in $(seq 1 120); do `+
			`info=$(docker exec %s%s $cli INFO persistence) || exit 1; `+
			`echo "$info" | grep -q 'rdb_bgsave_in_progress:0' && break; sleep 1; done; `+
			`echo "$info" | grep -q 'rdb_bgsave_in_progress:0' && `+
			`echo "$info" | grep -q 'rdb_last_bgsave_status:ok' && `+
			`docker exec %s test -f /data/dump.rdb && docker cp %s:/data/dump.rdb %s && chmod 600 %s`,
		c, auth, c, auth, c, c, c, out, out,
	)
}

// DumpRedis copies the Redis RDB (or AOF) from the container data dir via docker cp.
func DumpRedis(client *ssh.Client, container, password, outPath string) error {
	cmd := dumpRedisCmd(container, password, outPath)
	_, errOut, err := sshx.RunWithStdin(client, cmd, secretStdin(password))
	if err != nil {
		return fmt.Errorf("redis dump: %v %s", err, errOut)
	}
	return nil
}

// DumpDatabase dispatches to the engine-specific dump implementation,
// then encrypts the dump at rest when an encryption box is configured.
func DumpDatabase(client *ssh.Client, engine, container, password, outPath string) error {
	if !DumpSupported(engine) {
		return fmt.Errorf("backup not supported for engine %q", engine)
	}
	if err := dumpDatabasePlain(client, engine, container, password, outPath); err != nil {
		return err
	}
	return encryptRemoteInPlace(client, outPath, aadDatabaseBackup)
}

func dumpDatabasePlain(client *ssh.Client, engine, container, password, outPath string) error {
	switch engine {
	case "postgresql":
		return DumpPostgres(client, container, password, outPath)
	case "mysql", "mariadb":
		return DumpMySQL(client, container, password, outPath)
	case "redis", "keydb":
		return DumpRedis(client, container, password, outPath)
	case "dragonfly":
		return DumpContainerDir(client, container, "/data", outPath)
	case "mongodb":
		return DumpMongo(client, container, password, outPath)
	case "clickhouse":
		return DumpContainerDir(client, container, "/var/lib/clickhouse", outPath)
	case "sqlite":
		return DumpContainerDir(client, container, "/var/lib/sqlite", outPath)
	default:
		return fmt.Errorf("backup not supported for engine %q", engine)
	}
}

// DumpSupported reports whether DumpDatabase handles this engine.
func DumpSupported(engine string) bool {
	switch engine {
	case "postgresql", "mysql", "mariadb", "redis", "keydb", "dragonfly", "mongodb", "clickhouse", "sqlite":
		return true
	default:
		return false
	}
}

// RestoreSupported reports whether RestoreDatabase handles this engine.
func RestoreSupported(engine string) bool {
	return DumpSupported(engine)
}

// DumpMongo writes a mongodump archive to outPath.
func DumpMongo(client *ssh.Client, container, password, outPath string) error {
	inner := "exec mongodump --archive"
	prefix, envFlag := "", ""
	if password != "" {
		// Password via name-only env; it still appears in mongodump's
		// argv inside its own container, never on the host.
		inner = `exec mongodump --username=dockfin --password="$MONGO_PW" --authenticationDatabase=admin --archive`
		prefix = readSecretPrefix("MONGO_PW")
		envFlag = "-e MONGO_PW "
	}
	cmd := prefix + fmt.Sprintf(
		`umask 077 && mkdir -p /data/dockfin/backups && docker exec %s%s sh -c %s > %s && test -s %s`,
		envFlag, shellQuote(container), shellQuote(inner), shellQuote(outPath), shellQuote(outPath),
	)
	_, errOut, err := sshx.RunWithStdin(client, cmd, secretStdin(password))
	if err != nil {
		return fmt.Errorf("mongodump: %v %s", err, errOut)
	}
	return nil
}

// DumpClickHouse archives the ClickHouse data directory via volumes-from.
func DumpClickHouse(client *ssh.Client, container, outPath string) error {
	return DumpContainerDir(client, container, "/var/lib/clickhouse", outPath)
}

// DumpContainerDir tars an in-container data directory via --volumes-from.
func DumpContainerDir(client *ssh.Client, container, innerDir, outPath string) error {
	cmd, err := dumpContainerDirCmd(container, innerDir, outPath)
	if err != nil {
		return err
	}
	_, errOut, err := sshx.Run(client, cmd)
	if err != nil {
		return fmt.Errorf("volume dump: %v %s", err, errOut)
	}
	return nil
}

func dumpContainerDirCmd(container, innerDir, outPath string) (string, error) {
	if strings.Contains(outPath, "..") || strings.Contains(container, "..") {
		return "", fmt.Errorf("invalid dump path")
	}
	if !allowedVolumeDir(innerDir) {
		return "", fmt.Errorf("invalid container data dir")
	}
	dir := filepathDir(outPath)
	base := filepathBase(outPath)
	if !safeDumpLeaf(base) {
		return "", fmt.Errorf("invalid dump filename")
	}
	if !underBackupsDir(dir) {
		return "", fmt.Errorf("invalid dump directory")
	}
	return fmt.Sprintf(
		`umask 077 && mkdir -p %s && docker run --rm --volumes-from %s -v %s:/backup alpine:3.21 tar czf /backup/%s -C %s . && chmod 600 %s`,
		shellQuote(dir), shellQuote(container), shellQuote(dir), base, shellQuote(innerDir), shellQuote(outPath),
	), nil
}

func allowedVolumeDir(d string) bool {
	switch d {
	case "/data", "/var/lib/clickhouse", "/var/lib/sqlite":
		return true
	default:
		return false
	}
}

// underBackupsDir reports whether dir is the remote backup root or below it.
// A dir outside it (or containing a colon) would let a crafted outPath turn
// the docker -v mount into an arbitrary host bind mount.
func underBackupsDir(dir string) bool {
	return dir == "/data/dockfin/backups" || strings.HasPrefix(dir, "/data/dockfin/backups/")
}

func safeDumpLeaf(s string) bool {
	if s == "" || s == "." || len(s) > 200 || strings.Contains(s, "..") {
		return false
	}
	for _, c := range s {
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

func filepathDir(p string) string {
	i := strings.LastIndex(p, "/")
	if i <= 0 {
		return "/data/dockfin/backups"
	}
	return p[:i]
}

func filepathBase(p string) string {
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return p
	}
	return p[i+1:]
}

// RestorePostgres restores a dump into the database container.
// Custom-format files (.dump / .backup / .pgdump) use pg_restore; everything else uses psql.
func restorePostgresCmd(container, password, dumpPath string) string {
	if PostgresCustomFormat(dumpPath) {
		return readSecretPrefix("PGPASSWORD") + fmt.Sprintf(
			`docker exec -i -e PGPASSWORD %s pg_restore -U dockfin -d dockfin --no-owner --no-acl --clean --if-exists --exit-on-error < %s`,
			shellQuote(container), shellQuote(dumpPath),
		)
	}
	// Without ON_ERROR_STOP psql exits 0 even when every statement failed,
	// so a broken restore would be reported as success.
	return readSecretPrefix("PGPASSWORD") + fmt.Sprintf(
		`docker exec -i -e PGPASSWORD %s psql -v ON_ERROR_STOP=1 -U dockfin dockfin < %s`,
		shellQuote(container), shellQuote(dumpPath),
	)
}

func RestorePostgres(client *ssh.Client, container, password, dumpPath string) error {
	cmd := restorePostgresCmd(container, password, dumpPath)
	_, errOut, err := sshx.RunWithStdin(client, cmd, secretStdin(password))
	if err != nil {
		if PostgresCustomFormat(dumpPath) {
			return fmt.Errorf("pg_restore: %v %s", err, errOut)
		}
		return fmt.Errorf("psql restore: %v %s", err, errOut)
	}
	return nil
}

// PostgresCustomFormat reports whether dumpPath is a pg_dump custom-format archive.
func PostgresCustomFormat(dumpPath string) bool {
	lower := strings.ToLower(strings.TrimSpace(dumpPath))
	return strings.HasSuffix(lower, ".dump") || strings.HasSuffix(lower, ".backup") || strings.HasSuffix(lower, ".pgdump")
}

// RestoreMySQL pipes a SQL dump into MySQL/MariaDB.
func RestoreMySQL(client *ssh.Client, container, password, dumpPath string) error {
	cmd := readSecretPrefix("MYSQL_PWD") + fmt.Sprintf(
		`docker exec -i -e MYSQL_PWD %s mysql -uroot dockfin < %s`,
		shellQuote(container), shellQuote(dumpPath),
	)
	_, errOut, err := sshx.RunWithStdin(client, cmd, secretStdin(password))
	if err != nil {
		return fmt.Errorf("mysql restore: %v %s", err, errOut)
	}
	return nil
}

func restoreRedisCmd(container, dumpPath, dest string) string {
	c := shellQuote(container)
	dump := shellQuote(dumpPath)
	// Always try to start the container again, but exit with the first
	// failure: a plain `stop; cp; start` chain reports success whenever
	// `docker start` succeeds, even if the copy never happened.
	return fmt.Sprintf(
		`if [ ! -f %s ]; then echo 'dump not found' >&2; exit 1; fi; `+
			`docker stop %s >/dev/null; rc=$?; `+
			`if [ $rc -eq 0 ]; then docker cp %s %s:%s; rc=$?; fi; `+
			`docker start %s >/dev/null; src=$?; `+
			`if [ $rc -ne 0 ]; then exit $rc; fi; exit $src`,
		dump, c, dump, c, dest, c,
	)
}

// RestoreRedis copies an RDB/AOF dump into the container data dir and restarts Redis/KeyDB.
func RestoreRedis(client *ssh.Client, container, dumpPath string) error {
	dest := "/data/dump.rdb"
	if strings.HasSuffix(strings.ToLower(dumpPath), ".aof") {
		dest = "/data/appendonly.aof"
	}
	cmd := restoreRedisCmd(container, dumpPath, dest)
	_, errOut, err := sshx.Run(client, cmd)
	if err != nil {
		return fmt.Errorf("redis restore: %v %s", err, errOut)
	}
	return nil
}

// RestoreDatabase decrypts an encrypted backup to a temp file (legacy
// plaintext backups pass through), then dispatches to the engine-specific
// restore. Decryption fully authenticates before restore starts.
func RestoreDatabase(client *ssh.Client, engine, container, password, dumpPath string) error {
	if !RestoreSupported(engine) {
		return fmt.Errorf("restore not supported for engine %q", engine)
	}
	plainPath, cleanup, err := decryptRemoteForRestore(client, dumpPath, aadDatabaseBackup)
	if err != nil {
		return err
	}
	defer cleanup()
	return restoreDatabasePlain(client, engine, container, password, plainPath)
}

func restoreDatabasePlain(client *ssh.Client, engine, container, password, dumpPath string) error {
	switch engine {
	case "postgresql":
		return RestorePostgres(client, container, password, dumpPath)
	case "mysql", "mariadb":
		return RestoreMySQL(client, container, password, dumpPath)
	case "redis", "keydb":
		return RestoreRedis(client, container, dumpPath)
	case "dragonfly":
		lower := strings.ToLower(dumpPath)
		if strings.HasSuffix(lower, ".rdb") || strings.HasSuffix(lower, ".aof") {
			return RestoreRedis(client, container, dumpPath)
		}
		return RestoreContainerDir(client, container, dumpPath, "/data")
	case "mongodb":
		return RestoreMongo(client, container, password, dumpPath)
	case "clickhouse":
		return RestoreClickHouse(client, container, dumpPath)
	case "sqlite":
		return RestoreContainerDir(client, container, dumpPath, "/var/lib/sqlite")
	default:
		return fmt.Errorf("restore not supported for engine %q", engine)
	}
}

// RestoreMongo pipes a mongodump archive into mongorestore.
func RestoreMongo(client *ssh.Client, container, password, dumpPath string) error {
	inner := "exec mongorestore --archive --drop"
	prefix, envFlag := "", ""
	if password != "" {
		inner = `exec mongorestore --username=dockfin --password="$MONGO_PW" --authenticationDatabase=admin --archive --drop`
		prefix = readSecretPrefix("MONGO_PW")
		envFlag = "-e MONGO_PW "
	}
	cmd := prefix + fmt.Sprintf(
		`docker exec -i %s%s sh -c %s < %s`,
		envFlag, shellQuote(container), shellQuote(inner), shellQuote(dumpPath),
	)
	_, errOut, err := sshx.RunWithStdin(client, cmd, secretStdin(password))
	if err != nil {
		return fmt.Errorf("mongorestore: %v %s", err, errOut)
	}
	return nil
}

// RestoreClickHouse stops the container, extracts the archive into the data dir, and starts it again.
func RestoreClickHouse(client *ssh.Client, container, dumpPath string) error {
	return RestoreContainerDir(client, container, dumpPath, "/var/lib/clickhouse")
}

// RestoreContainerDir stops the container, extracts a tar dump into innerDir, then starts it again.
func RestoreContainerDir(client *ssh.Client, container, dumpPath, innerDir string) error {
	cmd, err := restoreContainerDirCmd(container, dumpPath, innerDir)
	if err != nil {
		return err
	}
	_, errOut, err := sshx.Run(client, cmd)
	if err != nil {
		return fmt.Errorf("volume restore: %v %s", err, errOut)
	}
	return nil
}

func restoreContainerDirCmd(container, dumpPath, innerDir string) (string, error) {
	if !allowedVolumeDir(innerDir) {
		return "", fmt.Errorf("invalid container data dir")
	}
	if strings.Contains(dumpPath, "..") {
		return "", fmt.Errorf("invalid dump path")
	}
	base := filepathBase(dumpPath)
	if !safeDumpLeaf(base) {
		return "", fmt.Errorf("invalid dump filename")
	}
	if !underBackupsDir(filepathDir(dumpPath)) {
		return "", fmt.Errorf("invalid dump directory")
	}
	// List the archive first: a corrupt or path-escaping tar must fail
	// before anything is deleted, and hidden files must be cleared too
	// (a plain `rm -rf dir/*` leaves dotfiles from the old data behind).
	inner := fmt.Sprintf(
		"tar tzf /backup/%s >/dev/null && ! tar tzf /backup/%s | grep -Eq '(^/|(^|/)\\.\\.(/|$))' && "+
			"! tar tzvf /backup/%s | grep -Eq '^[lhcbp]' && "+
			"rm -rf %s/* %s/.[!.]* %s/..?* && tar xzf /backup/%s -C %s",
		base, base, base, innerDir, innerDir, innerDir, base, innerDir)
	return fmt.Sprintf(
		`if [ ! -f %s ]; then echo 'dump not found' >&2; exit 1; fi; `+
			`docker stop %s >/dev/null; rc=$?; `+
			`if [ $rc -eq 0 ]; then docker run --rm --volumes-from %s -v %s:/backup:ro alpine:3.21 sh -c %s; rc=$?; fi; `+
			`docker start %s >/dev/null; src=$?; `+
			`if [ $rc -ne 0 ]; then exit $rc; fi; exit $src`,
		shellQuote(dumpPath), shellQuote(container), shellQuote(container),
		shellQuote(filepathDir(dumpPath)), shellQuote(inner), shellQuote(container),
	), nil
}

// FileSize returns remote file size in bytes (best-effort).
func FileSize(client *ssh.Client, path string) int64 {
	out, _, err := sshx.Run(client, fmt.Sprintf(`stat -c %%s %s 2>/dev/null || wc -c < %s`, shellQuote(path), shellQuote(path)))
	if err != nil {
		return 0
	}
	var n int64
	_, _ = fmt.Sscanf(strings.TrimSpace(out), "%d", &n)
	if n < 0 {
		return 0
	}
	return n
}

func DefaultFilename(engine, id string) string {
	ext := "sql"
	switch engine {
	case "postgresql":
		ext = "dump"
	case "redis", "keydb":
		ext = "rdb"
	case "dragonfly", "clickhouse", "sqlite":
		ext = "tar.gz"
	case "mongodb":
		ext = "archive"
	}
	now := time.Now().UTC()
	return fmt.Sprintf("%s-%s-%s-%d.%s", engine, id, now.Format("20060102-150405"), now.UnixNano()%1_000_000, ext)
}

func DumpPath(filename string) string {
	if !SafeFilename(filename) {
		return "/data/dockfin/backups/invalid"
	}
	return "/data/dockfin/backups/" + filename
}

// SafeFilename reports whether name is a single backup file name.
// It rejects separators, globs, and ".." so the name can be joined under the backup directory.
func SafeFilename(name string) bool {
	if name == "" || name == "." || len(name) > 200 || strings.Contains(name, "..") {
		return false
	}
	for _, c := range name {
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

// EnforceRemoteRetention keeps the newest keepCount dumps matching prefix on the remote host.
func EnforceRemoteRetention(client *ssh.Client, engine, resourceID string, keepCount int) error {
	if keepCount <= 0 || client == nil {
		return nil
	}
	if engine == "" || resourceID == "" {
		return fmt.Errorf("retention requires engine and resource id")
	}
	prefix := fmt.Sprintf("%s-%s-", engine, resourceID)
	// The prefix becomes a shell glob. Refuse anything outside the safe set
	// instead of stripping characters: stripping "a/b" to "ab" would match
	// (and delete) a different resource's backups.
	for _, r := range prefix {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.') {
			return fmt.Errorf("invalid retention prefix")
		}
	}
	if strings.Contains(prefix, "..") {
		return fmt.Errorf("invalid retention prefix")
	}
	cmd := fmt.Sprintf(
		`cd /data/dockfin/backups 2>/dev/null && ls -1t %s* 2>/dev/null | tail -n +%d | xargs -r rm -f`,
		prefix, keepCount+1,
	)
	_, _, err := sshx.Run(client, cmd)
	return err
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
