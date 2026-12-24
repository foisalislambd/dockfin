package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/dockfin/dockfin/internal/backup"
	"github.com/dockfin/dockfin/internal/config"
	"github.com/dockfin/dockfin/internal/crypto"
	"github.com/dockfin/dockfin/internal/db"
	"github.com/dockfin/dockfin/internal/httpapi"
	"github.com/dockfin/dockfin/internal/paneltls"
	"github.com/dockfin/dockfin/internal/redact"
	"github.com/dockfin/dockfin/internal/scheduler"
	"github.com/dockfin/dockfin/internal/secrets"
	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/terminal"
	"github.com/dockfin/dockfin/internal/updater"
	"github.com/dockfin/dockfin/internal/version"
	"github.com/dockfin/dockfin/internal/worker"
	"github.com/dockfin/dockfin/internal/ws"
	"github.com/google/uuid"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}
	cmd := os.Args[1]
	if cmd == "-h" || cmd == "--help" || cmd == "help" {
		printUsage()
		return
	}
	if len(os.Args) > 2 {
		fmt.Fprintf(os.Stderr, "dockfin %s takes no arguments\n", cmd)
		printUsage()
		os.Exit(1)
	}
	switch cmd {
	case "version":
		fmt.Println("dockfin", version.Version)
	case "mcp":
		// Stdio bridge to the MCP HTTP endpoint (see mcp_bridge.go).
		if err := runMCPBridge(); err != nil {
			fatal(err)
		}
	case "migrate":
		if err := runMigrate(); err != nil {
			fatal(err)
		}
	case "serve":
		if err := runServe(); err != nil {
			fatal(err)
		}
	case "updater":
		if err := runUpdater(); err != nil {
			fatal(err)
		}
	case "worker":
		// Alias of serve — workers are embedded in the API process (not a separate binary).
		fmt.Fprintln(os.Stderr, "note: 'dockfin worker' is an alias of 'dockfin serve' (workers run in-process)")
		if err := runServe(); err != nil {
			fatal(err)
		}
	default:
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `Dockfin — open-source self-hosted PaaS

Usage:
  dockfin migrate   Run database migrations
  dockfin serve     Start API + embedded workers
  dockfin worker    Alias of serve (workers are not a separate process)
  dockfin updater   Run the auto-update helper (holds docker.sock; panel-only API)
  dockfin mcp       Stdio MCP bridge to DOCKFIN_MCP_URL (default http://127.0.0.1:8000/mcp)
                    using the dfmcp_ token in DOCKFIN_MCP_TOKEN (required)
  dockfin version   Print version
`)
}

func fatal(err error) {
	// DB/SSH errors can embed DSNs with passwords; never log them raw.
	slog.Error(redact.Error(err))
	os.Exit(1)
}

func runMigrate() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	slog.Info("running migrations")
	return db.Migrate(cfg.DatabaseURL)
}

