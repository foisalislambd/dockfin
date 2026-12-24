package backup

import (
	"bytes"
	"fmt"
	"strings"
)

// ValidateDumpFormat checks that the head of an uploaded dump matches
// the format RestoreDatabase will dispatch to for engine+filename, so
// a wrong file (an HTML error page, another engine's dump, a tarball
// renamed .sql) is rejected at import instead of failing — or worse,
// partially applying — at restore time. head should be the first
// bytes of the file (64 KiB is plenty); only magic/text shape is
// checked, the restore tool remains the authority on full validity.
func ValidateDumpFormat(engine, filename string, head []byte) error {
	if len(head) == 0 {
		return fmt.Errorf("uploaded file is empty")
	}
	// Dockfin-encrypted backups (DFBK stream) are accepted for any
	// engine; decryption authenticates them before restore.
	if bytes.HasPrefix(head, []byte("DFBK")) {
		return nil
	}
	lower := strings.ToLower(filename)
	switch engine {
	case "postgresql":
		if PostgresCustomFormat(filename) {
			if !bytes.HasPrefix(head, []byte("PGDMP")) {
				return fmt.Errorf("not a PostgreSQL custom-format dump (missing PGDMP header); use a .sql file for plain SQL")
			}
			return nil
		}
		if strings.HasSuffix(lower, ".sql") {
			return validateSQLText(head, "PostgreSQL")
		}
		return fmt.Errorf("PostgreSQL import expects a .dump/.backup/.pgdump (pg_dump -Fc) or .sql file")
	case "mysql", "mariadb":
		if !strings.HasSuffix(lower, ".sql") {
			return fmt.Errorf("MySQL/MariaDB import expects a .sql dump")
		}
		return validateSQLText(head, "MySQL/MariaDB")
	case "redis", "keydb":
		return validateRedisDump(filename, head)
	case "dragonfly":
		if strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") {
			return validateGzip(head)
		}
		return validateRedisDump(filename, head)
	case "mongodb":
		// mongodump --archive magic number 0x8199e26d, little-endian.
		if bytes.HasPrefix(head, []byte{0x6d, 0xe2, 0x99, 0x81}) {
			return nil
		}
		return fmt.Errorf("not a mongodump archive (missing archive header); create one with mongodump --archive")
	case "clickhouse", "sqlite":
		if strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") {
			return validateGzip(head)
		}
		return fmt.Errorf("%s import expects a .tar.gz data-directory archive", engine)
	default:
		return fmt.Errorf("import does not support engine %q", engine)
	}
}

func validateGzip(head []byte) error {
	if len(head) < 3 || head[0] != 0x1f || head[1] != 0x8b || head[2] != 0x08 {
		return fmt.Errorf("not a gzip archive")
	}
	return nil
}

func validateRedisDump(filename string, head []byte) error {
	lower := strings.ToLower(filename)
	switch {
	case strings.HasSuffix(lower, ".rdb"):
		if !bytes.HasPrefix(head, []byte("REDIS")) {
			return fmt.Errorf("not a Redis RDB file (missing REDIS header)")
		}
		return nil
	case strings.HasSuffix(lower, ".aof"):
		trimmed := bytes.TrimSpace(head)
		if len(trimmed) == 0 || (trimmed[0] != '*' && trimmed[0] != '#') {
			return fmt.Errorf("not a Redis AOF file")
		}
		return nil
	default:
		return fmt.Errorf("Redis/KeyDB import expects a .rdb or .aof file")
	}
}

func validateSQLText(head []byte, label string) error {
	if bytes.IndexByte(head, 0) >= 0 {
		return fmt.Errorf("not a plain-text %s SQL dump (binary content)", label)
	}
	// Reject obvious non-SQL payloads (HTML/JSON error pages saved as
	// .sql) while accepting dumps that start with comments, SET, or
	// any DDL/DML keyword.
	text := strings.ToLower(string(head))
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "<") || strings.HasPrefix(trimmed, "{") {
		return fmt.Errorf("not a %s SQL dump (looks like HTML/JSON)", label)
	}
	for _, kw := range []string{
		"--", "/*", "create ", "insert ", "copy ", "set ", "alter ",
		"drop ", "begin", "use ", "lock tables", "pragma", "\\connect",
		"pg_dump", "mysqldump", "mariadb dump",
	} {
		if strings.Contains(text, kw) {
			return nil
		}
	}
	return fmt.Errorf("not a recognisable %s SQL dump", label)
}
