package config_test

import (
	"testing"

	"github.com/dockfin/dockfin/internal/config"
)

func TestRejectsExampleMasterKeyInProduction(t *testing.T) {
	t.Setenv("DOCKFIN_ENV", "production")
	t.Setenv("DOCKFIN_MASTER_KEY", "change-me-to-a-32-byte-secret-key!!")
	t.Setenv("DOCKFIN_DATABASE_URL", "postgres://dockfin:dockfin@localhost:5432/dockfin?sslmode=disable")
	if _, err := config.Load(); err == nil {
		t.Fatal("expected error for example master key")
	}
}

func TestAllowsExampleMasterKeyInDevelopment(t *testing.T) {
	t.Setenv("DOCKFIN_ENV", "development")
	t.Setenv("DOCKFIN_MASTER_KEY", "change-me-to-a-32-byte-secret-key!!")
	t.Setenv("DOCKFIN_DATABASE_URL", "postgres://dockfin:dockfin@localhost:5432/dockfin?sslmode=disable")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AllowUnsignedWebhooks {
		t.Fatal("unsigned webhooks must stay off by default")
	}
}

// setBaseEnv pins every variable Load reads so ambient env cannot leak in.
func setBaseEnv(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		"DOCKFIN_ENV":                "production",
		"DOCKFIN_HTTP_ADDR":          ":8000",
		"DOCKFIN_DATABASE_URL":       "postgres://dockfin:s3cret@postgres:5432/dockfin?sslmode=disable",
		"DOCKFIN_MASTER_KEY":         "kX9$mQ2!vR8#zL5&pW7@nB4*tY6^hJ3%fD1",
		"DOCKFIN_MASTER_KEY_OLD":     "",
		"DOCKFIN_PUBLIC_URL":         "https://panel.example.com",
		"DOCKFIN_CORS_ORIGINS":       "https://panel.example.com",
		"DOCKFIN_COOKIE_SECURE":      "",
		"DOCKFIN_RATE_LIMIT_STORE":   "memory",
		"DOCKFIN_BOOTSTRAP_SSH_PORT": "",
	} {
		t.Setenv(k, v)
	}
}

func TestProductionRejectsWeakMasterKeys(t *testing.T) {
	for _, key := range []string{
		"CHANGE-ME-TO-A-32-BYTE-SECRET-KEY!!",
		"please-change-me-this-is-long-enough!!",
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"abcdabcdabcdabcdabcdabcdabcdabcd",
		"example-master-key-value-1234567890",
	} {
		setBaseEnv(t)
		t.Setenv("DOCKFIN_MASTER_KEY", key)
		if _, err := config.Load(); err == nil {
			t.Fatalf("weak master key accepted: %q", key)
		}
	}
	setBaseEnv(t)
	t.Setenv("DOCKFIN_ENV", " Production ")
	t.Setenv("DOCKFIN_MASTER_KEY", "change-me-to-a-32-byte-secret-key!!")
	if _, err := config.Load(); err == nil {
		t.Fatal("example key accepted with padded/capitalized production env")
	}
}

