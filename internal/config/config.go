package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

type Config struct {
	Env         string
	HTTPAddr    string
	DatabaseURL string
	MasterKey   string
	// MasterKeyOld holds decrypt-only previous master keys,
	// comma-separated (DOCKFIN_MASTER_KEY_OLD), for key rotation:
	// deploy with the new MasterKey plus the old key(s) here, let
	// secrets/backups re-encrypt or expire, then drop the old key(s).
	MasterKeyOld     string
	CORSOrigins      []string
	PublicURL        string
	DataDir          string
	WebDir           string
	CookieSecure     bool
	SessionTTL       time.Duration
	TraefikImage     string
	CaddyImage       string
	AcmeEmail        string
	BootstrapSelf    bool   // auto-register this VPS as a server on first register
	PublicIP         string // optional override for bootstrap / magic DNS
	BootstrapSSHUser string
	BootstrapSSHPort int
	TrustProxy       bool // honor X-Forwarded-* / RealIP only when true
	// Rate limits are per client IP. Zero disables that bucket.
	RateLimitPerMinute        int
	AuthRateLimitPer15Min     int
	WebhookRateLimitPerMinute int
	// RateLimitStore is "memory" (default) or "postgres". Postgres shares one
	// budget across API replicas. In production an empty metrics token
	// denies /metrics; in development it leaves /metrics public.
	RateLimitStore     string
	MetricsToken       string
	AuditRetentionDays int
	// AllowUnsignedWebhooks skips HMAC when no webhook secret is configured.
	// Never enable on an internet-exposed panel.
	AllowUnsignedWebhooks bool
	// SetupToken, when set, must be presented to create the FIRST
	// account (DOCKFIN_SETUP_TOKEN). It closes the first-register race
	// on a fresh panel reachable before the owner registers. It is
	// irrelevant once any user exists.
	SetupToken string
	// Panel HTTPS: Let's Encrypt IP certificate (shortlived profile)
	// served by Traefik on https://<public-ip>/; plain HTTP :8000
	// stays as fallback. Enabled by default in production.
	HTTPSEnabled     bool
	ACMEDirectoryURL string
}

