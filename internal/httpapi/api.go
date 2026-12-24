package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dockfin/dockfin/internal/config"
	"github.com/dockfin/dockfin/internal/paneltls"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/terminal"
	"github.com/dockfin/dockfin/internal/version"
	"github.com/dockfin/dockfin/internal/worker"
	"github.com/dockfin/dockfin/internal/ws"
	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/google/uuid"
)

type ctxKey string

const (
	ctxUser    ctxKey = "user"
	ctxSession ctxKey = "session"
	ctxTeamID  ctxKey = "team_id"
	ctxRole    ctxKey = "role"
)

type API struct {
	Cfg        *config.Config
	Store      *store.Store
	Queue      *worker.Queue
	Hub        *ws.Hub
	Terminals  *terminal.Manager
	SSH        interface{ Close() } // *sshx.Pool
	Logger     *slog.Logger
	TaskRunner TaskRunner
	PanelTLS   *paneltls.Manager

	limiter     *requestLimiter
	policy      RatePolicy
	policySet   bool
	httpMetrics *httpMetrics
	openAPIJSON []byte
	openAPIYAML []byte
	openAPIOps  []documentedOp
	maintOnce   sync.Once
	jobCancel   context.CancelFunc
}

// TaskRunner runs scheduled tasks on demand (wired to the scheduler runner).
type TaskRunner interface {
	ExecuteTaskNow(ctx context.Context, t store.ScheduledTaskRow, execID uuid.UUID)
}

