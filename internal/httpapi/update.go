package httpapi

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dockfin/dockfin/internal/proxy"
	"github.com/dockfin/dockfin/internal/services"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/dockfin/dockfin/internal/worker"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) handleUpdateApplication(w http.ResponseWriter, r *http.Request) {
	appID, err := uuid.Parse(chi.URLParam(r, "appID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	teamID := currentTeamID(r)
	app, err := a.Store.GetApplication(r.Context(), teamID, appID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	origFQDN := app.FQDN
	var body struct {
		Name                              *string                         `json:"name"`
		Description                       *string                         `json:"description"`
		FQDN                              *string                         `json:"fqdn"`
		BuildPack                         *string                         `json:"build_pack"`
		GitRepository                     *string                         `json:"git_repository"`
		GitBranch                         *string                         `json:"git_branch"`
		PortsExposes                      *string                         `json:"ports_exposes"`
		PortsMappings                     *string                         `json:"ports_mappings"`
		CustomNetworkAliases              *string                         `json:"custom_network_aliases"`
		InstallCommand                    *string                         `json:"install_command"`
		BuildCommand                      *string                         `json:"build_command"`
		StartCommand                      *string                         `json:"start_command"`
		PublishDirectory                  *string                         `json:"publish_directory"`
		CustomNginxConfiguration          *string                         `json:"custom_nginx_configuration"`
		PreviewURLTemplate                *string                         `json:"preview_url_template"`
		DockerRegistryImageName           *string                         `json:"docker_registry_image_name"`
		DockerRegistryImageTag            *string                         `json:"docker_registry_image_tag"`
		DockerfileLocation                *string                         `json:"dockerfile_location"`
		Dockerfile                        *string                         `json:"dockerfile"`
		DockerComposeLocation             *string                         `json:"docker_compose_location"`
		ComposePrepare                    *bool                           `json:"compose_prepare"`
		BaseDirectory                     *string                         `json:"base_directory"`
		DockerComposeCustomBuildCommand   *string                         `json:"docker_compose_custom_build_command"`
		DockerComposeCustomStartCommand   *string                         `json:"docker_compose_custom_start_command"`
		CustomDockerRunOptions            *string                         `json:"custom_docker_run_options"`
		DockerfileTargetBuild             *string                         `json:"dockerfile_target_build"`
		DockerComposeDomains              map[string]composeServiceDomain `json:"docker_compose_domains"`
		DestinationID                     *string                         `json:"destination_id"`
		GitSourceID                       *string                         `json:"git_source_id"`
		PrivateKeyID                      *string                         `json:"private_key_id"`
		IsBuildServerEnabled              *bool                           `json:"is_build_server_enabled"`
		IsForceHTTPS                      *bool                           `json:"is_force_https"`
		RedirectPermanent                 *bool                           `json:"redirect_permanent"`
		IsPreviewEnabled                  *bool                           `json:"is_preview_enabled"`
		IsAutoDeployEnabled               *bool                           `json:"is_auto_deploy_enabled"`
		IsGitSubmodulesEnabled            *bool                           `json:"is_git_submodules_enabled"`
		IsPreserveRepositoryEnabled       *bool                           `json:"is_preserve_repository_enabled"`
		WatchPaths                        *string                         `json:"watch_paths"`
		PreDeploymentCommand              *string                         `json:"pre_deployment_command"`
		PostDeploymentCommand             *string                         `json:"post_deployment_command"`
		CustomLabels                      *string                         `json:"custom_labels"`
		HTTPBasicAuthUsername             *string                         `json:"http_basic_auth_username"`
		HTTPBasicAuthPassword             *string                         `json:"http_basic_auth_password"`
		ClearHTTPBasicAuth                *bool                           `json:"clear_http_basic_auth"`
		HealthCheckEnabled                *bool                           `json:"health_check_enabled"`
		HealthCheckPath                   *string                         `json:"health_check_path"`
		HealthCheckPort                   *int                            `json:"health_check_port"`
		HealthCheckMethod                 *string                         `json:"health_check_method"`
		HealthCheckReturnCode             *int                            `json:"health_check_return_code"`
		HealthCheckInterval               *int                            `json:"health_check_interval"`
		HealthCheckTimeout                *int                            `json:"health_check_timeout"`
		HealthCheckRetries                *int                            `json:"health_check_retries"`
		HealthCheckHost                   *string                         `json:"health_check_host"`
		HealthCheckScheme                 *string                         `json:"health_check_scheme"`
		HealthCheckResponseText           *string                         `json:"health_check_response_text"`
		HealthCheckStartPeriod            *int                            `json:"health_check_start_period"`
		HealthCheckType                   *string                         `json:"health_check_type"`
		HealthCheckCommand                *string                         `json:"health_check_command"`
		LimitsMemory                      *string                         `json:"limits_memory"`
		LimitsCpus                        *string                         `json:"limits_cpus"`
		Redirect                          *string                         `json:"redirect"`
		DockerRegistryID                  *string                         `json:"docker_registry_id"`
		IsDisableBuildCache               *bool                           `json:"is_disable_build_cache"`
		IsGitShallowCloneEnabled          *bool                           `json:"is_git_shallow_clone_enabled"`
		IsGitLFSEnabled                   *bool                           `json:"is_git_lfs_enabled"`
		IsGPUEnabled                      *bool                           `json:"is_gpu_enabled"`
		GPUCount                          *int                            `json:"gpu_count"`
		CustomDockerStopTimeout           *int                            `json:"custom_docker_stop_timeout"`
		CustomDockerRestartPolicy         *string                         `json:"custom_docker_restart_policy"`
		IsSPA                             *bool                           `json:"is_spa"`
		InjectBuildArgsToDockerfile       *bool                           `json:"inject_build_args_to_dockerfile"`
		UseBuildSecrets                   *bool                           `json:"use_build_secrets"`
		IncludeSourceCommitInBuild        *bool                           `json:"include_source_commit_in_build"`
		DockerImagesToKeep                *int                            `json:"docker_images_to_keep"`
		IsConsistentContainerNameEnabled  *bool                           `json:"is_consistent_container_name_enabled"`
		CustomInternalName                *string                         `json:"custom_internal_name"`
		IsGzipEnabled                     *bool                           `json:"is_gzip_enabled"`
		IsStripPrefixEnabled              *bool                           `json:"is_stripprefix_enabled"`
		IsLogDrainEnabled                 *bool                           `json:"is_log_drain_enabled"`
		IsDebugEnabled                    *bool                           `json:"is_debug_enabled"`
		IsEnvSortingEnabled               *bool                           `json:"is_env_sorting_enabled"`
		IsPRDeploymentsPublicEnabled      *bool                           `json:"is_pr_deployments_public_enabled"`
		PreviewCanAccessProductionNetwork *bool                           `json:"preview_can_access_production_network"`
		SkipRebuildIfUnchanged            *bool                           `json:"skip_rebuild_if_unchanged"`
		GPUDriver                         *string                         `json:"gpu_driver"`
		GPUDeviceIDs                      *string                         `json:"gpu_device_ids"`
		GPUOptions                        *string                         `json:"gpu_options"`
		CustomDockerMaxRestartCount       *int                            `json:"custom_docker_max_restart_count"`
		PreDeploymentCommandContainer     *string                         `json:"pre_deployment_command_container"`
		PostDeploymentCommandContainer    *string                         `json:"post_deployment_command_container"`
		IsSwarmOnlyWorkerNodes            *bool                           `json:"is_swarm_only_worker_nodes"`
		IsIncludeTimestamps               *bool                           `json:"is_include_timestamps"`
		LogsLineLimit                     *int                            `json:"logs_line_limit"`
		SwarmReplicas                     *int                            `json:"swarm_replicas"`
		SwarmPlacementConstraints         *string                         `json:"swarm_placement_constraints"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	// The dashboard PATCHes the full form. Members may echo existing host-command
	// fields; they must not change them.
	if !isTeamAdmin(r) {
		if stringPtrChanged(body.PreDeploymentCommand, app.PreDeploymentCommand) ||
			stringPtrChanged(body.PostDeploymentCommand, app.PostDeploymentCommand) ||
			stringPtrChanged(body.PreDeploymentCommandContainer, app.PreDeploymentCommandContainer) ||
			stringPtrChanged(body.PostDeploymentCommandContainer, app.PostDeploymentCommandContainer) ||
			stringPtrChanged(body.CustomDockerRunOptions, app.CustomDockerRunOptions) ||
			stringPtrChanged(body.DockerComposeCustomBuildCommand, app.DockerComposeCustomBuildCommand) ||
			stringPtrChanged(body.DockerComposeCustomStartCommand, app.DockerComposeCustomStartCommand) ||
			// Host-shell / host-impacting fields (worker 2 blocker 10):
			// static install/build/start commands run on the host as the
			// SSH user; port mappings, labels, nginx config, health-check
			// command, GPU/swarm, internal name and credential/destination
			// reassignment are server-admin territory.
			stringPtrChanged(body.InstallCommand, app.InstallCommand) ||
			stringPtrChanged(body.BuildCommand, app.BuildCommand) ||
			stringPtrChanged(body.StartCommand, app.StartCommand) ||
			stringPtrChanged(body.PortsMappings, app.PortsMappings) ||
			stringPtrChanged(body.CustomLabels, app.CustomLabels) ||
			stringPtrChanged(body.CustomNginxConfiguration, app.CustomNginxConfiguration) ||
			stringPtrChanged(body.HealthCheckCommand, app.HealthCheckCommand) ||
			stringPtrChanged(body.CustomInternalName, app.CustomInternalName) ||
			stringPtrChanged(body.GPUDriver, app.GPUDriver) ||
			stringPtrChanged(body.GPUDeviceIDs, app.GPUDeviceIDs) ||
			stringPtrChanged(body.GPUOptions, app.GPUOptions) ||
			stringPtrChanged(body.SwarmPlacementConstraints, app.SwarmPlacementConstraints) ||
			(body.ComposePrepare != nil && *body.ComposePrepare != app.ComposePrepare) ||
			(body.IsGPUEnabled != nil && *body.IsGPUEnabled != app.IsGPUEnabled) ||
			(body.GPUCount != nil && *body.GPUCount != app.GPUCount) ||
			(body.SwarmReplicas != nil && *body.SwarmReplicas != app.SwarmReplicas) ||
			uuidPtrChanged(body.DestinationID, app.DestinationID) ||
			uuidPtrChanged(body.GitSourceID, app.GitSourceID) ||
			uuidPtrChanged(body.PrivateKeyID, app.PrivateKeyID) ||
			uuidPtrChanged(body.DockerRegistryID, app.DockerRegistryID) {
			writeError(w, http.StatusForbidden, "host-impacting deploy commands require admin or owner role")
			return
		}
	}
	// Granting previews access to the production network is a security
	// decision (preview code can then reach production databases/services):
	// only team admins/owners may turn it on. Echoing the current value
	// (dashboard full-form PATCH) and turning it off stay allowed.
	if !isTeamAdmin(r) && body.PreviewCanAccessProductionNetwork != nil &&
		*body.PreviewCanAccessProductionNetwork && !app.PreviewCanAccessProductionNetwork {
		writeError(w, http.StatusForbidden, "enabling preview access to the production network requires admin or owner role")
		return
	}
	if body.Name != nil {
		app.Name = *body.Name
	}
	if body.Description != nil {
		app.Description = *body.Description
	}
	if body.FQDN != nil {
		if *body.FQDN != "" && !isValidHostnameList(*body.FQDN) {
			writeError(w, http.StatusBadRequest, "invalid fqdn")
			return
		}
		app.FQDN = proxy.NormalizeDomains(*body.FQDN)
		if !a.checkDomainClaim(w, r, app.FQDN, "application", appID) {
			return
		}
	}
	if body.GitRepository != nil {
		app.GitRepository = *body.GitRepository
	}
	if body.GitBranch != nil {
		app.GitBranch = *body.GitBranch
	}
	if body.PortsExposes != nil {
		app.PortsExposes = *body.PortsExposes
	}
	if body.PortsMappings != nil {
		app.PortsMappings = *body.PortsMappings
	}
	if body.CustomNetworkAliases != nil {
		app.CustomNetworkAliases = *body.CustomNetworkAliases
	}
	if body.InstallCommand != nil {
		app.InstallCommand = *body.InstallCommand
	}
	if body.BuildCommand != nil {
		app.BuildCommand = *body.BuildCommand
	}
	if body.StartCommand != nil {
		app.StartCommand = *body.StartCommand
	}
	if body.PublishDirectory != nil {
		app.PublishDirectory = *body.PublishDirectory
	}
	if body.CustomNginxConfiguration != nil {
		app.CustomNginxConfiguration = *body.CustomNginxConfiguration
	}
	if body.PreviewURLTemplate != nil {
		tpl := strings.TrimSpace(*body.PreviewURLTemplate)
		if tpl == "" {
			tpl = "{{pr_id}}.{{domain}}"
		}
		app.PreviewURLTemplate = tpl
	}
	if body.BuildPack != nil {
		bp := strings.ToLower(strings.TrimSpace(*body.BuildPack))
		switch bp {
		case "dockerfile", "dockercompose", "dockerimage", "static", "railpack":
			app.BuildPack = bp
		default:
			writeError(w, http.StatusBadRequest, "invalid build_pack")
			return
		}
	}
	if body.DockerRegistryImageName != nil {
		app.DockerRegistryImageName = *body.DockerRegistryImageName
	}
	if body.DockerRegistryImageTag != nil {
		app.DockerRegistryImageTag = *body.DockerRegistryImageTag
	}
	if body.DockerfileLocation != nil {
		loc := strings.TrimSpace(*body.DockerfileLocation)
		loc = filepath.ToSlash(loc)
		if loc == "" || strings.Contains(loc, "..") {
			writeError(w, http.StatusBadRequest, "invalid dockerfile_location")
			return
		}
		cleaned := filepath.ToSlash(filepath.Clean("/" + strings.TrimPrefix(loc, "/")))
		if cleaned == "/" || strings.Contains(cleaned, "..") {
			writeError(w, http.StatusBadRequest, "invalid dockerfile_location")
			return
		}
		app.DockerfileLocation = cleaned
	}
	if body.Dockerfile != nil {
		app.Dockerfile = strings.TrimSpace(*body.Dockerfile)
		if app.Dockerfile != "" && app.PortsExposes == "" {
			if p := services.PortFromDockerfile(app.Dockerfile); p > 0 {
				app.PortsExposes = strconv.Itoa(p)
			}
		}
	}
	if body.DockerComposeLocation != nil {
		raw := strings.TrimSpace(*body.DockerComposeLocation)
		if raw != "" && raw != "auto" && raw != "auto-detect" {
			norm := services.NormalizeComposeLocation(raw)
			if norm == "" {
				writeError(w, http.StatusBadRequest, "invalid docker_compose_location")
				return
			}
			app.DockerComposeLocation = norm
		} else {
			app.DockerComposeLocation = services.NormalizeComposeLocation(raw)
		}
	}
	if body.ComposePrepare != nil {
		app.ComposePrepare = *body.ComposePrepare
	}
	if body.BaseDirectory != nil {
		base := strings.TrimSpace(*body.BaseDirectory)
		if base == "" {
			base = "/"
		}
		if strings.Contains(base, "..") {
			writeError(w, http.StatusBadRequest, "invalid base_directory")
			return
		}
		app.BaseDirectory = base
	}
	if body.DockerComposeCustomBuildCommand != nil {
		app.DockerComposeCustomBuildCommand = *body.DockerComposeCustomBuildCommand
	}
	if body.DockerComposeCustomStartCommand != nil {
		app.DockerComposeCustomStartCommand = *body.DockerComposeCustomStartCommand
	}
	if body.CustomDockerRunOptions != nil {
		app.CustomDockerRunOptions = *body.CustomDockerRunOptions
	}
	if body.DockerfileTargetBuild != nil {
		app.DockerfileTargetBuild = *body.DockerfileTargetBuild
	}
	if body.DockerComposeDomains != nil {
		if msg := validateComposeDomains(body.DockerComposeDomains); msg != "" {
			writeError(w, http.StatusBadRequest, msg)
			return
		}
		b, err := json.Marshal(body.DockerComposeDomains)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid docker_compose_domains")
			return
		}
		app.DockerComposeDomains = b
		// Keep top-level fqdn in sync with aggregated per-service domains.
		if agg := aggregateComposeDomains(body.DockerComposeDomains); agg != "" {
			if !a.checkDomainClaim(w, r, agg, "application", appID) {
				return
			}
			if !isValidHostnameList(agg) {
				writeError(w, http.StatusBadRequest, "invalid fqdn in docker_compose_domains")
				return
			}
			app.FQDN = proxy.NormalizeDomains(agg)
		}
	}
	if body.DestinationID != nil && *body.DestinationID != "" {
		id, err := uuid.Parse(*body.DestinationID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid destination_id")
			return
		}
		if _, err := a.Store.GetDestination(r.Context(), teamID, id); err != nil {
			mapStoreErr(w, err)
			return
		}
		app.DestinationID = &id
	}
	if body.GitSourceID != nil {
		if *body.GitSourceID == "" {
			app.GitSourceID = nil
		} else {
			id, err := uuid.Parse(*body.GitSourceID)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid git_source_id")
				return
			}
			if _, err := a.Store.GetGitSource(r.Context(), teamID, id); err != nil {
				mapStoreErr(w, err)
				return
			}
			app.GitSourceID = &id
		}
	}
	if body.PrivateKeyID != nil {
		if *body.PrivateKeyID == "" {
			app.PrivateKeyID = nil
		} else {
			id, err := uuid.Parse(*body.PrivateKeyID)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid private_key_id")
				return
			}
			if _, err := a.Store.GetPrivateKey(r.Context(), teamID, id); err != nil {
				mapStoreErr(w, err)
				return
			}
			app.PrivateKeyID = &id
		}
	}
	if body.HealthCheckEnabled != nil {
		app.HealthCheckEnabled = *body.HealthCheckEnabled
	}
	if body.HealthCheckPath != nil {
		app.HealthCheckPath = *body.HealthCheckPath
	}
	if body.HealthCheckPort != nil {
		if *body.HealthCheckPort <= 0 {
			app.HealthCheckPort = nil
		} else if *body.HealthCheckPort > 65535 {
			writeError(w, http.StatusBadRequest, "health_check_port must be between 1 and 65535")
			return
		} else {
			app.HealthCheckPort = body.HealthCheckPort
		}
	}
	if body.HealthCheckMethod != nil {
		app.HealthCheckMethod = *body.HealthCheckMethod
	}
	if body.HealthCheckReturnCode != nil {
		app.HealthCheckReturnCode = *body.HealthCheckReturnCode
	}
	if body.HealthCheckInterval != nil {
		app.HealthCheckInterval = *body.HealthCheckInterval
	}
	if body.HealthCheckTimeout != nil {
		app.HealthCheckTimeout = *body.HealthCheckTimeout
	}
	if body.HealthCheckRetries != nil {
		app.HealthCheckRetries = *body.HealthCheckRetries
	}
	if body.HealthCheckHost != nil {
		app.HealthCheckHost = strings.TrimSpace(*body.HealthCheckHost)
	}
	if body.HealthCheckScheme != nil {
		scheme := strings.ToLower(strings.TrimSpace(*body.HealthCheckScheme))
		if scheme == "" {
			scheme = "http"
		}
		if scheme != "http" && scheme != "https" {
			writeError(w, http.StatusBadRequest, "health_check_scheme must be http or https")
			return
		}
		app.HealthCheckScheme = scheme
	}
	if body.HealthCheckResponseText != nil {
		app.HealthCheckResponseText = *body.HealthCheckResponseText
	}
	if body.HealthCheckStartPeriod != nil {
		app.HealthCheckStartPeriod = *body.HealthCheckStartPeriod
	}
	if body.HealthCheckType != nil {
		ht := strings.ToLower(strings.TrimSpace(*body.HealthCheckType))
		if ht != "http" && ht != "cmd" {
			writeError(w, http.StatusBadRequest, "health_check_type must be http or cmd")
			return
		}
		app.HealthCheckType = ht
	}
	if body.HealthCheckCommand != nil {
		app.HealthCheckCommand = *body.HealthCheckCommand
	}
	if body.SwarmReplicas != nil {
		if *body.SwarmReplicas < 1 {
			writeError(w, http.StatusBadRequest, "swarm_replicas must be >= 1")
			return
		}
		app.SwarmReplicas = *body.SwarmReplicas
	}
	if body.SwarmPlacementConstraints != nil {
		app.SwarmPlacementConstraints = *body.SwarmPlacementConstraints
	}
	if body.LimitsMemory != nil {
		app.LimitsMemory = *body.LimitsMemory
	}
	if body.LimitsCpus != nil {
		app.LimitsCpus = *body.LimitsCpus
	}
	if body.PreDeploymentCommand != nil {
		app.PreDeploymentCommand = *body.PreDeploymentCommand
	}
	if body.PostDeploymentCommand != nil {
		app.PostDeploymentCommand = *body.PostDeploymentCommand
	}
	if body.CustomLabels != nil {
		app.CustomLabels = *body.CustomLabels
	}
	if body.HTTPBasicAuthUsername != nil {
		app.HTTPBasicAuthUsername = *body.HTTPBasicAuthUsername
	}
	if body.ClearHTTPBasicAuth != nil && *body.ClearHTTPBasicAuth {
		app.HTTPBasicAuthUsername = ""
		app.HTTPBasicAuthPasswordEnc = ""
	}
	if body.HTTPBasicAuthPassword != nil && strings.TrimSpace(*body.HTTPBasicAuthPassword) != "" {
		enc, err := a.Store.Box.EncryptString(*body.HTTPBasicAuthPassword)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "encrypt basic auth password")
			return
		}
		app.HTTPBasicAuthPasswordEnc = enc
	}
	if body.IsForceHTTPS != nil {
		app.IsForceHTTPS = *body.IsForceHTTPS
	}
	if body.Redirect != nil {
		redir := strings.TrimSpace(*body.Redirect)
		if redir == "" {
			redir = "both"
		}
		switch redir {
		case "both", "www", "non-www":
			app.Redirect = redir
		default:
			writeError(w, http.StatusBadRequest, "redirect must be both, www, or non-www")
			return
		}
	}
	if body.RedirectPermanent != nil || (body.Redirect != nil && app.Redirect == "both" && app.RedirectPermanent) {
		cur, err := a.Store.GetResourceControl(r.Context(), teamID, "application", appID)
		if err != nil {
			mapStoreErr(w, err)
			return
		}
		if body.RedirectPermanent != nil {
			cur.RedirectPermanent = *body.RedirectPermanent
		}
		if app.Redirect == "both" {
			cur.RedirectPermanent = false
		}
		if err := a.Store.UpsertResourceControl(r.Context(), *cur); err != nil {
			mapStoreErr(w, err)
			return
		}
		app.RedirectPermanent = cur.RedirectPermanent
	}
	if body.DockerRegistryID != nil {
		if *body.DockerRegistryID == "" {
			app.DockerRegistryID = nil
		} else {
			rid, err := uuid.Parse(*body.DockerRegistryID)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid docker_registry_id")
				return
			}
			if _, err := a.Store.GetDockerRegistry(r.Context(), teamID, rid); err != nil {
				mapStoreErr(w, err)
				return
			}
			app.DockerRegistryID = &rid
		}
	}
	// Consistent container name must be unique per server (all teams):
	// a shared name lets one app's deploy recreate another's container.
	if body.CustomInternalName != nil || body.IsConsistentContainerNameEnabled != nil || body.DestinationID != nil {
		effName, effEnabled := app.CustomInternalName, app.IsConsistentContainerNameEnabled
		if body.CustomInternalName != nil {
			effName = strings.TrimSpace(*body.CustomInternalName)
		}
		if body.IsConsistentContainerNameEnabled != nil {
			effEnabled = *body.IsConsistentContainerNameEnabled
		}
		if effEnabled && effName != "" {
			taken, err := a.customInternalNameTaken(r.Context(), appID, app.DestinationID, effName)
			if err != nil {
				mapStoreErr(w, err)
				return
			}
			if taken {
				writeError(w, http.StatusConflict, "custom_internal_name is already in use on this server")
				return
			}
		}
	}
	domainTouched := body.FQDN != nil || body.DockerComposeDomains != nil
	if domainTouched && !a.claimDomains(w, r, teamID, "application", appID, app.FQDN) {
		return
	}
	if err := a.Store.UpdateApplication(r.Context(), app); err != nil {
		if domainTouched {
			_ = a.claimDomainsErr(r.Context(), teamID, "application", appID, origFQDN)
		}
		mapStoreErr(w, err)
		return
	}
	if body.FQDN != nil || body.DockerComposeDomains != nil {
		a.rewriteResourceDomainEnv(r.Context(), teamID, "application", appID, app.FQDN)
	}
	if body.IsForceHTTPS != nil {
		if err := a.Store.SetApplicationForceHTTPS(r.Context(), teamID, appID, *body.IsForceHTTPS); err != nil {
			mapStoreErr(w, err)
			return
		}
	}
	if body.IsBuildServerEnabled != nil {
		if err := a.Store.SetApplicationBuildServerEnabled(r.Context(), teamID, appID, *body.IsBuildServerEnabled); err != nil {
			mapStoreErr(w, err)
			return
		}
		app.IsBuildServerEnabled = *body.IsBuildServerEnabled
	}
	if body.IsPreviewEnabled != nil {
		if err := a.Store.SetApplicationPreviewEnabled(r.Context(), teamID, appID, *body.IsPreviewEnabled); err != nil {
			mapStoreErr(w, err)
			return
		}
		app.IsPreviewEnabled = *body.IsPreviewEnabled
	}
	if body.IsAutoDeployEnabled != nil {
		if err := a.Store.SetApplicationAutoDeployEnabled(r.Context(), teamID, appID, *body.IsAutoDeployEnabled); err != nil {
			mapStoreErr(w, err)
			return
		}
	}
	if body.IsGitSubmodulesEnabled != nil {
		if err := a.Store.SetApplicationGitSubmodulesEnabled(r.Context(), teamID, appID, *body.IsGitSubmodulesEnabled); err != nil {
			mapStoreErr(w, err)
			return
		}
	}
	if body.IsPreserveRepositoryEnabled != nil {
		if err := a.Store.SetApplicationPreserveRepositoryEnabled(r.Context(), teamID, appID, *body.IsPreserveRepositoryEnabled); err != nil {
			mapStoreErr(w, err)
			return
		}
	}
	if body.WatchPaths != nil {
		if err := a.Store.SetApplicationWatchPaths(r.Context(), teamID, appID, *body.WatchPaths); err != nil {
			mapStoreErr(w, err)
			return
		}
	}
	advTouched := body.IsDisableBuildCache != nil || body.IsGitShallowCloneEnabled != nil ||
		body.IsGitLFSEnabled != nil || body.IsGPUEnabled != nil || body.GPUCount != nil ||
		body.CustomDockerStopTimeout != nil || body.CustomDockerRestartPolicy != nil ||
		body.IsSPA != nil || body.InjectBuildArgsToDockerfile != nil || body.UseBuildSecrets != nil ||
		body.IncludeSourceCommitInBuild != nil || body.DockerImagesToKeep != nil ||
		body.IsConsistentContainerNameEnabled != nil || body.CustomInternalName != nil ||
		body.IsGzipEnabled != nil || body.IsStripPrefixEnabled != nil || body.IsLogDrainEnabled != nil ||
		body.IsDebugEnabled != nil || body.IsEnvSortingEnabled != nil || body.IsPRDeploymentsPublicEnabled != nil || body.PreviewCanAccessProductionNetwork != nil ||
		body.SkipRebuildIfUnchanged != nil || body.GPUDriver != nil || body.GPUDeviceIDs != nil ||
		body.GPUOptions != nil || body.CustomDockerMaxRestartCount != nil ||
		body.PreDeploymentCommandContainer != nil || body.PostDeploymentCommandContainer != nil ||
		body.IsSwarmOnlyWorkerNodes != nil || body.IsIncludeTimestamps != nil || body.LogsLineLimit != nil
	if advTouched {
		adv := store.ApplicationAdvancedSettings{
			IsDisableBuildCache:               app.IsDisableBuildCache,
			IsGitShallowCloneEnabled:          app.IsGitShallowCloneEnabled,
			IsGitLFSEnabled:                   app.IsGitLFSEnabled,
			IsGPUEnabled:                      app.IsGPUEnabled,
			GPUCount:                          app.GPUCount,
			CustomDockerStopTimeout:           app.CustomDockerStopTimeout,
			CustomDockerRestartPolicy:         app.CustomDockerRestartPolicy,
			IsSPA:                             app.IsSPA,
			InjectBuildArgsToDockerfile:       app.InjectBuildArgsToDockerfile,
			UseBuildSecrets:                   app.UseBuildSecrets,
			IncludeSourceCommitInBuild:        app.IncludeSourceCommitInBuild,
			DockerImagesToKeep:                app.DockerImagesToKeep,
			IsConsistentContainerNameEnabled:  app.IsConsistentContainerNameEnabled,
			CustomInternalName:                app.CustomInternalName,
			IsGzipEnabled:                     app.IsGzipEnabled,
			IsStripPrefixEnabled:              app.IsStripPrefixEnabled,
			IsLogDrainEnabled:                 app.IsLogDrainEnabled,
			IsDebugEnabled:                    app.IsDebugEnabled,
			IsEnvSortingEnabled:               app.IsEnvSortingEnabled,
			IsPRDeploymentsPublicEnabled:      app.IsPRDeploymentsPublicEnabled,
			PreviewCanAccessProductionNetwork: app.PreviewCanAccessProductionNetwork,
			SkipRebuildIfUnchanged:            app.SkipRebuildIfUnchanged,
			GPUDriver:                         app.GPUDriver,
			GPUDeviceIDs:                      app.GPUDeviceIDs,
			GPUOptions:                        app.GPUOptions,
			CustomDockerMaxRestartCount:       app.CustomDockerMaxRestartCount,
			PreDeploymentCommandContainer:     app.PreDeploymentCommandContainer,
			PostDeploymentCommandContainer:    app.PostDeploymentCommandContainer,
			IsSwarmOnlyWorkerNodes:            app.IsSwarmOnlyWorkerNodes,
			IsIncludeTimestamps:               app.IsIncludeTimestamps,
			LogsLineLimit:                     app.LogsLineLimit,
		}
		if body.IsDisableBuildCache != nil {
			adv.IsDisableBuildCache = *body.IsDisableBuildCache
		}
		if body.IsGitShallowCloneEnabled != nil {
			adv.IsGitShallowCloneEnabled = *body.IsGitShallowCloneEnabled
		}
		if body.IsGitLFSEnabled != nil {
			adv.IsGitLFSEnabled = *body.IsGitLFSEnabled
		}
		if body.IsGPUEnabled != nil {
			adv.IsGPUEnabled = *body.IsGPUEnabled
		}
		if body.GPUCount != nil {
			adv.GPUCount = *body.GPUCount
		}
		if body.CustomDockerStopTimeout != nil {
			adv.CustomDockerStopTimeout = *body.CustomDockerStopTimeout
		}
		if body.CustomDockerRestartPolicy != nil {
			adv.CustomDockerRestartPolicy = strings.TrimSpace(*body.CustomDockerRestartPolicy)
		}
		if body.IsSPA != nil {
			adv.IsSPA = *body.IsSPA
		}
		if body.InjectBuildArgsToDockerfile != nil {
			adv.InjectBuildArgsToDockerfile = *body.InjectBuildArgsToDockerfile
		}
		if body.UseBuildSecrets != nil {
			adv.UseBuildSecrets = *body.UseBuildSecrets
		}
		if body.IncludeSourceCommitInBuild != nil {
			adv.IncludeSourceCommitInBuild = *body.IncludeSourceCommitInBuild
		}
		if body.DockerImagesToKeep != nil {
			adv.DockerImagesToKeep = *body.DockerImagesToKeep
		}
		if body.IsConsistentContainerNameEnabled != nil {
			adv.IsConsistentContainerNameEnabled = *body.IsConsistentContainerNameEnabled
		}
		if body.CustomInternalName != nil {
			adv.CustomInternalName = strings.TrimSpace(*body.CustomInternalName)
		}
		if body.IsGzipEnabled != nil {
			adv.IsGzipEnabled = *body.IsGzipEnabled
		}
		if body.IsStripPrefixEnabled != nil {
			adv.IsStripPrefixEnabled = *body.IsStripPrefixEnabled
		}
		if body.IsLogDrainEnabled != nil {
			adv.IsLogDrainEnabled = *body.IsLogDrainEnabled
		}
		if body.IsDebugEnabled != nil {
			adv.IsDebugEnabled = *body.IsDebugEnabled
		}
		if body.IsEnvSortingEnabled != nil {
			adv.IsEnvSortingEnabled = *body.IsEnvSortingEnabled
		}
		if body.IsPRDeploymentsPublicEnabled != nil {
			adv.IsPRDeploymentsPublicEnabled = *body.IsPRDeploymentsPublicEnabled
		}
		if body.PreviewCanAccessProductionNetwork != nil {
			adv.PreviewCanAccessProductionNetwork = *body.PreviewCanAccessProductionNetwork
		}
		if body.SkipRebuildIfUnchanged != nil {
			adv.SkipRebuildIfUnchanged = *body.SkipRebuildIfUnchanged
		}
		if body.GPUDriver != nil {
			adv.GPUDriver = strings.TrimSpace(*body.GPUDriver)
		}
		if body.GPUDeviceIDs != nil {
			adv.GPUDeviceIDs = *body.GPUDeviceIDs
		}
		if body.GPUOptions != nil {
			adv.GPUOptions = *body.GPUOptions
		}
		if body.CustomDockerMaxRestartCount != nil {
			adv.CustomDockerMaxRestartCount = *body.CustomDockerMaxRestartCount
		}
		if body.PreDeploymentCommandContainer != nil {
			adv.PreDeploymentCommandContainer = strings.TrimSpace(*body.PreDeploymentCommandContainer)
		}
		if body.PostDeploymentCommandContainer != nil {
			adv.PostDeploymentCommandContainer = strings.TrimSpace(*body.PostDeploymentCommandContainer)
		}
		if body.IsSwarmOnlyWorkerNodes != nil {
			adv.IsSwarmOnlyWorkerNodes = *body.IsSwarmOnlyWorkerNodes
		}
		if body.IsIncludeTimestamps != nil {
			adv.IsIncludeTimestamps = *body.IsIncludeTimestamps
		}
		if body.LogsLineLimit != nil {
			adv.LogsLineLimit = *body.LogsLineLimit
		}
		if err := a.Store.SetApplicationAdvancedSettings(r.Context(), teamID, appID, adv); err != nil {
			mapStoreErr(w, err)
			return
		}
	}
	// Re-fetch so response includes settings COALESCE fields.
	fresh, err := a.Store.GetApplication(r.Context(), teamID, appID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	payload := any(appWithLinks(fresh))
	if body.FQDN != nil || body.DockerComposeDomains != nil || body.DestinationID != nil {
		payload = attachDNSWarnings(payload, a.syncApplicationDNS(r.Context(), fresh))
	}
	writeJSON(w, http.StatusOK, payload)
}

func (a *API) handleRollbackApplication(w http.ResponseWriter, r *http.Request) {
	appID, err := uuid.Parse(chi.URLParam(r, "appID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	teamID := currentTeamID(r)
	deps, err := a.Store.ListDeployments(r.Context(), teamID, appID, 20)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	var prev *string
	finishedSeen := 0
	for _, d := range deps {
		if d.Status == "finished" && d.CommitSHA != "" {
			finishedSeen++
			// Skip the latest finished deployment; use the previous one.
			if finishedSeen < 2 {
				continue
			}
			sha := d.CommitSHA
			prev = &sha
			break
		}
	}
	// Rollback = redeploy a chosen finished commit (default: previous finished).
	var body struct {
		ForceRebuild   bool   `json:"force_rebuild"`
		CommitSHA      string `json:"commit_sha"`
		OverrideFreeze bool   `json:"override_freeze"`
	}
	if err := decodeJSONOptional(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	app, err := a.Store.GetApplication(r.Context(), teamID, appID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if a.stopIfFrozen(w, r, app.EnvironmentID, body.OverrideFreeze) {
		return
	}
	if app.DestinationID == nil {
		writeError(w, http.StatusBadRequest, "application has no destination")
		return
	}
	dest, err := a.Store.GetDestination(r.Context(), teamID, *app.DestinationID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	commit := strings.TrimSpace(body.CommitSHA)
	if commit == "" {
		if prev != nil {
			commit = *prev
		} else {
			writeError(w, http.StatusBadRequest, "no previous finished deployment to roll back to")
			return
		}
	} else {
		// Ensure the SHA was a finished deployment for this app.
		ok := false
		for _, d := range deps {
			if d.Status == "finished" && d.CommitSHA == commit {
				ok = true
				break
			}
		}
		if !ok {
			writeError(w, http.StatusBadRequest, "commit_sha is not a finished deployment for this application")
			return
		}
	}
	dep, err := a.Store.CreateDeployment(r.Context(), teamID, appID, &dest.ServerID, commit, "rollback", true, false, true, 0)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if err := a.Queue.Enqueue(worker.DeployJob{DeploymentID: dep.ID, TeamID: teamID, ForceRebuild: true}); err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, dep)
}

func uuidPtrChanged(newVal *string, current *uuid.UUID) bool {
	if newVal == nil {
		return false
	}
	v := strings.TrimSpace(*newVal)
	if current == nil {
		return v != ""
	}
	return !strings.EqualFold(v, current.String())
}

func stringPtrChanged(newVal *string, current string) bool {
	if newVal == nil {
		return false
	}
	return strings.TrimSpace(*newVal) != strings.TrimSpace(current)
}
