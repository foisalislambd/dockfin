package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRedactDSN(t *testing.T) {
	err := errors.New("dial failed for postgres://dockfin:TOPSECRETpw@db.example.com/dockfin password=TOPSECRETpw")
	got := redactDSN(err, "postgres://dockfin:TOPSECRETpw@db.example.com:5432/dockfin")
	if strings.Contains(got, "TOPSECRETpw") {
		t.Fatalf("password leaked: %s", got)
	}
	got = redactDSN(err, "host=db.example.com user=dockfin password=TOPSECRETpw")
	if strings.Contains(got, "TOPSECRETpw") {
		t.Fatalf("keyword password leaked: %s", got)
	}
}

func TestTunePoolBounds(t *testing.T) {
	cfg, err := pgxpool.ParseConfig("postgres://dockfin:pw@127.0.0.1:5432/dockfin?pool_max_conns=500")
	if err != nil {
		t.Fatal(err)
	}
	tunePool(cfg)
	if cfg.MaxConns != maxPoolConns || cfg.MinConns < minWarmConns {
		t.Fatalf("pool not bounded: max=%d min=%d", cfg.MaxConns, cfg.MinConns)
	}
	if cfg.ConnConfig.ConnectTimeout != connectTimeout {
		t.Fatalf("connect timeout: %v", cfg.ConnConfig.ConnectTimeout)
	}
	if cfg.ConnConfig.RuntimeParams["lock_timeout"] == "" ||
		cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] == "" {
		t.Fatalf("runtime params: %v", cfg.ConnConfig.RuntimeParams)
	}

	cfg, err = pgxpool.ParseConfig("postgres://dockfin:pw@127.0.0.1:5432/dockfin?pool_max_conns=2&lock_timeout=1s")
	if err != nil {
		t.Fatal(err)
	}
	tunePool(cfg)
	if cfg.MaxConns != minPoolConns {
		t.Fatalf("pool floor: %d", cfg.MaxConns)
	}
	if cfg.ConnConfig.RuntimeParams["lock_timeout"] != "1s" {
		t.Fatalf("operator lock_timeout overridden: %v", cfg.ConnConfig.RuntimeParams)
	}
}

func TestConnectAndMigrateErrorsRedactedAndFast(t *testing.T) {
	start := time.Now()
	_, err := Connect(context.Background(), "postgres://dockfin:TOPSECRETpw@127.0.0.1:1/dockfin?sslmode=disable")
	if err == nil || strings.Contains(err.Error(), "TOPSECRETpw") {
		t.Fatalf("connect error: %v", err)
	}
	if err := Migrate("postgres://dockfin:TOPSECRETpw@127.0.0.1:1/dockfin?sslmode=disable"); err == nil || strings.Contains(err.Error(), "TOPSECRETpw") {
		t.Fatalf("migrate error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("unreachable database took %v to fail", elapsed)
	}
	if _, err := Connect(context.Background(), "postgres://dockfin:TOPSECRETpw@127.0.0.1:5432/dockfin?pool_max_conns=abc"); err == nil || strings.Contains(err.Error(), "TOPSECRETpw") {
		t.Fatalf("parse error: %v", err)
	}
}