func (a *API) Router() http.Handler {
	a.startMaintenance()
	r := chi.NewRouter()
	r.Use(chimw.RequestID)
	r.Use(securityHeaders)
	// RealIP only when explicitly trusted — otherwise clients can spoof
	// X-Forwarded-For and bypass login rate limits / API IP allowlists.
	if a.Cfg != nil && a.Cfg.TrustProxy {
		//lint:ignore SA1019 RealIP is gated on DOCKFIN_TRUST_PROXY so a client cannot spoof it.
		r.Use(chimw.RealIP)
	}
	r.Use(recoverJSON(a.Logger))
	r.Use(a.observe)
	r.Use(a.rateLimit)
	r.Use(cors.Handler(cors.Options{
		AllowOriginFunc:  a.corsAllowOrigin,
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-Team-ID"},
		AllowCredentials: true,
		MaxAge:           300,
	}))
	r.Use(a.csrfOriginCheck)

	// MCP Streamable HTTP endpoint (dedicated dfmcp_ token auth, gated by
	// the IsMCPServerEnabled instance setting). Stateless: POST only.
	r.Post("/mcp", a.handleMCPRoot)
	r.Get("/mcp", a.handleMCPRootMethodNotAllowed)
	r.Delete("/mcp", a.handleMCPRootMethodNotAllowed)

	r.Get("/health", a.handleHealth)
	r.Get("/ready", a.handleReady)
	r.Get("/api/v1/version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"version": version.Version,
			"name":    "Dockfin",
			"license": "MIT",
		})
	})

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", a.handleRegister)
		r.Get("/auth/registration", a.handleRegistrationStatus)
		r.Post("/auth/login", a.handleLogin)
		r.Post("/auth/login/2fa", a.handleLogin2FA)
		r.Post("/auth/forgot-password", a.handleForgotPassword)
		r.Post("/auth/reset-password", a.handleResetPassword)
		r.With(a.requireAuth, a.requireSession).Post("/auth/logout", a.handleLogout)
		r.With(a.requireAuth).Get("/auth/me", a.handleMe)
		r.With(a.requireAuth, a.requireSession).Post("/auth/switch-team", a.handleSwitchTeam)
		r.With(a.requireAuth, a.requireSession).Post("/auth/2fa/setup", a.handleTOTPSetup)
		r.With(a.requireAuth, a.requireSession).Post("/auth/2fa/enable", a.handleTOTPEnable)
		r.With(a.requireAuth, a.requireSession).Post("/auth/2fa/disable", a.handleTOTPDisable)
		r.With(a.requireAuth, a.requireSession).Get("/auth/2fa/status", a.handleTOTPStatus)
		r.With(a.requireAuth, a.requireSession).Post("/auth/step-up", a.handleStepUp)
		r.With(a.requireAuth, a.requireSession).Get("/auth/passkeys", a.handleListPasskeys)
		r.With(a.requireAuth, a.requireSession, a.requireStepUpMiddleware).Post("/auth/passkeys/register/begin", a.handlePasskeyRegisterBegin)
		r.With(a.requireAuth, a.requireSession, a.requireStepUpMiddleware).Post("/auth/passkeys/register/finish", a.handlePasskeyRegisterFinish)
		r.With(a.requireAuth, a.requireSession, a.requireStepUpMiddleware).Patch("/auth/passkeys/{passkeyID}", a.handleRenamePasskey)
		r.With(a.requireAuth, a.requireSession, a.requireStepUpMiddleware).Delete("/auth/passkeys/{passkeyID}", a.handleDeletePasskey)

		// Public OAuth login endpoints (no session cookie yet).
		r.Get("/auth/oauth/providers", a.handleOauthProviders)
		r.Get("/auth/oauth/{provider}/start", a.handleOauthStart)
		r.Get("/auth/oauth/{provider}/callback", a.handleOauthCallback)

		// Public ingress endpoints (no session cookie)
		r.Post("/webhooks/git/{appID}", a.handleGitWebhook)
		r.Post("/webhooks/gitlab/system", a.handleGitLabSystemHook)
		r.Get("/auth/passkeys/enabled", a.handlePasskeysEnabled)
		r.Post("/auth/passkeys/login/begin", a.handlePasskeyLoginBegin)
		r.Post("/auth/passkeys/login/finish", a.handlePasskeyLoginFinish)
		r.Get("/webhooks/github/app/callback", a.handleGitHubAppCallback)
		r.Get("/webhooks/github/app/manifest", a.handleGitHubAppManifestCallback)
		r.Post("/webhooks/github/app/events", a.handleGitHubAppEvents)
		r.Post("/sentinel/metrics", a.handleSentinelMetrics)
		r.Post("/sentinel/traffic", a.handleSentinelTraffic)

		// Coolify-compatible deploy webhook (auth via Bearer API token or resource secret)
		r.Get("/deploy", a.handleDeployByUUID)
		r.Post("/deploy", a.handleDeployByUUID)
		r.Get("/webhooks/deploy/services/{serviceID}", a.handleServiceDeployWebhook)
		r.Post("/webhooks/deploy/services/{serviceID}", a.handleServiceDeployWebhook)

		r.Get("/invitations/preview", a.handlePreviewInvitation)

		r.Group(func(r chi.Router) {
			r.Use(a.requireAuth)
			r.Use(a.enforceAPITokenPolicy)
			r.Use(a.requireTeam)
			r.Use(a.enforceProjectACL)
			r.Use(a.auditMutations)
			r.Use(timeoutExceptSSE(120 * time.Second))

			r.Get("/teams", a.handleListTeams)
			r.Post("/teams", a.handleCreateTeam)

			r.Get("/team/members", a.handleListTeamMembers)
			r.Get("/team/members/{userID}/projects", a.handleGetMemberProjects)
			r.Put("/team/members/{userID}/projects", a.handlePutMemberProjects)
			r.Patch("/team/members/{userID}", a.handleUpdateTeamMemberRole)
			r.Delete("/team/members/{userID}", a.handleRemoveTeamMember)
			r.Get("/team/invitations", a.handleListInvitations)
			r.Post("/team/invitations", a.handleCreateInvitation)
			r.Delete("/team/invitations/{inviteID}", a.handleDeleteInvitation)
			r.Post("/team/invitations/accept", a.handleAcceptInvitation)

			r.Route("/api-tokens", func(r chi.Router) {
				r.Get("/", a.handleListApiTokens)
				// Minting/rolling tokens needs a browser session so a leaked
				// write token cannot create fresh credentials for itself.
				r.With(a.requireSession, a.requireStepUpMiddleware).Post("/", a.handleCreateApiToken)
				r.With(a.requireSession, a.requireStepUpMiddleware).Patch("/{tokenID}", a.handlePatchApiToken)
				r.With(a.requireSession, a.requireStepUpMiddleware).Post("/{tokenID}/roll", a.handleRollApiToken)
				r.With(a.requireSession, a.requireStepUpMiddleware).Delete("/{tokenID}", a.handleDeleteApiToken)
			})

			r.Route("/private-keys", func(r chi.Router) {
				r.Get("/", a.handleListKeys)
				r.Post("/", a.handleCreateKey)
				r.Post("/generate", a.handleGenerateKey)
				r.Post("/cleanup-unused", a.handleCleanupUnusedKeys)
				r.Get("/{keyID}", a.handleGetKey)
				r.Patch("/{keyID}", a.handleUpdateKey)
				r.Delete("/{keyID}", a.handleDeleteKey)
			})

			r.Route("/cloud-tokens", func(r chi.Router) {
				r.Get("/", a.handleListCloudTokens)
				r.Post("/", a.handleCreateCloudToken)
				r.Get("/{tokenID}", a.handleGetCloudToken)
				r.Patch("/{tokenID}", a.handleUpdateCloudToken)
				r.Delete("/{tokenID}", a.handleDeleteCloudToken)
				r.Post("/{tokenID}/validate", a.handleValidateCloudToken)
				r.Get("/{tokenID}/hostinger", a.handleHostingerOptions)
				r.With(a.requireAdmin).Post("/{tokenID}/hostinger/link", a.handleHostingerLink)
				r.With(a.requireAdmin).Post("/{tokenID}/hostinger/purchase", a.handleHostingerPurchase)
				r.Post("/{tokenID}/dns-zones/sync", a.handleSyncDNSZones)
				r.Get("/{tokenID}/defaults", a.handleCloudProviderDefaults)
				r.With(a.requireAdmin).Post("/{tokenID}/provision", a.handleProvisionServer)
			})

			r.Route("/integration-tokens", func(r chi.Router) {
				r.Get("/", a.handleListIntegrationTokens)
				r.Post("/", a.handleCreateIntegrationToken)
				r.Patch("/{tokenID}", a.handleUpdateIntegrationToken)
				r.Delete("/{tokenID}", a.handleDeleteIntegrationToken)
				r.Post("/{tokenID}/validate", a.handleValidateIntegrationToken)
				r.Post("/{tokenID}/keys", a.handleIntegrationTokenKeys)
			})

			r.Route("/secret-manager", func(r chi.Router) {
				r.Get("/", a.handleGetSecretManagerLink)
				r.Put("/", a.handlePutSecretManagerLink)
				r.Delete("/", a.handleDeleteSecretManagerLink)
				r.Post("/import", a.handleImportSecretManager)
			})

			r.Route("/cloud-init-scripts", func(r chi.Router) {
				r.Get("/", a.handleListCloudInitScripts)
				r.Post("/", a.handleCreateCloudInitScript)
				r.Get("/{scriptID}", a.handleGetCloudInitScript)
				r.Patch("/{scriptID}", a.handleUpdateCloudInitScript)
				r.Delete("/{scriptID}", a.handleDeleteCloudInitScript)
			})

			r.Get("/fleet/metrics", a.handleFleetMetrics)
			r.Get("/jobs", a.handleListJobs)
			r.Get("/jobs/{jobID}", a.handleGetJob)
			r.Post("/jobs/{jobID}/cancel", a.handleCancelJob)
			r.Get("/deletions", a.handleListDeletions)
			r.Post("/deletions/retry", a.handleRetryDeletion)
			r.Post("/deletions/forget", a.handleForgetDeletion)
			r.Get("/image-scans", a.handleListImageScans)
			r.Get("/image-scans/{scanID}", a.handleGetImageScan)
			r.Post("/image-scans/{scanID}/candidates", a.handleImageCandidates)
			r.Post("/image-scans/ignores", a.handleIgnoreVuln)
			r.Delete("/image-scans/ignores/{vulnID}", a.handleDeleteVulnIgnore)
			r.Get("/settings/image-scanning", a.handleImageScanPolicy)
			r.With(a.requireSession, a.requireStepUpMiddleware).Put("/settings/image-scanning", a.handlePutImageScanPolicy)
			r.Post("/server-bundles", a.handleImportBundle)
			r.Post("/git/scan", a.handleGitScan)
			r.Get("/gitlab/system-hooks", a.handleListGitLabSystemHooks)
			r.Post("/gitlab/system-hooks", a.handleCreateGitLabSystemHook)
			r.Delete("/gitlab/system-hooks/{hookID}", a.handleDeleteGitLabSystemHook)
			r.Get("/settings/passkeys", a.handlePasskeysEnabled)
			r.With(a.requireSession, a.requireStepUpMiddleware).Put("/settings/passkeys", a.handlePutPasskeysEnabled)
			r.Post("/server-imports", a.handleImportServer)

			r.Route("/servers", func(r chi.Router) {
				r.Get("/", a.handleListServers)
				r.Post("/", a.handleCreateServer)
				r.Post("/bootstrap-self", a.handleBootstrapSelf)
				r.With(a.requireAdmin).Post("/provision", a.handleProvisionServer)
				r.Get("/{serverID}", a.handleGetServer)
				r.With(a.requireSession).Post("/{serverID}/transfer", a.handleTransferServer)
				r.Get("/{serverID}/export", a.handleExportServer)
				r.Post("/{serverID}/bundle", a.handleExportBundle)
				r.With(a.requireAdmin).Delete("/{serverID}", a.handleDeleteServer)
				r.Patch("/{serverID}/settings", a.handlePatchServerSettings)
				r.Post("/{serverID}/destinations", a.handleCreateDestination)
				r.Post("/{serverID}/terminal", a.handleCreateTerminal)
				r.Post("/{serverID}/validate", a.handleValidateServer)
				r.Post("/{serverID}/proxy/start", a.handleStartProxy)
				r.Post("/{serverID}/proxy/stop", a.handleStopProxy)
				r.Get("/{serverID}/proxy/logs", a.handleProxyLogs)
				r.Get("/{serverID}/proxy/dynamic", a.handleListProxyDynamic)
				r.Put("/{serverID}/proxy/dynamic", a.handleUpsertProxyDynamic)
				r.Delete("/{serverID}/proxy/dynamic/{configID}", a.handleDeleteProxyDynamic)
				r.Get("/{serverID}/ops", a.handleGetServerOps)
				r.Patch("/{serverID}/ops", a.handlePatchServerOps)
				r.Post("/{serverID}/sentinel/rotate-token", a.handleRotateSentinelToken)
				r.Post("/{serverID}/sentinel/{action}", a.handleSentinelAction)
				r.Get("/{serverID}/sentinel/logs", a.handleSentinelLogs)
				r.Post("/{serverID}/cloudflare-tunnel/{action}", a.handleCloudflareTunnelAction)
				r.With(a.requireAdmin).Post("/{serverID}/patches/check", a.handleCheckServerPatches)
				r.Get("/{serverID}/health", a.handleServerHealth)
				r.Post("/{serverID}/health/check", a.handleCheckServerHealth)
				r.Post("/{serverID}/docker-cleanup", a.handleRunDockerCleanup)
				r.Get("/{serverID}/docker-cleanup/executions", a.handleListDockerCleanupExecutions)
				r.With(a.requireAdmin).Post("/{serverID}/exec", a.handleServerExec)
				r.Get("/{serverID}/metrics", a.handleListServerMetrics)
				r.Get("/{serverID}/traffic", a.handleServerTraffic)
				r.Get("/{serverID}/github-runners", a.handleGetGithubRunners)
				r.Put("/{serverID}/github-runners", a.handlePutGithubRunners)
				r.Get("/{serverID}/images", a.handleListHostImages)
			})

			r.Get("/terminal/ws/{sessionID}", a.handleTerminalWS)

			r.Route("/git-sources", func(r chi.Router) {
				r.Get("/", a.handleListGitSources)
				r.Post("/", a.handleCreateGitSource)
				r.Get("/{sourceID}", a.handleGetGitSource)
				r.Patch("/{sourceID}", a.handleUpdateGitSource)
				r.Delete("/{sourceID}", a.handleDeleteGitSource)
				r.Get("/{sourceID}/install-url", a.handleGitSourceInstallURL)
				r.Get("/{sourceID}/manifest", a.handleGitSourceManifest)
				r.Get("/{sourceID}/repositories", a.handleGitSourceRepositories)
				r.Get("/{sourceID}/repositories/{owner}/{repo}/branches", a.handleGitSourceBranches)
				r.Get("/{sourceID}/applications", a.handleGitSourceApps)
			})

			r.Get("/destinations", a.handleListDestinations)
			r.Post("/domains/generate", a.handleGenerateDomain)
			r.Post("/domains/check", a.handleCheckDomainDNS)
			r.Post("/domains/cloudflare", a.handleCloudflareDNS)
			r.Get("/audit-logs", a.handleListAuditLogs)
			r.Get("/overview", a.handleOverview)

			r.Route("/projects", func(r chi.Router) {
				r.Get("/", a.handleListProjects)
				r.Post("/", a.handleCreateProject)
				r.Get("/{projectID}", a.handleGetProject)
				r.Patch("/{projectID}", a.handleUpdateProject)
				r.With(a.requireAdmin).Delete("/{projectID}", a.handleDeleteProject)
				r.Get("/{projectID}/environments", a.handleListEnvironments)
				r.Post("/{projectID}/environments", a.handleCreateEnvironment)
				r.Get("/{projectID}/environments/{envID}", a.handleGetEnvironment)
				r.Patch("/{projectID}/environments/{envID}", a.handleUpdateEnvironment)
				r.Put("/{projectID}/environments/{envID}/freeze", a.handleSetDeployFreeze)
				r.With(a.requireAdmin).Delete("/{projectID}/environments/{envID}", a.handleDeleteEnvironment)
				r.Post("/{projectID}/environments/{envID}/clone", a.handleCloneEnvironment)
				r.Get("/{projectID}/environments/{envID}/tags", a.handleListEnvironmentTags)
			})

			r.Route("/applications", func(r chi.Router) {
				r.Get("/", a.handleListApplications)
				r.Post("/", a.handleCreateApplication)
				r.Post("/detect-compose", a.handleDetectCompose)
				r.Get("/{appID}", a.handleGetApplication)
				r.Patch("/{appID}", a.handleUpdateApplication)
				r.With(a.requireAdmin).Delete("/{appID}", a.handleDeleteApplication)
				r.Post("/{appID}/deploy", a.handleDeployApplication)
				r.Post("/{appID}/image-scans", a.handleScanApplication)
				r.Post("/{appID}/image-upgrade", a.handleImageUpgrade)
				r.Post("/{appID}/start", a.handleStartApplication)
				r.Post("/{appID}/stop", a.handleStopApplication)
				r.Post("/{appID}/restart", a.handleRestartApplication)
				r.Get("/{appID}/containers", a.handleListApplicationContainers)
				r.Get("/{appID}/logs/stream", a.handleApplicationLogsStream)
				r.Get("/{appID}/volumes", a.handleListAppVolumes)
				r.Post("/{appID}/volumes", a.handleUpsertAppVolume)
				r.Get("/{appID}/volumes/{volumeID}", a.handleGetAppVolume)
				r.Delete("/{appID}/volumes/{volumeID}", a.handleDeleteAppVolume)
				r.Get("/{appID}/backups", a.handleListApplicationBackups)
				r.Post("/{appID}/backups", a.handleRunApplicationBackup)
				r.Post("/{appID}/backups/restore", a.handleRestoreApplicationBackup)
				r.Post("/{appID}/backups/import", a.handleImportApplicationBackup)
				r.Post("/{appID}/backups/restore-from-s3", a.handleRestoreApplicationBackupFromS3)
				r.Post("/{appID}/clone", a.handleCloneApplication)
				r.Post("/{appID}/stop-cleanup", a.handleStopAndCleanupApplication)
				r.Get("/{appID}/images", a.handleListServerImages)
				r.Get("/{appID}/additional-destinations", a.handleListAdditionalDestinations)
				r.Put("/{appID}/additional-destinations", a.handleSetAdditionalDestinations)
				r.Get("/{appID}/metrics", a.handleApplicationMetrics)
				r.Get("/{appID}/traffic", a.handleApplicationTraffic)
				r.Post("/{appID}/detect-compose", a.handleDetectComposeForApp)
				r.Post("/{appID}/load-compose", a.handleLoadComposeForApp)
				r.Get("/{appID}/deployments", a.handleListDeployments)
				r.Post("/{appID}/webhook-secret", a.handleSetWebhookSecret)
				r.Post("/{appID}/rollback", a.handleRollbackApplication)
				r.Get("/{appID}/previews", a.handleListPreviews)
				r.Get("/{appID}/maintenance", a.handleGetMaintenance)
				r.Put("/{appID}/maintenance", a.handlePutMaintenance)
				r.Get("/{appID}/files", a.handleListContainerFiles)
				r.Get("/{appID}/files/content", a.handleReadContainerFile)
				r.Put("/{appID}/files/content", a.handleWriteContainerFile)
				r.Post("/{appID}/files/mkdir", a.handleMkdirContainer)
				r.Delete("/{appID}/files/content", a.handleDeleteContainerFile)
				r.Post("/{appID}/previews/deploy", a.handleManualPreviewDeploy)
				r.With(a.requireAdmin).Delete("/{appID}/previews/{prID}", a.handleDeletePreview)
			})

			r.Get("/environments/{envID}", a.handleGetEnvironmentByID)

			r.Get("/deployments/{deploymentID}", a.handleGetDeployment)
			r.Post("/deployments/{deploymentID}/cancel", a.handleCancelDeployment)
			r.Get("/deployments/{deploymentID}/logs/stream", a.handleDeploymentLogStream)

			r.Route("/env-vars", func(r chi.Router) {
				r.Get("/", a.handleListEnvVars)
				r.Post("/", a.handleUpsertEnvVar)
				r.Post("/import", a.handleImportEnvVars)
				r.Get("/export", a.handleExportEnvVars)
				r.Get("/{varID}/value", a.handleRevealEnvVar)
				r.Post("/{varID}/lock", a.handleLockEnvVar)
				r.Delete("/{varID}", a.handleDeleteEnvVar)
			})
			r.Route("/shared-env-vars", func(r chi.Router) {
				r.Get("/", a.handleListSharedEnv)
				r.Post("/", a.handleUpsertSharedEnv)
				r.Post("/import", a.handleImportSharedEnvVars)
				r.Get("/export", a.handleExportSharedEnvVars)
				r.Get("/{varID}/value", a.handleRevealSharedEnvVar)
			})

			r.Route("/databases", func(r chi.Router) {
				r.Get("/", a.handleListDatabases)
				r.Post("/", a.handleCreateDatabase)
				r.Get("/{dbID}", a.handleGetDatabase)
				r.Patch("/{dbID}", a.handleUpdateDatabase)
				r.With(a.requireAdmin).Delete("/{dbID}", a.handleDeleteDatabase)
				r.Post("/{dbID}/start", a.handleStartDatabase)
				r.Post("/{dbID}/connect-application", a.handleConnectSqliteApplication)
				r.Get("/{dbID}/volumes", a.handleListDatabaseVolumes)
				r.Post("/{dbID}/volumes", a.handleUpsertDatabaseVolume)
				r.Get("/{dbID}/volumes/{volumeID}", a.handleGetDatabaseVolume)
				r.Delete("/{dbID}/volumes/{volumeID}", a.handleDeleteDatabaseVolume)
				r.Get("/{dbID}/tls", a.handleGetDatabaseTLS)
				r.Get("/{dbID}/tls/ca", a.handleGetDatabaseCA)
				r.Post("/{dbID}/tls/regenerate", a.handleRegenerateDatabaseTLS)
				r.Get("/{dbID}/init-scripts", a.handleGetDatabaseInitScripts)
				r.Put("/{dbID}/init-scripts", a.handlePutDatabaseInitScripts)
				r.Post("/{dbID}/stop", a.handleStopDatabase)
				r.Get("/{dbID}/logs/stream", a.handleDatabaseLogsStream)
				r.Get("/{dbID}/metrics", a.handleDatabaseMetrics)
				r.Get("/{dbID}/backups", a.handleListDatabaseBackups)
				r.Post("/{dbID}/backups", a.handleRunDatabaseBackup)
				r.Post("/{dbID}/backups/restore", a.handleRestoreDatabaseBackup)
				r.Post("/{dbID}/backups/import", a.handleImportDatabaseBackup)
				r.Post("/{dbID}/backups/restore-from-s3", a.handleRestoreDatabaseBackupFromS3)
				r.Post("/{dbID}/flush-cache", a.handleFlushDatabaseCache)
				r.Get("/{dbID}/files", a.handleListContainerFiles)
				r.Get("/{dbID}/files/content", a.handleReadContainerFile)
				r.Put("/{dbID}/files/content", a.handleWriteContainerFile)
				r.Post("/{dbID}/files/mkdir", a.handleMkdirContainer)
				r.Delete("/{dbID}/files/content", a.handleDeleteContainerFile)
			})

			r.Route("/services", func(r chi.Router) {
				r.Get("/", a.handleListServices)
				r.Post("/", a.handleCreateService)
				r.Get("/templates", a.handleListServiceTemplates)
				r.Get("/{serviceID}", a.handleGetService)
				r.Patch("/{serviceID}", a.handlePatchService)
				r.With(a.requireAdmin).Delete("/{serviceID}", a.handleDeleteService)
				r.Post("/{serviceID}/deploy", a.handleDeployService)
				r.Post("/{serviceID}/stop", a.handleStopService)
				r.Post("/{serviceID}/restart", a.handleRestartService)
				r.Get("/{serviceID}/webhook", a.handleGetServiceWebhookInfo)
				r.Post("/{serviceID}/webhook-secret", a.handleSetServiceWebhookSecret)
				r.Get("/{serviceID}/containers", a.handleListServiceContainers)
				r.Get("/{serviceID}/metrics", a.handleServiceMetrics)
				r.Get("/{serviceID}/traffic", a.handleServiceTraffic)
				r.Get("/{serviceID}/logs/stream", a.handleServiceLogsStream)
				r.Get("/{serviceID}/backups", a.handleListServiceBackups)
				r.Post("/{serviceID}/backups", a.handleRunServiceBackup)
				r.Post("/{serviceID}/backups/restore", a.handleRestoreServiceBackup)
				r.Post("/{serviceID}/backups/import", a.handleImportServiceBackup)
				r.Post("/{serviceID}/backups/restore-from-s3", a.handleRestoreServiceBackupFromS3)
				r.Get("/{serviceID}/domains", a.handleListServiceDomains)
				r.Post("/{serviceID}/domains", a.handleCreateServiceDomain)
				r.Patch("/{serviceID}/domains/{domainID}", a.handlePatchServiceDomain)
				r.Delete("/{serviceID}/domains/{domainID}", a.handleDeleteServiceDomain)
				r.Post("/{serviceID}/image-scans", a.handleScanService)
				r.Get("/{serviceID}/maintenance", a.handleGetMaintenance)
				r.Put("/{serviceID}/maintenance", a.handlePutMaintenance)
				r.Get("/{serviceID}/files", a.handleListContainerFiles)
				r.Get("/{serviceID}/files/content", a.handleReadContainerFile)
				r.Put("/{serviceID}/files/content", a.handleWriteContainerFile)
				r.Post("/{serviceID}/files/mkdir", a.handleMkdirContainer)
				r.Delete("/{serviceID}/files/content", a.handleDeleteContainerFile)
			})

			r.Get("/mcp", a.handleMCPProbe)
			r.Post("/mcp", a.handleMCP)
			// MCP token management + catalog/activity are browser-session
			// only: a leaked API/MCP token must not mint or inspect tokens.
			r.With(a.requireSession).Get("/mcp/tools", a.handleMCPToolsCatalog)
			r.With(a.requireSession).Get("/mcp/activity", a.handleMCPActivity)
			r.With(a.requireSession).Get("/mcp-tokens", a.handleListMCPTokens)
			r.With(a.requireSession, a.requireStepUpMiddleware).Post("/mcp-tokens", a.handleCreateMCPToken)
			r.With(a.requireSession, a.requireStepUpMiddleware).Delete("/mcp-tokens/{id}", a.handleRevokeMCPToken)

			r.Route("/s3-storages", func(r chi.Router) {
				r.Get("/", a.handleListS3Storages)
				r.Post("/", a.handleCreateS3Storage)
				r.Get("/{storageID}", a.handleGetS3Storage)
				r.Delete("/{storageID}", a.handleDeleteS3Storage)
			})

			r.Route("/docker-registries", func(r chi.Router) {
				r.Get("/", a.handleListDockerRegistries)
				r.Post("/", a.handleCreateDockerRegistry)
				r.Patch("/{registryID}", a.handleUpdateDockerRegistry)
				r.Delete("/{registryID}", a.handleDeleteDockerRegistry)
			})

			r.Route("/scheduled-backups", func(r chi.Router) {
				r.Get("/", a.handleListScheduledBackups)
				r.Post("/", a.handleCreateScheduledBackup)
				r.Patch("/{backupID}", a.handlePatchScheduledBackup)
				r.Delete("/{backupID}", a.handleDeleteScheduledBackup)
			})

			r.Get("/notifications", a.handleListNotifications)
			r.Put("/notifications/{channel}", a.handleUpsertNotification)
			r.Post("/notifications/{channel}/test", a.handleTestNotification)
			r.Get("/notifications/deliveries", a.handleListNotificationDeliveries)

			r.Get("/favorites", a.handleListFavorites)
			r.Post("/favorites/toggle", a.handleToggleFavorite)

			r.Get("/alert-rules", a.handleListAlertRules)
			r.Post("/alert-rules", a.handleCreateAlertRule)
			r.Put("/alert-rules/{ruleID}", a.handleUpdateAlertRule)
			r.Delete("/alert-rules/{ruleID}", a.handleDeleteAlertRule)

			r.Post("/settings/detect-public-ip", a.handleDetectPublicIP)
			r.Get("/settings", a.handleGetInstanceSettings)
			r.Get("/settings/updater", a.handleUpdaterStatus)
			r.Get("/settings/https", a.handlePanelHTTPSStatus)
			r.With(a.requireSession, a.requireStepUpMiddleware).Post("/settings/https/renew", a.handlePanelHTTPSRenew)
			r.With(a.requireSession, a.requireStepUpMiddleware).Post("/settings/https/toggle", a.handlePanelHTTPSToggle)
			r.With(a.requireSession, a.requireStepUpMiddleware).Post("/settings/updater/update", a.handleTriggerUpdate)
			r.With(a.requireSession, a.requireStepUpMiddleware).Patch("/settings", a.handlePatchInstanceSettings)
			r.Get("/settings/oauth", a.handleListOauthSettings)
			r.With(a.requireSession, a.requireStepUpMiddleware).Patch("/settings/oauth/{provider}", a.handlePatchOauthSetting)
			r.Get("/settings/backup", a.handleGetInstanceBackup)
			r.With(a.requireSession, a.requireStepUpMiddleware).Post("/settings/backup/configure", a.handleConfigureInstanceBackup)
			r.With(a.requireSession, a.requireStepUpMiddleware).Patch("/settings/backup", a.handlePatchInstanceBackup)
			r.With(a.requireSession, a.requireStepUpMiddleware).Post("/settings/backup/run", a.handleRunInstanceBackup)
			r.With(a.requireSession, a.requireStepUpMiddleware).Post("/settings/backup/restore", a.handleRestoreInstanceBackup)
			r.Get("/settings/backup/executions", a.handleListInstanceBackupExecutions)

			r.Get("/scheduled-tasks", a.handleListScheduledTasks)
			r.Post("/scheduled-tasks", a.handleCreateScheduledTask)
			r.Patch("/scheduled-tasks/{taskID}", a.handlePatchScheduledTask)
			r.Delete("/scheduled-tasks/{taskID}", a.handleDeleteScheduledTask)
			r.Get("/scheduled-tasks/{taskID}/executions", a.handleListScheduledTaskExecutions)
			r.Post("/scheduled-tasks/{taskID}/run", a.handleRunScheduledTask)
			r.Get("/scheduled-task-executions", a.handleListScheduledTaskExecutionsForTeam)
			r.Get("/docker-cleanup-executions", a.handleListDockerCleanupExecutionsForTeam)

			r.Route("/tags", func(r chi.Router) {
				r.Get("/", a.handleListTags)
				r.Post("/", a.handleCreateTag)
				r.Delete("/{tagID}", a.handleDeleteTag)
				r.Get("/{tagID}/resources", a.handleListTagResources)
				r.Post("/attach", a.handleAttachTag)
				r.Delete("/{tagID}/attach", a.handleDetachTag)
			})
			r.Post("/resources/move", a.handleMoveResource)
			r.Get("/resource-tags", a.handleListResourceTags)
		})
	})

	r.Get("/openapi.json", a.handleOpenAPI)
	r.Get("/api/v1/openapi.json", a.handleOpenAPI)
	r.Get("/metrics", a.handleMetrics)
	r.Get("/api/docs", a.handleAPIDocs)
	a.buildOpenAPI(r)

	a.mountWebOrRoot(r)

	return r
}