func TestProductionConfigValidation(t *testing.T) {
	setBaseEnv(t)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Env != "production" || !cfg.CookieSecure {
		t.Fatalf("cfg env=%q cookieSecure=%v", cfg.Env, cfg.CookieSecure)
	}
	if len(cfg.CORSOrigins) != 1 {
		t.Fatalf("CORS origins not deduped: %v", cfg.CORSOrigins)
	}

	setBaseEnv(t)
	t.Setenv("DOCKFIN_COOKIE_SECURE", "0") // copied from .env.example
	cfg, err = config.Load()
	if err != nil || !cfg.CookieSecure {
		t.Fatalf("https public URL must force Secure cookie: %+v %v", cfg, err)
	}

	for name, kv := range map[string][2]string{
		"javascript public url": {"DOCKFIN_PUBLIC_URL", "javascript://panel.example.com"},
		"userinfo public url":   {"DOCKFIN_PUBLIC_URL", "https://user:pass@panel.example.com"},
		"missing database url":  {"DOCKFIN_DATABASE_URL", ""},
		"public db no tls":      {"DOCKFIN_DATABASE_URL", "postgres://dockfin:s3cret@db.example.com:5432/dockfin?sslmode=disable"},
		"public db prefer":      {"DOCKFIN_DATABASE_URL", "postgres://dockfin:s3cret@db.example.com:5432/dockfin"},
		"rate store typo":       {"DOCKFIN_RATE_LIMIT_STORE", "postgress"},
		"bad cors origin":       {"DOCKFIN_CORS_ORIGINS", "panel.example.com"},
		"cors origin path":      {"DOCKFIN_CORS_ORIGINS", "https://panel.example.com/app"},
		"bad http addr":         {"DOCKFIN_HTTP_ADDR", "8000"},
		"bad http port":         {"DOCKFIN_HTTP_ADDR", ":99999"},
	} {
		setBaseEnv(t)
		t.Setenv(kv[0], kv[1])
		if _, err := config.Load(); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}

	setBaseEnv(t)
	t.Setenv("DOCKFIN_DATABASE_URL", "postgres://dockfin:s3cret@db.example.com:5432/dockfin?sslmode=verify-full")
	if _, err := config.Load(); err != nil {
		t.Fatalf("public db with verify-full rejected: %v", err)
	}
}

func TestSetupTokenFromEnv(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("DOCKFIN_SETUP_TOKEN", "  s3cret-setup-token  ")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SetupToken != "s3cret-setup-token" {
		t.Fatalf("setup token not trimmed/loaded: %q", cfg.SetupToken)
	}
	setBaseEnv(t)
	t.Setenv("DOCKFIN_SETUP_TOKEN", "")
	cfg, err = config.Load()
	if err != nil || cfg.SetupToken != "" {
		t.Fatalf("empty setup token: %+v %v", cfg, err)
	}
}

func TestMasterKeyOldValidation(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("DOCKFIN_MASTER_KEY_OLD", "  aB3$xY9!qW7#eR5&tY2*uI8(oP4)sD6-fG , hJ1%kL3^mN5&bV7*cX9(zA2)sD4-fG6+hJ8 ,")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if olds := cfg.OldMasterKeys(); len(olds) != 2 || olds[0] != "aB3$xY9!qW7#eR5&tY2*uI8(oP4)sD6-fG" {
		t.Fatalf("old keys not split/trimmed: %q", olds)
	}

	for name, old := range map[string]string{
		"short entry":   "too-short",
		"one short":     "aB3$xY9!qW7#eR5&tY2*uI8(oP4)sD6-fG,short",
		"example value": "change-me-to-a-32-byte-secret-key!!",
		"repeated":      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	} {
		setBaseEnv(t)
		t.Setenv("DOCKFIN_MASTER_KEY_OLD", old)
		if _, err := config.Load(); err == nil {
			t.Fatalf("%s old key accepted in production", name)
		}
	}

	setBaseEnv(t)
	t.Setenv("DOCKFIN_MASTER_KEY_OLD", "")
	cfg, err = config.Load()
	if err != nil || len(cfg.OldMasterKeys()) != 0 {
		t.Fatalf("empty old keys: %+v %v", cfg, err)
	}
}

func TestNumericConfigClampsAndPort(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("DOCKFIN_RATE_LIMIT_PER_MINUTE", "99999999999999999999999999")
	t.Setenv("DOCKFIN_AUDIT_RETENTION_DAYS", "99999999999999999999999999")
	t.Setenv("DOCKFIN_BOOTSTRAP_SSH_PORT", "99999")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RateLimitPerMinute <= 0 || cfg.AuditRetentionDays <= 0 {
		t.Fatalf("overflow wrapped: rate=%d retention=%d", cfg.RateLimitPerMinute, cfg.AuditRetentionDays)
	}
	if cfg.BootstrapSSHPort != 22 {
		t.Fatalf("out-of-range ssh port kept: %d", cfg.BootstrapSSHPort)
	}
	setBaseEnv(t)
	t.Setenv("DOCKFIN_BOOTSTRAP_SSH_PORT", "2222")
	cfg, err = config.Load()
	if err != nil || cfg.BootstrapSSHPort != 2222 {
		t.Fatalf("ssh port: %+v %v", cfg, err)
	}
}
