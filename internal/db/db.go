// Package db provides PostgreSQL pool connection and goose migrations.
// Managed application database containers (Postgres/MySQL/Redis on remote hosts)
// live in package database, not here.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/dockfin/dockfin/migrations"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// Pool bounds. pgxpool's defaults scale MaxConns with NumCPU, which on a
// large host can exhaust a stock Postgres (max_connections=100) once a
// second replica starts, while a tiny pool starves the HTTP handlers,
// workers, and scheduler sharing it. Explicit pool_* DSN parameters are
// still honored inside these bounds.
const (
	minPoolConns = 10
	maxPoolConns = 25
	minWarmConns = 2

	connectTimeout = 10 * time.Second
	pingTimeout    = 10 * time.Second
)

func Connect(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %s", redactDSN(err, databaseURL))
	}
	tunePool(cfg)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect database: %s", redactDSN(err, databaseURL))
	}
	// Ping on a bounded context: the caller passes context.Background,
	// and an unreachable database must fail startup in seconds, not
	// after the OS TCP timeout.
	pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %s", redactDSN(err, databaseURL))
	}
	return pool, nil
}

func tunePool(cfg *pgxpool.Config) {
	if cfg.MaxConns < minPoolConns {
		cfg.MaxConns = minPoolConns
	}
	if cfg.MaxConns > maxPoolConns {
		cfg.MaxConns = maxPoolConns
	}
	if cfg.MinConns < minWarmConns {
		cfg.MinConns = minWarmConns
	}
	if cfg.MinConns > cfg.MaxConns {
		cfg.MinConns = cfg.MaxConns
	}
	if cfg.MaxConnLifetime <= 0 || cfg.MaxConnLifetime > time.Hour {
		cfg.MaxConnLifetime = 30 * time.Minute
	}
	if cfg.MaxConnIdleTime <= 0 || cfg.MaxConnIdleTime > 30*time.Minute {
		cfg.MaxConnIdleTime = 5 * time.Minute
	}
	if cfg.HealthCheckPeriod <= 0 || cfg.HealthCheckPeriod > time.Minute {
		cfg.HealthCheckPeriod = 30 * time.Second
	}
	if cfg.ConnConfig.ConnectTimeout <= 0 {
		cfg.ConnConfig.ConnectTimeout = connectTimeout
	}
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	// Defaults only; an operator DSN value always wins. No
	// statement_timeout: bundle export and prune queries may
	// legitimately run long, and killing them mid-flight is worse
	// than the lock/idle-transaction bounds below.
	setDefault := func(key, value string) {
		if _, ok := cfg.ConnConfig.RuntimeParams[key]; !ok {
			cfg.ConnConfig.RuntimeParams[key] = value
		}
	}
	setDefault("application_name", "dockfin")
	setDefault("lock_timeout", "10s")
	setDefault("idle_in_transaction_session_timeout", "60s")
}

// migrateMu serializes Migrate within this process; the goose Postgres
// session locker serializes it across replicas, which matters because
// every serve boot auto-migrates.
var migrateMu sync.Mutex

func Migrate(databaseURL string) error {
	migrateMu.Lock()
	defer migrateMu.Unlock()

	sqlDB, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return fmt.Errorf("open db for migrate: %s", redactDSN(err, databaseURL))
	}
	defer sqlDB.Close()
	// The session locker holds one connection for the advisory lock
	// while migrations run on another.
	sqlDB.SetMaxOpenConns(4)
	sqlDB.SetMaxIdleConns(1)
	sqlDB.SetConnMaxLifetime(5 * time.Minute)

	pingCtx, cancel := context.WithTimeout(context.Background(), pingTimeout)
	err = sqlDB.PingContext(pingCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("ping database for migrate: %s", redactDSN(err, databaseURL))
	}

	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return fmt.Errorf("migrate locker: %w", err)
	}
	// SQL files are embedded at the root of migrations.FS.
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS,
		goose.WithSessionLocker(locker))
	if err != nil {
		return fmt.Errorf("migrate provider: %s", redactDSN(err, databaseURL))
	}
	if _, err := provider.Up(context.Background()); err != nil {
		return fmt.Errorf("migrate up: %s", redactDSN(err, databaseURL))
	}
	return nil
}

// redactDSN strips the DSN password from an error string before it is
// logged or returned. pgx already redacts in its own parse errors; this
// is defense in depth for driver/server errors that echo connection
// details.
func redactDSN(err error, dsn string) string {
	msg := err.Error()
	for _, secret := range dsnPasswords(dsn) {
		if secret != "" {
			msg = strings.ReplaceAll(msg, secret, "[redacted]")
			if escaped := url.QueryEscape(secret); escaped != secret {
				msg = strings.ReplaceAll(msg, escaped, "[redacted]")
			}
		}
	}
	return msg
}

func dsnPasswords(dsn string) []string {
	var out []string
	if u, err := url.Parse(dsn); err == nil && u.User != nil {
		if pw, ok := u.User.Password(); ok {
			out = append(out, pw)
		}
	}
	// Keyword form: password=secret or password='sec ret'.
	for _, field := range strings.Fields(dsn) {
		if strings.HasPrefix(field, "password=") {
			out = append(out, strings.Trim(strings.TrimPrefix(field, "password="), "'"))
		}
	}
	return out
}