func timeoutExceptSSE(d time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/logs/stream") ||
				strings.Contains(r.URL.Path, "/terminal/ws/") ||
				(strings.HasSuffix(r.URL.Path, "/deploy") &&
					(r.URL.Query().Get("stream") == "1" || strings.Contains(r.Header.Get("Accept"), "text/event-stream"))) {
				next.ServeHTTP(w, r)
				return
			}
			chimw.Timeout(d)(next).ServeHTTP(w, r)
		})
	}
}

const maxJSONBody = 1 << 20 // 1 MiB

func handleHealthStatus(a *API, ctx context.Context) (int, map[string]any) {
	body := map[string]any{"status": "ok", "service": "dockfin", "version": version.Version}
	if a == nil || a.Store == nil || a.Store.Pool == nil {
		return http.StatusOK, body
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := a.Store.Pool.Ping(pingCtx); err != nil {
		body["status"] = "unhealthy"
		body["error"] = "database unavailable"
		return http.StatusServiceUnavailable, body
	}
	return http.StatusOK, body
}

func (a *API) handleHealth(w http.ResponseWriter, r *http.Request) {
	code, body := handleHealthStatus(a, r.Context())
	writeJSON(w, code, body)
}

func (a *API) handleReady(w http.ResponseWriter, r *http.Request) {
	code, body := handleHealthStatus(a, r.Context())
	if code == http.StatusOK {
		body["status"] = "ready"
	}
	writeJSON(w, code, body)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decodeJSON(r *http.Request, v any) error {
	if ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))); ct != "" &&
		!strings.HasPrefix(ct, "application/json") && !strings.HasSuffix(strings.Split(ct, ";")[0], "+json") {
		return errors.New("content-type must be application/json")
	}
	defer r.Body.Close()
	if r.Body == nil {
		return io.EOF
	}
	limited := http.MaxBytesReader(nil, r.Body, maxJSONBody)
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	// Reject trailing data: "{} {}" must not be read as just "{}".
	if dec.More() {
		return errors.New("trailing data after json body")
	}
	return nil
}