func Load() (*Config, error) {
	// A missing .env is normal (compose injects real env vars); a
	// present-but-unparseable one must not silently drop production
	// settings back to development defaults.
	if _, err := os.Stat(".env"); err == nil {
		if err := godotenv.Load(); err != nil {
			return nil, fmt.Errorf("load .env: %w", err)
		}
	}

	cfg := &Config{
		Env:              normalizeEnv(getenv("DOCKFIN_ENV", "development")),
		HTTPAddr:         getenv("DOCKFIN_HTTP_ADDR", ":8000"),
		DatabaseURL:      getenv("DOCKFIN_DATABASE_URL", "postgres://dockfin:dockfin@localhost:5432/dockfin?sslmode=disable"),
		MasterKey:        getenv("DOCKFIN_MASTER_KEY", ""),
		PublicURL:        getenv("DOCKFIN_PUBLIC_URL", "http://localhost:8000"),
		DataDir:          getenv("DOCKFIN_DATA_DIR", "./data"),
		WebDir:           getenv("DOCKFIN_WEB_DIR", ""),
		SessionTTL:       7 * 24 * time.Hour,
		TraefikImage:     getenv("DOCKFIN_TRAEFIK_IMAGE", "traefik:v3.6"),
		CaddyImage:       getenv("DOCKFIN_CADDY_IMAGE", "lucaslorentz/caddy-docker-proxy:2.9-alpine"),
		AcmeEmail:        getenv("DOCKFIN_ACME_EMAIL", "admin@sslip.io"),
		PublicIP:         strings.TrimSpace(getenv("DOCKFIN_PUBLIC_IP", "")),
		BootstrapSSHUser: getenv("DOCKFIN_BOOTSTRAP_SSH_USER", "root"),
		BootstrapSSHPort: 22,
	}
	cfg.BootstrapSelf = parseBool(getenv("DOCKFIN_BOOTSTRAP_SELF", "1"), true)
	cfg.ACMEDirectoryURL = strings.TrimSpace(getenv("DOCKFIN_ACME_DIRECTORY", ""))
	if v := strings.TrimSpace(os.Getenv("DOCKFIN_HTTPS_ENABLED")); v != "" {
		cfg.HTTPSEnabled = parseBool(v, false)
	} else {
		cfg.HTTPSEnabled = cfg.Env == "production"
	}
	cfg.TrustProxy = parseBool(getenv("DOCKFIN_TRUST_PROXY", "0"), false)
	cfg.AllowUnsignedWebhooks = parseBool(getenv("DOCKFIN_ALLOW_UNSIGNED_WEBHOOKS", "0"), false)
	cfg.RateLimitPerMinute = parseNonNegInt(getenv("DOCKFIN_RATE_LIMIT_PER_MINUTE", "600"), 600, 1_000_000)
	cfg.AuthRateLimitPer15Min = parseNonNegInt(getenv("DOCKFIN_AUTH_RATE_LIMIT_PER_15M", "30"), 30, 1_000_000)
	cfg.WebhookRateLimitPerMinute = parseNonNegInt(getenv("DOCKFIN_WEBHOOK_RATE_LIMIT_PER_MINUTE", "120"), 120, 1_000_000)
	cfg.RateLimitStore = strings.ToLower(strings.TrimSpace(getenv("DOCKFIN_RATE_LIMIT_STORE", "memory")))
	if cfg.RateLimitStore != "memory" && cfg.RateLimitStore != "postgres" {
		// A typo must not silently fall back to per-replica limits.
		return nil, fmt.Errorf("DOCKFIN_RATE_LIMIT_STORE must be memory or postgres")
	}
	cfg.MasterKeyOld = strings.TrimSpace(os.Getenv("DOCKFIN_MASTER_KEY_OLD"))
	cfg.MetricsToken = strings.TrimSpace(os.Getenv("DOCKFIN_METRICS_TOKEN"))
	cfg.SetupToken = strings.TrimSpace(os.Getenv("DOCKFIN_SETUP_TOKEN"))
	cfg.AuditRetentionDays = parseNonNegInt(getenv("DOCKFIN_AUDIT_RETENTION_DAYS", "90"), 90, 36_500)
	if p := strings.TrimSpace(getenv("DOCKFIN_BOOTSTRAP_SSH_PORT", "")); p != "" {
		if n, err := strconv.Atoi(p); err == nil && n >= 1 && n <= 65535 {
			cfg.BootstrapSSHPort = n
		}
	}

	origins := getenv("DOCKFIN_CORS_ORIGINS", "http://localhost:5173")
	seenOrigin := map[string]bool{}
	addOrigin := func(o string) {
		o = strings.TrimRight(strings.TrimSpace(o), "/")
		if o != "" && !seenOrigin[strings.ToLower(o)] {
			seenOrigin[strings.ToLower(o)] = true
			cfg.CORSOrigins = append(cfg.CORSOrigins, o)
		}
	}
	for _, o := range strings.Split(origins, ",") {
		o = strings.TrimSpace(o)
		if o == "" {
			continue
		}
		if err := validateOrigin(o); err != nil {
			return nil, err
		}
		addOrigin(o)
	}
	if cfg.PublicURL != "" {
		addOrigin(cfg.PublicURL)
	}

	// Secure cookies only over HTTPS. HTTP VPS IPs (http://x.x.x.x:8000) must not set Secure.
	// But an https public URL always gets Secure cookies: an explicit
	// DOCKFIN_COOKIE_SECURE=0 copied from .env.example must not let the
	// session cookie leak over a plain-http downgrade.
	httpsPublic := strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.PublicURL)), "https://")
	switch strings.ToLower(strings.TrimSpace(getenv("DOCKFIN_COOKIE_SECURE", ""))) {
	case "1", "true", "yes":
		cfg.CookieSecure = true
	case "0", "false", "no":
		cfg.CookieSecure = httpsPublic
	default:
		cfg.CookieSecure = httpsPublic
	}

	if err := validatePublicURL(cfg.PublicURL); err != nil {
		return nil, err
	}
	if _, port, err := net.SplitHostPort(cfg.HTTPAddr); err != nil {
		return nil, fmt.Errorf("DOCKFIN_HTTP_ADDR must be host:port")
	} else if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return nil, fmt.Errorf("DOCKFIN_HTTP_ADDR port is invalid")
	}
	if len(cfg.MasterKey) < 32 {
		return nil, fmt.Errorf("DOCKFIN_MASTER_KEY must be at least 32 characters")
	}
	for _, old := range cfg.OldMasterKeys() {
		if len(old) < 32 {
			return nil, fmt.Errorf("DOCKFIN_MASTER_KEY_OLD entries must be at least 32 characters")
		}
		if !cfg.IsDev() && isInsecureMasterKey(old) {
			return nil, fmt.Errorf("DOCKFIN_MASTER_KEY_OLD contains a documented example value; set unique secrets in production")
		}
	}
	if !cfg.IsDev() {
		if isInsecureMasterKey(cfg.MasterKey) {
			return nil, fmt.Errorf("DOCKFIN_MASTER_KEY is a documented example value; set a unique secret in production")
		}
		if strings.TrimSpace(os.Getenv("DOCKFIN_DATABASE_URL")) == "" {
			// Never fall back to the built-in localhost DSN with its
			// well-known dockfin:dockfin credentials in production.
			return nil, fmt.Errorf("DOCKFIN_DATABASE_URL must be set in production")
		}
		if err := validateDatabaseTLS(cfg.DatabaseURL); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

// normalizeEnv folds case/whitespace and common aliases so that
// "Production" or " prod " cannot slip past the production checks, and
// "Development" still counts as development. Anything else is kept
// as-is (lowercased) and therefore treated as production by IsDev.
func normalizeEnv(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "dev", "development":
		return "development"
	case "prod", "production":
		return "production"
	default:
		return strings.ToLower(strings.TrimSpace(v))
	}
}

func validatePublicURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	scheme := ""
	if err == nil {
		scheme = strings.ToLower(u.Scheme)
	}
	if err != nil || (scheme != "http" && scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("DOCKFIN_PUBLIC_URL must be an absolute http or https URL")
	}
	return nil
}

func validateOrigin(o string) error {
	if o == "*" {
		// Kept for compatibility; the CORS handler never reflects an
		// arbitrary Origin for credentialed requests.
		return nil
	}
	u, err := url.Parse(o)
	scheme := ""
	if err == nil {
		scheme = strings.ToLower(u.Scheme)
	}
	if err != nil || (scheme != "http" && scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") {
		return fmt.Errorf("DOCKFIN_CORS_ORIGINS entries must be http(s) origins")
	}
	return nil
}

// validateDatabaseTLS refuses a URL-form DSN that would send credentials
// and user data to a public Postgres host without TLS. Loopback,
// private, CGNAT, and single-label hosts (the compose "postgres"
// service) may use sslmode=disable on the operator's own network.
// Keyword-form DSNs are left to pgx defaults.
func validateDatabaseTLS(dsn string) error {
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || host == "localhost" || !strings.Contains(host, ".") {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() {
			return nil
		}
		if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1]&0xc0 == 0x40 {
			return nil
		}
	}
	switch strings.ToLower(u.Query().Get("sslmode")) {
	case "require", "verify-ca", "verify-full":
		return nil
	default:
		return fmt.Errorf("DOCKFIN_DATABASE_URL to a public host must set sslmode=require (or verify-ca/verify-full)")
	}
}

func isInsecureMasterKey(key string) bool {
	trimmed := strings.TrimSpace(key)
	lower := strings.ToLower(trimmed)
	switch lower {
	case "change-me-to-a-32-byte-secret-key!!",
		"this-is-a-32-byte-test-master-key!":
		return true
	}
	for _, marker := range []string{
		"change-me", "change_me", "replace-me", "replace_me",
		"example", "placeholder", "your-secret", "your_secret",
		"test-master-key", "dev-master-key", "insecure",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	// A repeated or near-repeated pattern ("aaaa...", "abcdabcd...")
	// has nowhere near 32 characters of entropy, and the Box KDF is a
	// single SHA-256, so reject it outside development.
	distinct := map[rune]bool{}
	for _, r := range trimmed {
		distinct[r] = true
	}
	return len(distinct) < 8
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// parseNonNegInt parses a non-negative decimal, clamping to max. The
// clamp matters: an overflowing value used to wrap negative, which the
// rate limiter reads as "disabled" and audit retention as a huge/odd
// window.
func parseNonNegInt(v string, def, max int) int {
	v = strings.TrimSpace(v)
	if v == "" {
		return def
	}
	n := 0
	for _, r := range v {
		if r < '0' || r > '9' {
			return def
		}
		n = n*10 + int(r-'0')
		if n > max {
			return max
		}
	}
	return n
}

func parseBool(v string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return def
	}
}

func (c *Config) IsDev() bool { return c.Env == "development" }

// OldMasterKeys splits MasterKeyOld into its non-empty, trimmed
// decrypt-only keys.
func (c *Config) OldMasterKeys() []string {
	var olds []string
	for _, k := range strings.Split(c.MasterKeyOld, ",") {
		if k = strings.TrimSpace(k); k != "" {
			olds = append(olds, k)
		}
	}
	return olds
}
