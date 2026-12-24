package backup

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ParseDatabaseURL extracts user, password, and db name from a postgres URL.
func ParseDatabaseURL(raw string) (user, password, dbName string, err error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", "", err
	}
	user = "dockfin"
	if u.User != nil && u.User.Username() != "" {
		user = u.User.Username()
		password, _ = u.User.Password()
	}
	dbName = strings.TrimPrefix(u.Path, "/")
	if i := strings.Index(dbName, "/"); i >= 0 {
		dbName = dbName[:i]
	}
	if dbName == "" {
		dbName = "dockfin"
	}
	return user, password, dbName, nil
}

// DetectPostgresContainer finds the running postgres container for the
// instance DB. It fails closed: a configured-but-not-running container is
// an error, never a reason to guess another one, and auto-detection only
// accepts known Dockfin/Coolify compose names. Picking an arbitrary
// tenant postgres container would dump the wrong database — and on
// restore, DROP SCHEMA in it.
func DetectPostgresContainer(preferred string) (string, error) {
	running := func(name string) bool {
		out, err := exec.Command("docker", "inspect", "-f", "{{.State.Running}}", name).Output()
		return err == nil && strings.TrimSpace(string(out)) == "true"
	}
	if preferred = strings.TrimSpace(preferred); preferred != "" {
		if running(preferred) {
			return preferred, nil
		}
		return "", fmt.Errorf("configured postgres container %q is not running", preferred)
	}
	for _, name := range []string{"compose-postgres-1", "dockfin-postgres-1", "coolify-db"} {
		if running(name) {
			return name, nil
		}
	}
	return "", fmt.Errorf("no running postgres container found (configure the instance backup container explicitly)")
}

// InstanceDumpDir returns the local directory for instance DB dumps.
func InstanceDumpDir(dataDir string) string {
	return filepath.Join(dataDir, "backups", "dockfin")
}

// InstanceDumpFilename builds a Coolify-like dump filename (unique per call).
func InstanceDumpFilename() string {
	return fmt.Sprintf("pg-dump-dockfin-%s-%d.sql", time.Now().UTC().Format("20060102-150405"), time.Now().UTC().UnixNano()%1_000_000)
}

// DumpInstanceLocal runs pg_dump inside the instance postgres container onto the host filesystem.
func DumpInstanceLocal(dataDir, container, user, password, dbName, filename string) (absPath string, size int64, err error) {
	if container == "" {
		return "", 0, fmt.Errorf("container required")
	}
	if user == "" {
		user = "dockfin"
	}
	if dbName == "" {
		dbName = "dockfin"
	}
	if filename == "" {
		filename = InstanceDumpFilename()
	}
	// Same rule as restore: a crafted filename must not write the dump
	// (full database contents) outside the instance backup directory.
	if strings.Contains(filename, "/") || strings.Contains(filename, "..") ||
		!strings.HasPrefix(filename, "pg-dump-dockfin-") || !strings.HasSuffix(filename, ".sql") {
		return "", 0, fmt.Errorf("invalid dump filename")
	}
	dir := InstanceDumpDir(dataDir)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", 0, err
	}
	absPath = filepath.Join(dir, filename)

	cmd := exec.Command("docker", "exec", "-e", "PGPASSWORD="+password, container,
		"pg_dump", "-U", user, "--no-owner", "--no-acl", dbName)
	// 0600: the dump contains every tenant's data; never world-readable.
	f, err := os.OpenFile(absPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", 0, err
	}
	cmd.Stdout = f
	var stderr strings.Builder
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	_ = f.Close()
	if runErr != nil {
		_ = os.Remove(absPath)
		return "", 0, fmt.Errorf("pg_dump: %v %s", runErr, strings.TrimSpace(stderr.String()))
	}
	_ = os.Chmod(absPath, 0o600)
	fi, err := os.Stat(absPath)
	if err != nil {
		return "", 0, fmt.Errorf("stat dump: %w", err)
	}
	if fi.Size() == 0 {
		_ = os.Remove(absPath)
		return "", 0, fmt.Errorf("pg_dump produced an empty dump")
	}
	size, err = encryptLocalInPlace(absPath, aadInstanceBackup)
	if err != nil {
		return "", 0, err
	}
	return absPath, size, nil
}