// decodeJSONOptional treats an empty body as success; malformed JSON is still an error.
func decodeJSONOptional(r *http.Request, v any) error {
	err := decodeJSON(r, v)
	if err == nil || errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (a *API) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := sessionToken(r)
		if token == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		// Prefer session cookie / session bearer; fall back to API tokens (dfin_…).
		sess, err := a.Store.GetSession(r.Context(), token)
		if err == nil {
			user, err := a.Store.GetUserByID(r.Context(), sess.UserID)
			if err != nil {
				writeError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			ctx := context.WithValue(r.Context(), ctxUser, user)
			ctx = context.WithValue(ctx, ctxSession, sess)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		apiTok, user, err := a.Store.GetApiTokenByPlain(r.Context(), token)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		teamID := apiTok.TeamID
		synth := &store.Session{
			ID:            uuid.Nil,
			UserID:        user.ID,
			CurrentTeamID: &teamID,
			ExpiresAt:     time.Now().UTC().Add(24 * time.Hour),
		}
		ctx := context.WithValue(r.Context(), ctxUser, user)
		ctx = context.WithValue(ctx, ctxSession, synth)
		ctx = withAPIAbilities(ctx, apiTok.Abilities)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// requireSession rejects API-token authentication. Account-management routes
// (passkeys, TOTP, team switching) must need a real browser session: a
// leaked read-only API token must not be able to enrol an attacker's passkey
// or reset two-factor authentication. API tokens carry a synthetic session
// with a nil ID (see requireAuth).
func (a *API) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, _ := r.Context().Value(ctxSession).(*store.Session)
		if sess == nil || sess.ID == uuid.Nil {
			writeError(w, http.StatusForbidden, "a browser session is required for this action")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *API) requireTeam(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(ctxUser).(*store.User)
		sess := r.Context().Value(ctxSession).(*store.Session)
		teamID := sess.CurrentTeamID
		// Cookie/session auth may override team via header. API tokens are bound to one team.
		if sess.ID != uuid.Nil {
			if hdr := r.Header.Get("X-Team-ID"); hdr != "" {
				id, err := uuid.Parse(hdr)
				if err != nil {
					writeError(w, http.StatusBadRequest, "invalid X-Team-ID")
					return
				}
				teamID = &id
			}
		}
		if teamID == nil {
			writeError(w, http.StatusBadRequest, "no team selected")
			return
		}
		role, err := a.Store.UserRoleOnTeam(r.Context(), user.ID, *teamID)
		if err != nil {
			writeError(w, http.StatusForbidden, "not a team member")
			return
		}
		ctx := context.WithValue(r.Context(), ctxTeamID, *teamID)
		ctx = context.WithValue(ctx, ctxRole, role)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func isTeamAdmin(r *http.Request) bool {
	role, _ := r.Context().Value(ctxRole).(string)
	return role == "owner" || role == "admin"
}

func requireTeamAdmin(w http.ResponseWriter, r *http.Request) bool {
	if isTeamAdmin(r) {
		return true
	}
	writeError(w, http.StatusForbidden, "admin or owner role required")
	return false
}

// requireAdmin restricts the route to team owners and admins.
func (a *API) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isTeamAdmin(r) {
			writeError(w, http.StatusForbidden, "admin or owner role required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *API) corsAllowOrigin(r *http.Request, origin string) bool {
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	if origin == "" {
		return true
	}
	if a.Cfg != nil {
		for _, o := range a.Cfg.CORSOrigins {
			o = strings.TrimRight(strings.TrimSpace(o), "/")
			// Never reflect arbitrary Origin when credentials are enabled.
			if o == "*" {
				continue
			}
			if strings.EqualFold(o, origin) {
				return true
			}
		}
	}
	// Settings → Domain (custom panel URL) is a valid browser origin.
	if a.Store != nil {
		if st, err := a.Store.GetInstanceSettings(r.Context()); err == nil {
			u := strings.TrimRight(strings.TrimSpace(st.PublicURL), "/")
			if u != "" && strings.EqualFold(u, origin) {
				return true
			}
		}
	}
	return false
}

func currentUser(r *http.Request) *store.User {
	return r.Context().Value(ctxUser).(*store.User)
}

func currentSession(r *http.Request) *store.Session {
	return r.Context().Value(ctxSession).(*store.Session)
}

func currentTeamID(r *http.Request) uuid.UUID {
	return r.Context().Value(ctxTeamID).(uuid.UUID)
}

func sessionToken(r *http.Request) string {
	// Prefer Authorization Bearer over the session cookie so API clients
	// (and deploy webhooks) are not shadowed by a stale browser cookie.
	if t := bearerAuthToken(r); t != "" {
		return t
	}
	if c, err := r.Cookie("dockfin_session"); err == nil && c.Value != "" {
		return c.Value
	}
	return ""
}

func bearerAuthToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, cfg *config.Config, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     "dockfin_session",
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   cookieSecureForRequest(r, cfg),
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request, cfg *config.Config) {
	http.SetCookie(w, &http.Cookie{
		Name:     "dockfin_session",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   cookieSecureForRequest(r, cfg),
	})
}

// cookieSecureForRequest marks the session cookie Secure on HTTPS access.
// Direct TLS on this process always qualifies. X-Forwarded-Proto is honored
// only when DOCKFIN_TRUST_PROXY is set: port 8000 is published, so an
// arbitrary client could otherwise spoof the header. When the instance is
// HTTPS-capable (https PUBLIC_URL / CookieSecure, or production panel
// HTTPS), requests whose Host is not the plain :8000 fallback are treated
// as Traefik HTTPS (Host is the public IP or domain, no panel port).
// Plain HTTP :8000 and local dev stay without Secure so those logins work.
func cookieSecureForRequest(r *http.Request, cfg *config.Config) bool {
	if r != nil && r.TLS != nil {
		return true
	}
	if cfg != nil && cfg.TrustProxy && r != nil && forwardedProtoHTTPS(r.Header.Get("X-Forwarded-Proto")) {
		return true
	}
	if cfg != nil && (cfg.CookieSecure || cfg.HTTPSEnabled) && r != nil && !directPanelHTTPFallback(r, cfg) {
		return true
	}
	return false
}

func forwardedProtoHTTPS(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	if i := strings.IndexByte(raw, ','); i >= 0 {
		raw = raw[:i]
	}
	return strings.EqualFold(strings.TrimSpace(raw), "https")
}

// directPanelHTTPFallback reports whether this request hit the published
// panel port (default 8000) over plain HTTP, which must keep working
// without Secure cookies.
func directPanelHTTPFallback(r *http.Request, cfg *config.Config) bool {
	if r == nil {
		return true
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		return true
	}
	_, port, err := net.SplitHostPort(host)
	if err != nil {
		// No port: browser HTTPS (443) or HTTP (80) via Traefik, not :8000.
		return false
	}
	if port == "443" {
		return false
	}
	// Any explicit non-443 port is a direct HTTP hit (:8000, Vite :5173).
	_ = cfg
	return true
}

func mapStoreErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, store.ErrNotEmpty):
		writeError(w, http.StatusConflict, "has resources defined, please delete them first")
	case errors.Is(err, store.ErrConflict):
		msg := err.Error()
		if msg == "" || msg == store.ErrConflict.Error() {
			msg = "conflict"
		}
		writeError(w, http.StatusConflict, msg)
	case errors.Is(err, store.ErrEnvLocked):
		writeError(w, http.StatusConflict, "environment variable is locked")
	case errors.Is(err, store.ErrUnauthorized):
		writeError(w, http.StatusForbidden, "forbidden")
	case errors.Is(err, store.ErrDeployFrozen):
		writeError(w, http.StatusLocked, err.Error())
	case errors.Is(err, store.ErrTooManyS3Destinations):
		writeError(w, http.StatusBadRequest, "at most 8 s3 storages")
	default:
		slog.Error("request error", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}