func runServe() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	ctx, cancelWorkers := context.WithCancel(context.Background())
	defer cancelWorkers()
	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		slog.Warn("database not ready, attempting migrate then retry", "err", redact.Error(err))
		if merr := db.Migrate(cfg.DatabaseURL); merr != nil {
			return fmt.Errorf("db connect: %w (migrate: %v)", err, merr)
		}
		pool, err = db.Connect(ctx, cfg.DatabaseURL)
		if err != nil {
			return err
		}
	}
	defer pool.Close()

	if err := db.Migrate(cfg.DatabaseURL); err != nil {
		return err
	}

	olds := cfg.OldMasterKeys()
	box, err := crypto.NewBoxWithOldKeys(cfg.MasterKey, olds...)
	if err != nil {
		return err
	}
	// Backups are encrypted at rest under the same box (old keys stay
	// decrypt-only so pre-rotation backups still restore).
	backup.SetEncryptionBox(box)
	if len(olds) > 0 {
		logger.Warn("master-key rotation: old key(s) configured decrypt-only via DOCKFIN_MASTER_KEY_OLD; drop them once secrets and backups have migrated")
	}
	st := store.New(pool, box)
	st.ResolveRemoteSecrets = func(ctx context.Context, teamID uuid.UUID, resourceType string, resourceID uuid.UUID) (map[string]string, error) {
		mat, err := st.SecretManagerMaterial(ctx, teamID, resourceType, resourceID)
		if err != nil {
			return nil, err
		}
		var meta secrets.Metadata
		var settings secrets.Settings
		_ = json.Unmarshal(mat.Metadata, &meta)
		_ = json.Unmarshal(mat.Settings, &settings)
		return secrets.Fetch(ctx, mat.Provider, mat.Token, meta, settings)
	}
	sshPool := sshx.NewPool()
	defer sshPool.Close()
	hub := ws.NewHub()
	q := worker.NewQueue(st, sshPool, hub, 4)
	q.Start(ctx, 4)
	defer q.Stop()

	sched := scheduler.New(st, sshPool, logger, cfg.DataDir, cfg.DatabaseURL)
	sched.Start(ctx)
	defer sched.Stop()

	termMgr := terminal.NewManager(sshPool, logger)

	api := &httpapi.API{
		Cfg:        cfg,
		Store:      st,
		Queue:      q,
		Hub:        hub,
		Terminals:  termMgr,
		Logger:     logger,
		TaskRunner: sched,
	}
	// Panel HTTPS: Let's Encrypt IP certificate via Traefik (domain
	// when a panel domain is configured). Plain HTTP stays as fallback.
	panelTLS := &paneltls.Manager{
		Dir:        cfg.DataDir,
		Identifier: panelHTTPSIdentifier(cfg, st),
		Enabled:    cfg.HTTPSEnabled,
		Logger:     logger,
	}
	api.PanelTLS = panelTLS
	panelTLS.SyncRoute = api.SyncPanelHTTPSRoute
	panelTLS.RemoveRoute = api.RemovePanelHTTPSRoute
	panelTLS.Load()
	go panelTLS.Run(ctx)
	api.StartJobs(ctx)
	defer api.StopJobs()
	if !cfg.IsDev() && cfg.MetricsToken == "" {
		logger.Warn("DOCKFIN_METRICS_TOKEN is empty; /metrics is denied until a token is set")
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           api.Router(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	go func() {
		logger.Info("dockfin listening", "addr", cfg.HTTPAddr, "version", version.Version)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fatal(err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	// Stop accepting HTTP first, then cancel workers/scheduler: the
	// reverse left the API serving for up to 15s with its deploy
	// queue and scheduler already stopped.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)
	cancelWorkers()
	return err
}

// runUpdater runs the dockfin-updater helper service. It deliberately does
// not load the panel config: no database, no master key — only
// DOCKFIN_UPDATER_TOKEN, DOCKFIN_UPDATER_ADDR (default :8090) and
// DOCKFIN_DIR (compose directory, default /host/dockfin) from the env.
func runUpdater() error {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)
	addr := os.Getenv("DOCKFIN_UPDATER_ADDR")
	if addr == "" {
		addr = updater.DefaultAddr
	}
	dir := os.Getenv("DOCKFIN_DIR")
	if dir == "" {
		dir = updater.DefaultDir
	}
	token := os.Getenv("DOCKFIN_UPDATER_TOKEN")
	if len(token) < updater.MinTokenLength {
		return fmt.Errorf("DOCKFIN_UPDATER_TOKEN must be at least %d characters", updater.MinTokenLength)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	logger.Info("dockfin updater starting", "addr", addr, "dir", dir, "version", version.Version)
	return updater.Run(ctx, addr, token, dir)
}

// panelHTTPSIdentifier picks the certificate name: configured panel
// domain first, then instance public IPv4, then DOCKFIN_PUBLIC_IP.
func panelHTTPSIdentifier(cfg *config.Config, st *store.Store) string {
	if settings, err := st.GetInstanceSettings(context.Background()); err == nil {
		if host := publicURLHost(settings.PublicURL); host != "" && net.ParseIP(host) == nil &&
			host != "localhost" && strings.Contains(host, ".") &&
			!strings.HasSuffix(host, ".sslip.io") && !strings.HasSuffix(host, ".nip.io") {
			return host
		}
		if paneltls.ValidPublicIP(settings.PublicIPv4) {
			return settings.PublicIPv4
		}
	}
	if host := publicURLHost(cfg.PublicURL); host != "" && net.ParseIP(host) == nil &&
		host != "localhost" && strings.Contains(host, ".") &&
		!strings.HasSuffix(host, ".sslip.io") && !strings.HasSuffix(host, ".nip.io") {
		return host
	}
	return cfg.PublicIP
}

func publicURLHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}