// RestoreInstanceLocal loads a SQL dump produced by DumpInstanceLocal into the instance Postgres.
func RestoreInstanceLocal(dataDir, container, user, password, dbName, filename string) error {
	if container == "" {
		return fmt.Errorf("container required")
	}
	if user == "" {
		user = "dockfin"
	}
	if dbName == "" {
		dbName = "dockfin"
	}
	if filename == "" || strings.ContainsAny(filename, "/\\") || strings.Contains(filename, "..") {
		return fmt.Errorf("invalid filename")
	}
	if !strings.HasPrefix(filename, "pg-dump-dockfin-") || !strings.HasSuffix(filename, ".sql") {
		return fmt.Errorf("invalid dump filename")
	}
	absPath := filepath.Join(InstanceDumpDir(dataDir), filename)
	if _, err := os.Stat(absPath); err != nil {
		return fmt.Errorf("dump not found: %w", err)
	}
	// Decrypt+authenticate fully BEFORE terminating connections or
	// resetting the schema: a wrong key must leave the live database
	// untouched. Legacy plaintext dumps pass through unchanged.
	plainPath, cleanup, err := decryptLocalForRestore(absPath, aadInstanceBackup)
	if err != nil {
		return err
	}
	defer cleanup()
	absPath = plainPath
	term := exec.Command("docker", "exec", "-e", "PGPASSWORD="+password, container,
		"psql", "-U", user, "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-c",
		fmt.Sprintf(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = %s AND pid <> pg_backend_pid();`, pqLiteral(dbName)))
	var termErr strings.Builder
	term.Stderr = &termErr
	_ = term.Run()

	// Dumps from DumpInstanceLocal are plain SQL without DROP/CREATE, so a live
	// Dockfin database already has colliding tables. Recreate public first —
	// in the SAME single transaction as the dump load, so a dump that fails
	// midway rolls the schema reset back instead of leaving a destroyed,
	// half-restored live database.
	cmd := exec.Command("docker", "exec", "-i", "-e", "PGPASSWORD="+password, container,
		"psql", "-U", user, "-d", dbName, "-v", "ON_ERROR_STOP=1", "--single-transaction")
	f, err := os.Open(absPath)
	if err != nil {
		return err
	}
	defer f.Close()
	resetSQL := `DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public; GRANT ALL ON SCHEMA public TO PUBLIC; GRANT ALL ON SCHEMA public TO ` + pgIdent(user) + ";\n"
	cmd.Stdin = io.MultiReader(strings.NewReader(resetSQL), f)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("psql restore: %v %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func pqLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func pgIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// EnforceLocalRetention keeps the newest keepCount dump files; 0 means unlimited.
func EnforceLocalRetention(dataDir string, keepCount int) error {
	if keepCount <= 0 {
		return nil
	}
	dir := InstanceDumpDir(dataDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	type fileInfo struct {
		name string
		mod  time.Time
	}
	var files []fileInfo
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "pg-dump-dockfin-") || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, fileInfo{name: e.Name(), mod: info.ModTime()})
	}
	// Newest first; name (which embeds the timestamp) breaks mtime ties so
	// retention never deletes an arbitrary same-mtime dump.
	sort.Slice(files, func(i, j int) bool {
		if !files[i].mod.Equal(files[j].mod) {
			return files[i].mod.After(files[j].mod)
		}
		return files[i].name > files[j].name
	})
	var firstErr error
	for i := keepCount; i < len(files); i++ {
		if err := os.Remove(filepath.Join(dir, files[i].name)); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
