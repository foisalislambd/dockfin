const API_BASE = ''

export type User = { id: string; email: string; name: string }
export type Team = { id: string; name: string; personal: boolean; role?: string }

// GET /auth/me. is_instance_admin is top-level (not on the user object) and
// is the only gate for instance-wide settings; a team owner/admin role does
// not imply it. Optional because older backends omit it — callers must
// treat anything other than === true as not an instance admin.
export type MeResponse = {
  user: User
  team: Team
  teams: Team[]
  is_instance_admin?: boolean
}

export type DeleteResourceBody = {
  confirmation_name?: string
  password?: string
  delete_volumes?: boolean
  delete_configurations?: boolean
  delete_networks?: boolean
  docker_cleanup?: boolean
}

export const LAST_ENV_KEY = 'dockfin:last_environment_id'
export const LAST_TERM_SERVER_KEY = 'dockfin:last_terminal_server_id'

export type BackgroundJob = {
  id: string
  kind: string
  status: 'queued' | 'running' | 'succeeded' | 'failed' | 'cancelled' | string
  error?: string
  result?: { scan_id?: string; status?: string; message?: string; execution_id?: string }
}

export class ApiError extends Error {
  status: number
  code?: string
  constructor(status: number, message: string, code?: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
  }
}

export async function waitForJob(id: string, signal?: AbortSignal): Promise<BackgroundJob> {
  for (let i = 0; i < 120; i++) {
    if (signal?.aborted) throw new DOMException('Aborted', 'AbortError')
    const job = await api.job(id)
    if (job.status === 'succeeded' || job.status === 'failed' || job.status === 'cancelled') {
      if (job.status !== 'succeeded') throw new Error(job.error || `Job ${job.status}`)
      return job
    }
    await new Promise((resolve) => setTimeout(resolve, 1000))
  }
  throw new Error('The job is still running. Refresh in a moment to see the result.')
}

const UNAUTHORIZED_EXEMPT = [
  '/api/v1/auth/login',
  '/api/v1/auth/register',
  '/api/v1/auth/me',
  '/api/v1/auth/passkeys/login',
  '/api/v1/auth/forgot-password',
  '/api/v1/auth/reset-password',
  '/api/v1/invitations/preview',
]

function errorMessageFromBody(body: unknown, fallback: string): string {
  if (body && typeof body === 'object') {
    const err = (body as { error?: unknown; message?: unknown }).error
    if (typeof err === 'string' && err.trim()) return err
    const msg = (body as { message?: unknown }).message
    if (typeof msg === 'string' && msg.trim()) return msg
  }
  return fallback
}

// Step-up re-auth: when the API answers 403 step_up_required, the mounted
// StepUpPrompt asks for password/TOTP and the original request retries
// once. Without a mounted prompt the error surfaces as-is.
let stepUpHandler: (() => Promise<boolean>) | null = null
export function setStepUpHandler(handler: (() => Promise<boolean>) | null) {
  stepUpHandler = handler
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  try {
    return await requestOnce<T>(path, init)
  } catch (e) {
    if (
      e instanceof ApiError &&
      e.code === 'step_up_required' &&
      stepUpHandler &&
      !path.startsWith('/api/v1/auth/step-up')
    ) {
      if (await stepUpHandler()) {
        return requestOnce<T>(path, init)
      }
    }
    throw e
  }
}

async function requestOnce<T>(path: string, init?: RequestInit): Promise<T> {
  const headers = new Headers(init?.headers)
  if (!headers.has('Content-Type') && init?.body) {
    headers.set('Content-Type', 'application/json')
  }
  let res: Response
  try {
    res = await fetch(`${API_BASE}${path}`, {
      ...init,
      credentials: 'include',
      headers,
    })
  } catch (e) {
    if (e instanceof DOMException && e.name === 'AbortError') throw e
    throw new ApiError(0, 'Could not reach the Dockfin API. Check your connection and try again.')
  }
  if (!res.ok) {
    // HTTP/2 responses often have an empty statusText.
    let msg = res.statusText || `Request failed (${res.status})`
    let code: string | undefined
    try {
      const body: unknown = await res.json()
      msg = errorMessageFromBody(body, msg)
      if (body && typeof body === 'object') {
        const c = (body as { code?: unknown }).code
        if (typeof c === 'string' && c) code = c
      }
    } catch {
      /* non-JSON error body — keep status text */
    }
    // Don't emit for login/register/me — AuthProvider owns bootstrap; me 401 is expected when logged out
    if (res.status === 401 && !UNAUTHORIZED_EXEMPT.some((prefix) => path.startsWith(prefix))) {
      window.dispatchEvent(new CustomEvent('dockfin:unauthorized'))
    }
    throw new ApiError(res.status, msg, code)
  }
  if (res.status === 204) return undefined as T
  const text = await res.text()
  if (!text.trim()) return undefined as T
  try {
    return JSON.parse(text) as T
  } catch {
    throw new ApiError(res.status, 'The Dockfin API returned an unexpected response.')
  }
}

export type CreateServerBody = {
  name: string
  ip: string
  port?: number
  user_name?: string
  private_key_id?: string
  proxy_type?: string
  description?: string
  jump_host_id?: string
}

export type ProvisionServerBody = {
  cloud_token_id: string
  name: string
  region?: string
  size?: string
  image?: string
  private_key_id: string
  cloud_init_script_id?: string
  proxy_type?: string
  description?: string
}

export type CloudProviderDefaults = {
  provider: string
  region: string
  size: string
  image: string
}

export type ProvisionedInstance = {
  provider: string
  instance_id: string
  ssh_key_id: string
  ip: string
  region: string
  size: string
  image: string
}


// Streaming multipart upload with progress (fetch cannot report upload
// progress). Fields are appended before the file so the server knows
// restore/confirm/target before the file bytes arrive.
export type BackupImportResult = {
  status: string
  filename: string
  size_bytes: number
  execution_id?: string
  kind?: string
  volumes?: string[]
  host_paths?: string[]
  error?: string
}

function uploadBackup<T>(
  path: string,
  file: File,
  fields: Record<string, string>,
  onProgress?: (percent: number) => void,
): Promise<T> {
  return new Promise((resolve, reject) => {
    const form = new FormData()
    for (const [k, v] of Object.entries(fields)) form.append(k, v)
    form.append('file', file, file.name)
    const xhr = new XMLHttpRequest()
    xhr.open('POST', `${API_BASE}${path}`)
    xhr.withCredentials = true
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable && onProgress) {
        onProgress(Math.min(100, Math.round((e.loaded / e.total) * 100)))
      }
    }
    xhr.onload = () => {
      let body: unknown = null
      try {
        body = JSON.parse(xhr.responseText)
      } catch {
        /* non-JSON */
      }
      if (xhr.status >= 200 && xhr.status < 300) {
        resolve(body as T)
        return
      }
      if (xhr.status === 401) {
        window.dispatchEvent(new CustomEvent('dockfin:unauthorized'))
      }
      reject(new ApiError(xhr.status, errorMessageFromBody(body, `Request failed (${xhr.status})`)))
    }
    xhr.onerror = () =>
      reject(new ApiError(0, 'Could not reach the Dockfin API. Check your connection and try again.'))
    xhr.send(form)
  })
}

export const api = {
  health: () => request<{ status: string }>('/health'),
  version: () => request<{ version: string; name: string; license?: string }>('/api/v1/version'),
  me: () => request<MeResponse>('/api/v1/auth/me'),
  registrationStatus: () =>
    request<{ registration_enabled: boolean; setup_token_required?: boolean }>(
      '/api/v1/auth/registration',
    ),
  login: (email: string, password: string) =>
    request<{
      user?: User
      team?: Team
      teams?: Team[]
      status?: string
      challenge_id?: string
    }>('/api/v1/auth/login', {
      method: 'POST',
      body: JSON.stringify({ email, password }),
    }),
  login2FA: (body: { challenge_id: string; code?: string; recovery_code?: string }) =>
    request<{ user: User; team: Team; teams: Team[] }>('/api/v1/auth/login/2fa', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  passkeysEnabled: () => request<{ enabled: boolean }>('/api/v1/auth/passkeys/enabled'),
  passkeyLoginBegin: () =>
    request<{ session_id: string; options: { publicKey?: PublicKeyCredentialRequestOptions } }>(
      '/api/v1/auth/passkeys/login/begin',
      { method: 'POST' },
    ),
  passkeyLoginFinish: (session_id: string, credential: unknown) =>
    request<{
      user?: User
      team?: Team
      teams?: Team[]
      status?: string
      challenge_id?: string
    }>('/api/v1/auth/passkeys/login/finish', {
      method: 'POST',
      body: JSON.stringify({ session_id, credential }),
    }),
  passkeys: () =>
    request<{ passkeys: Array<{ id: string; name: string; created_at: string; last_used_at?: string }> }>(
      '/api/v1/auth/passkeys',
    ),
  passkeyRegisterBegin: () =>
    request<{ session_id: string; options: { publicKey?: PublicKeyCredentialCreationOptions } }>(
      '/api/v1/auth/passkeys/register/begin',
      { method: 'POST' },
    ),
  passkeyRegisterFinish: (session_id: string, name: string, credential: unknown) =>
    request<{ id: string; name: string }>('/api/v1/auth/passkeys/register/finish', {
      method: 'POST',
      body: JSON.stringify({ session_id, name, credential }),
    }),
  renamePasskey: (id: string, name: string) =>
    request<{ status: string }>(`/api/v1/auth/passkeys/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify({ name }),
    }),
  deletePasskey: (id: string) =>
    request<{ status: string }>(`/api/v1/auth/passkeys/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  setPasskeysEnabled: (enabled: boolean) =>
    request<{ enabled: boolean }>('/api/v1/settings/passkeys', {
      method: 'PUT',
      body: JSON.stringify({ enabled }),
    }),
  forgotPassword: (email: string) =>
    request<{ status: string }>('/api/v1/auth/forgot-password', {
      method: 'POST',
      body: JSON.stringify({ email }),
    }),
  resetPassword: (token: string, password: string) =>
    request<{ status: string }>('/api/v1/auth/reset-password', {
      method: 'POST',
      body: JSON.stringify({ token, password }),
    }),
  oauthProviders: () =>
    request<{ providers: Array<{ provider: string; name?: string }> }>(
      '/api/v1/auth/oauth/providers',
    ),
  stepUp: (body: { password?: string; code?: string }) =>
    request<{ status: string; step_up_window_seconds: number }>('/api/v1/auth/step-up', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  totpStatus: () => request<{ enabled: boolean }>('/api/v1/auth/2fa/status'),
  totpSetup: () =>
    request<{ secret: string; otpauth_url: string }>('/api/v1/auth/2fa/setup', { method: 'POST' }),
  totpEnable: (code: string) =>
    request<{ status: string; recovery_codes: string[] }>('/api/v1/auth/2fa/enable', {
      method: 'POST',
      body: JSON.stringify({ code }),
    }),
  totpDisable: (body: { password?: string; code?: string }) =>
    request<{ status: string }>('/api/v1/auth/2fa/disable', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  createTeam: (name: string, description = '') =>
    request<{ team: Team }>('/api/v1/teams', {
      method: 'POST',
      body: JSON.stringify({ name, description }),
    }),
  register: (name: string, email: string, password: string, setupToken?: string) =>
    request<{
      user: User
      team: Team
      registration_disabled?: boolean
      server?: Server
      bootstrap?: {
        server: Server
        public_ip?: string
        validated?: boolean
        proxy_started?: boolean
        message?: string
      }
      bootstrap_error?: string
    }>('/api/v1/auth/register', {
      method: 'POST',
      body: JSON.stringify({ name, email, password, setup_token: setupToken || undefined }),
    }),
  bootstrapSelf: (start_proxy = true) =>
    request<{
      server: Server
      private_key_id: string
      public_ip: string
      validated: boolean
      proxy_started: boolean
      message?: string
    }>('/api/v1/servers/bootstrap-self', {
      method: 'POST',
      body: JSON.stringify({ start_proxy }),
    }),
  logout: () => request('/api/v1/auth/logout', { method: 'POST' }),
  switchTeam: (team_id: string) =>
    request<{ status: string }>('/api/v1/auth/switch-team', {
      method: 'POST',
      body: JSON.stringify({ team_id }),
    }),
  teams: () => request<{ teams: Team[] }>('/api/v1/teams'),

  servers: () => request<{ servers: Server[] }>('/api/v1/servers'),
  getServer: (id: string) => request<Server>(`/api/v1/servers/${encodeURIComponent(id)}`),
  createServer: (body: CreateServerBody) =>
    request<Server>('/api/v1/servers', { method: 'POST', body: JSON.stringify(body) }),
  deleteServer: (id: string) =>
    request<{ status: string }>(`/api/v1/servers/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  validateServer: (id: string) =>
    request<{ reachable?: boolean; usable?: boolean; error?: string }>(
      `/api/v1/servers/${encodeURIComponent(id)}/validate`,
      { method: 'POST' },
    ),
  startProxy: (id: string) =>
    request(`/api/v1/servers/${encodeURIComponent(id)}/proxy/start`, { method: 'POST' }),
  stopProxy: (id: string) =>
    request(`/api/v1/servers/${encodeURIComponent(id)}/proxy/stop`, { method: 'POST' }),
  proxyLogs: (id: string, tail = 200) =>
    request<{ logs: string; error?: string }>(`/api/v1/servers/${encodeURIComponent(id)}/proxy/logs?tail=${encodeURIComponent(String(tail))}`),
  listProxyDynamic: (id: string) =>
    request<{ configurations: ServerProxyConfiguration[] }>(`/api/v1/servers/${encodeURIComponent(id)}/proxy/dynamic`),
  upsertProxyDynamic: (id: string, body: { name: string; value: string }) =>
    request<ServerProxyConfiguration>(`/api/v1/servers/${encodeURIComponent(id)}/proxy/dynamic`, {
      method: 'PUT',
      body: JSON.stringify(body),
    }),
  deleteProxyDynamic: (serverId: string, configId: string) =>
    request<{ status: string }>(`/api/v1/servers/${encodeURIComponent(serverId)}/proxy/dynamic/${encodeURIComponent(configId)}`, {
      method: 'DELETE',
    }),
  getServerOps: (id: string) => request<ServerOpsSettings>(`/api/v1/servers/${encodeURIComponent(id)}/ops`),
  serverTraffic: (id: string, range = '24h') =>
    request<TrafficReport>(`/api/v1/servers/${encodeURIComponent(id)}/traffic?range=${encodeURIComponent(range)}`),
  githubRunners: (id: string) =>
    request<{ config: GithubRunnerConfig | null; executions: GithubRunnerExecution[] }>(
      `/api/v1/servers/${encodeURIComponent(id)}/github-runners`,
    ),
  saveGithubRunners: (id: string, body: GithubRunnerConfigInput) =>
    request<GithubRunnerConfig>(`/api/v1/servers/${encodeURIComponent(id)}/github-runners`, {
      method: 'PUT',
      body: JSON.stringify(body),
    }),
  applicationTraffic: (id: string, range = '24h') =>
    request<TrafficReport>(`/api/v1/applications/${encodeURIComponent(id)}/traffic?range=${encodeURIComponent(range)}`),
  serviceTraffic: (id: string, range = '24h') =>
    request<TrafficReport>(`/api/v1/services/${encodeURIComponent(id)}/traffic?range=${encodeURIComponent(range)}`),
  patchServerOps: (id: string, body: Partial<ServerOpsSettings>) =>
    request<{ status: string; warnings?: string[] }>(`/api/v1/servers/${encodeURIComponent(id)}/ops`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  cloudflareTunnelAction: (
    id: string,
    action: 'install' | 'restart' | 'stop' | 'status',
    cloudflare_tunnel_token?: string,
  ) =>
    request<{ status: string; enabled?: boolean }>(
      `/api/v1/servers/${encodeURIComponent(id)}/cloudflare-tunnel/${encodeURIComponent(action)}`,
      { method: 'POST', body: JSON.stringify({ cloudflare_tunnel_token }) },
    ),
  checkServerPatches: (id: string) =>
    request<{ output: string; count: number }>(`/api/v1/servers/${encodeURIComponent(id)}/patches/check`, {
      method: 'POST',
    }),
  sentinelAction: (id: string, action: 'install' | 'restart' | 'stop') =>
    request<{ status: string; sentinel_token?: string }>(`/api/v1/servers/${encodeURIComponent(id)}/sentinel/${encodeURIComponent(action)}`, {
      method: 'POST',
    }),
  rotateSentinelToken: (id: string) =>
    request<{ sentinel_token: string }>(`/api/v1/servers/${encodeURIComponent(id)}/sentinel/rotate-token`, {
      method: 'POST',
    }),
  sentinelLogs: (id: string, tail = 200) =>
    request<{ logs: string; error?: string }>(`/api/v1/servers/${encodeURIComponent(id)}/sentinel/logs?tail=${encodeURIComponent(String(tail))}`),
  runDockerCleanup: (id: string) =>
    request<{ job: BackgroundJob; execution_id: string; status: string }>(
      `/api/v1/servers/${encodeURIComponent(id)}/docker-cleanup`,
      { method: 'POST' },
    ),
  job: (id: string) => request<BackgroundJob>(`/api/v1/jobs/${encodeURIComponent(id)}`),
  jobs: () => request<{ jobs: BackgroundJob[] }>('/api/v1/jobs'),
  deletions: () =>
    request<{
      deletions: Array<{
        resource_type: string
        resource_id: string
        name: string
        status: string
        error: string
      }>
    }>('/api/v1/deletions'),
  retryDeletion: (resource_type: string, resource_id: string) =>
    request<{ status: string }>('/api/v1/deletions/retry', {
      method: 'POST',
      body: JSON.stringify({ resource_type, resource_id }),
    }),
  forgetDeletion: (resource_type: string, resource_id: string) =>
    request<{ status: string }>('/api/v1/deletions/forget', {
      method: 'POST',
      body: JSON.stringify({ resource_type, resource_id }),
    }),
  dockerCleanupExecutions: (id: string, limit = 50) =>
    request<{ executions: DockerCleanupExecution[] }>(
      `/api/v1/servers/${encodeURIComponent(id)}/docker-cleanup/executions?limit=${encodeURIComponent(String(limit))}`,
    ),

  keys: () => request<{ private_keys: Key[] }>('/api/v1/private-keys'),
  getKey: (id: string) => request<Key>(`/api/v1/private-keys/${encodeURIComponent(id)}`),
  createKey: (name: string, private_key: string, description = '') =>
    request<Key>('/api/v1/private-keys', {
      method: 'POST',
      body: JSON.stringify({ name, private_key, description }),
    }),
  generateKey: (type: 'ed25519' | 'rsa' = 'ed25519', name = '', description = '') =>
    request<Key>('/api/v1/private-keys/generate', {
      method: 'POST',
      body: JSON.stringify({ type, name, description }),
    }),
  updateKey: (id: string, name: string, description = '') =>
    request<Key>(`/api/v1/private-keys/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify({ name, description }),
    }),
  deleteKey: (id: string) =>
    request<{ status: string }>(`/api/v1/private-keys/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  cleanupUnusedKeys: () =>
    request<{ status: string; deleted: number }>('/api/v1/private-keys/cleanup-unused', {
      method: 'POST',
    }),

  cloudTokens: () => request<{ cloud_tokens: CloudProviderToken[] }>('/api/v1/cloud-tokens'),
  getCloudToken: (id: string) => request<CloudProviderToken>(`/api/v1/cloud-tokens/${encodeURIComponent(id)}`),
  createCloudToken: (body: {
    provider: 'hetzner' | 'digitalocean' | 'vultr' | 'cloudflare' | 'hostinger'
    name: string
    description?: string
    token: string
    validate?: boolean
  }) =>
    request<CloudProviderToken>('/api/v1/cloud-tokens', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  updateCloudToken: (
    id: string,
    body: { name: string; description?: string; token?: string },
  ) =>
    request<CloudProviderToken>(`/api/v1/cloud-tokens/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  deleteCloudToken: (id: string) =>
    request<{ status: string }>(`/api/v1/cloud-tokens/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  validateCloudToken: (id: string) =>
    request<{ status: string }>(`/api/v1/cloud-tokens/${encodeURIComponent(id)}/validate`, { method: 'POST' }),
  syncCloudflareZones: (id: string) =>
    request<{ zones: { id: string; name: string }[]; retained: string[] }>(
      `/api/v1/cloud-tokens/${encodeURIComponent(id)}/dns-zones/sync`,
      { method: 'POST' },
    ),
  cloudProviderDefaults: (id: string) =>
    request<CloudProviderDefaults>(`/api/v1/cloud-tokens/${encodeURIComponent(id)}/defaults`),
  provisionServer: (body: ProvisionServerBody) =>
    request<{ server: Server; cloud: ProvisionedInstance }>(
      `/api/v1/cloud-tokens/${encodeURIComponent(body.cloud_token_id)}/provision`,
      { method: 'POST', body: JSON.stringify(body) },
    ),

  cloudInitScripts: () =>
    request<{ cloud_init_scripts: CloudInitScript[] }>('/api/v1/cloud-init-scripts'),
  getCloudInitScript: (id: string) =>
    request<CloudInitScript>(`/api/v1/cloud-init-scripts/${encodeURIComponent(id)}`),
  createCloudInitScript: (name: string, script: string) =>
    request<CloudInitScript>('/api/v1/cloud-init-scripts', {
      method: 'POST',
      body: JSON.stringify({ name, script }),
    }),
  updateCloudInitScript: (id: string, name: string, script: string) =>
    request<CloudInitScript>(`/api/v1/cloud-init-scripts/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify({ name, script }),
    }),
  deleteCloudInitScript: (id: string) =>
    request<{ status: string }>(`/api/v1/cloud-init-scripts/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  integrationTokens: () =>
    request<{ integration_tokens: IntegrationToken[] }>('/api/v1/integration-tokens'),
  createIntegrationToken: (body: {
    provider: 'doppler' | 'infisical' | 'vault'
    name: string
    token: string
    metadata?: IntegrationTokenMetadata
    validate?: boolean
  }) =>
    request<IntegrationToken>('/api/v1/integration-tokens', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  deleteIntegrationToken: (id: string) =>
    request<{ status: string }>(`/api/v1/integration-tokens/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  validateIntegrationToken: (id: string) =>
    request<{ status: string }>(`/api/v1/integration-tokens/${encodeURIComponent(id)}/validate`, { method: 'POST' }),
  integrationTokenKeys: (id: string, settings: SecretManagerSettings) =>
    request<{ keys: string[] }>(`/api/v1/integration-tokens/${encodeURIComponent(id)}/keys`, {
      method: 'POST',
      body: JSON.stringify({ settings }),
    }),
  secretManager: (resourceType: string, resourceId: string) =>
    request<SecretManagerLink>(
      `/api/v1/secret-manager?resource_type=${encodeURIComponent(resourceType)}&resource_id=${encodeURIComponent(resourceId)}`,
    ),
  saveSecretManager: (body: {
    resource_type: string
    resource_id: string
    integration_token_id: string
    settings: SecretManagerSettings
  }) =>
    request<SecretManagerLink>('/api/v1/secret-manager', {
      method: 'PUT',
      body: JSON.stringify(body),
    }),
  deleteSecretManager: (resourceType: string, resourceId: string) =>
    request<{ status: string }>(
      `/api/v1/secret-manager?resource_type=${encodeURIComponent(resourceType)}&resource_id=${encodeURIComponent(resourceId)}`,
      { method: 'DELETE' },
    ),
  importSecretManager: (resourceType: string, resourceId: string) =>
    request<{ imported: string[]; skipped: string[]; existing: string[] }>('/api/v1/secret-manager/import', {
      method: 'POST',
      body: JSON.stringify({ resource_type: resourceType, resource_id: resourceId }),
    }),

  projects: () => request<{ projects: Project[] }>('/api/v1/projects'),
  getProject: (id: string) => request<Project>(`/api/v1/projects/${encodeURIComponent(id)}`),
  createProject: (name: string, description = '') =>
    request<{ project: Project; environment: Environment }>('/api/v1/projects', {
      method: 'POST',
      body: JSON.stringify({ name, description }),
    }),
  updateProject: (id: string, name: string, description = '') =>
    request<Project>(`/api/v1/projects/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify({ name, description }),
    }),
  deleteProject: (id: string, body?: DeleteResourceBody) =>
    request<{ status: string }>(`/api/v1/projects/${encodeURIComponent(id)}`, {
      method: 'DELETE',
      body: body ? JSON.stringify(body) : undefined,
    }),
  environments: (projectId: string) =>
    request<{ environments: Environment[] }>(`/api/v1/projects/${encodeURIComponent(projectId)}/environments`),
  getEnvironment: (projectId: string, envId: string) =>
    request<Environment>(`/api/v1/projects/${encodeURIComponent(projectId)}/environments/${encodeURIComponent(envId)}`),
  getEnvironmentById: (envId: string) => request<Environment>(`/api/v1/environments/${encodeURIComponent(envId)}`),
  moveResource: (body: {
    resource_type: 'application' | 'database' | 'service'
    resource_id: string
    environment_id: string
  }) =>
    request<{ status: string; environment_id: string }>('/api/v1/resources/move', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  createEnvironment: (projectId: string, name: string, description = '') =>
    request<Environment>(`/api/v1/projects/${encodeURIComponent(projectId)}/environments`, {
      method: 'POST',
      body: JSON.stringify({ name, description }),
    }),
  updateEnvironment: (projectId: string, envId: string, name: string, description = '') =>
    request<Environment>(`/api/v1/projects/${encodeURIComponent(projectId)}/environments/${encodeURIComponent(envId)}`, {
      method: 'PATCH',
      body: JSON.stringify({ name, description }),
    }),
  setDeployFreeze: (projectId: string, envId: string, frozen: boolean, reason = '') =>
    request<Environment>(`/api/v1/projects/${encodeURIComponent(projectId)}/environments/${encodeURIComponent(envId)}/freeze`, {
      method: 'PUT',
      body: JSON.stringify({ frozen, reason }),
    }),
  overview: () => request<TeamOverview>('/api/v1/overview'),
  deleteEnvironment: (projectId: string, envId: string, body?: DeleteResourceBody) =>
    request<{ status: string }>(`/api/v1/projects/${encodeURIComponent(projectId)}/environments/${encodeURIComponent(envId)}`, {
      method: 'DELETE',
      body: body ? JSON.stringify(body) : undefined,
    }),
  cloneEnvironment: (projectId: string, envId: string, name: string, description = '') =>
    request<{
      environment: Environment
      applications: number
      databases: number
      services: number
    }>(`/api/v1/projects/${encodeURIComponent(projectId)}/environments/${encodeURIComponent(envId)}/clone`, {
      method: 'POST',
      body: JSON.stringify({ name, description }),
    }),
  environmentTags: (projectId: string, envId: string) =>
    request<{
      resource_tags: Array<{ resource_type: string; resource_id: string; tags: Tag[] }>
    }>(`/api/v1/projects/${encodeURIComponent(projectId)}/environments/${encodeURIComponent(envId)}/tags`),

  tags: () => request<{ tags: Tag[] }>('/api/v1/tags'),
  createTag: (name: string, color = '#14b8a6') =>
    request<Tag>('/api/v1/tags', { method: 'POST', body: JSON.stringify({ name, color }) }),
  deleteTag: (id: string) => request<{ status: string }>(`/api/v1/tags/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  attachTag: (body: {
    tag_id?: string
    name?: string
    color?: string
    resource_type: string
    resource_id: string
  }) => request<{ tags: Tag[] }>('/api/v1/tags/attach', { method: 'POST', body: JSON.stringify(body) }),
  detachTag: (tagId: string, resource_type: string, resource_id: string) =>
    request<{ status: string }>(
      `/api/v1/tags/${encodeURIComponent(tagId)}/attach?resource_type=${encodeURIComponent(resource_type)}&resource_id=${encodeURIComponent(resource_id)}`,
      { method: 'DELETE' },
    ),
  tagResources: (tagId: string) =>
    request<{ resources: TaggedResource[] }>(`/api/v1/tags/${encodeURIComponent(tagId)}/resources`),

  applications: (environment_id?: string) =>
    request<{ applications: Application[] }>(
      `/api/v1/applications${environment_id ? `?environment_id=${encodeURIComponent(environment_id)}` : ''}`,
    ),
  application: (id: string) => request<Application>(`/api/v1/applications/${encodeURIComponent(id)}`),
  createApplication: (body: Record<string, unknown>) =>
    request<Application>('/api/v1/applications', { method: 'POST', body: JSON.stringify(body) }),
  deleteApplication: (id: string, body?: DeleteResourceBody) =>
    request<{ job: BackgroundJob; status: string }>(`/api/v1/applications/${encodeURIComponent(id)}`, {
      method: 'DELETE',
      body: body ? JSON.stringify(body) : undefined,
    }),
  updateApplication: (id: string, body: Record<string, unknown>) =>
    request<Application & { dns_warnings?: string[] }>(`/api/v1/applications/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  maintenance: (kind: 'applications' | 'services', id: string) =>
    request<{
      maintenance_enabled: boolean
      maintenance_message: string
    }>(`/api/v1/${encodeURIComponent(kind)}/${encodeURIComponent(id)}/maintenance`),
  setMaintenance: (kind: 'applications' | 'services', id: string, enabled: boolean, message: string) =>
    request<{ maintenance_enabled: boolean; maintenance_message: string; warnings?: string[] }>(
      `/api/v1/${encodeURIComponent(kind)}/${encodeURIComponent(id)}/maintenance`,
      { method: 'PUT', body: JSON.stringify({ enabled, message }) },
    ),
  containerFiles: (kind: 'applications' | 'services' | 'databases', id: string, path: string, container?: string) =>
    request<{ path: string; container: string; entries: ContainerFile[] }>(
      `/api/v1/${encodeURIComponent(kind)}/${encodeURIComponent(id)}/files?path=${encodeURIComponent(path)}${container ? `&container=${encodeURIComponent(container)}` : ''}`,
    ),
  readContainerFile: (kind: 'applications' | 'services' | 'databases', id: string, path: string, container?: string) =>
    request<{ path: string; container: string; size: number; content: string }>(
      `/api/v1/${encodeURIComponent(kind)}/${encodeURIComponent(id)}/files/content?path=${encodeURIComponent(path)}${container ? `&container=${encodeURIComponent(container)}` : ''}`,
    ),
  writeContainerFile: (kind: 'applications' | 'services' | 'databases', id: string, body: { path: string; container?: string; content: string }) =>
    request<{ status: string }>(`/api/v1/${encodeURIComponent(kind)}/${encodeURIComponent(id)}/files/content`, { method: 'PUT', body: JSON.stringify(body) }),
  mkdirContainer: (kind: 'applications' | 'services' | 'databases', id: string, body: { path: string; container?: string }) =>
    request<{ status: string }>(`/api/v1/${encodeURIComponent(kind)}/${encodeURIComponent(id)}/files/mkdir`, { method: 'POST', body: JSON.stringify(body) }),
  deleteContainerFile: (kind: 'applications' | 'services' | 'databases', id: string, body: { path: string; container?: string; confirm: string }) =>
    request<{ status: string }>(`/api/v1/${encodeURIComponent(kind)}/${encodeURIComponent(id)}/files/content`, { method: 'DELETE', body: JSON.stringify(body) }),
  flushDatabaseCache: (id: string) =>
    request<{ status: string; output: string }>(`/api/v1/databases/${encodeURIComponent(id)}/flush-cache`, {
      method: 'POST',
      body: JSON.stringify({ confirm: 'FLUSH' }),
    }),
  serverHealth: (id: string) => request<ServerHealth>(`/api/v1/servers/${encodeURIComponent(id)}/health`),
  checkServerHealth: (id: string) =>
    request<{ health: ServerHealth; notices: Array<{ type: string; title: string; message: string }>; warnings?: string[] }>(
      `/api/v1/servers/${encodeURIComponent(id)}/health/check`,
      { method: 'POST' },
    ),
  detectPublicIP: () =>
    request<{ public_ipv4: string; public_ipv6: string }>('/api/v1/settings/detect-public-ip', { method: 'POST' }),
  deployApplication: (id: string, force_rebuild = false, override_freeze = false) =>
    request<Deployment>(`/api/v1/applications/${encodeURIComponent(id)}/deploy`, {
      method: 'POST',
      body: JSON.stringify({ force_rebuild, override_freeze }),
    }),
  startApplication: (id: string) =>
    request<Application>(`/api/v1/applications/${encodeURIComponent(id)}/start`, { method: 'POST' }),
  stopApplication: (id: string) =>
    request<Application>(`/api/v1/applications/${encodeURIComponent(id)}/stop`, { method: 'POST' }),
  restartApplication: (id: string) =>
    request<Application>(`/api/v1/applications/${encodeURIComponent(id)}/restart`, { method: 'POST' }),
  applicationContainers: (id: string) =>
    request<{ containers: string[] }>(`/api/v1/applications/${encodeURIComponent(id)}/containers`),
  applicationBackups: (id: string) =>
    request<{ backup_executions: BackupExecution[] }>(`/api/v1/applications/${encodeURIComponent(id)}/backups`),
  runApplicationBackup: (id: string, s3StorageIds?: string[]) =>
    request<BackupExecution>(`/api/v1/applications/${encodeURIComponent(id)}/backups`, {
      method: 'POST',
      body: s3StorageIds?.length ? JSON.stringify({ s3_storage_ids: s3StorageIds }) : undefined,
    }),
  importApplicationBackup: (
    id: string,
    file: File,
    opts: { restore: boolean; volume?: string },
    onProgress?: (percent: number) => void,
  ) =>
    uploadBackup<BackupImportResult>(
      `/api/v1/applications/${encodeURIComponent(id)}/backups/import`,
      file,
      {
        restore: String(opts.restore),
        confirm: String(opts.restore),
        ...(opts.volume ? { volume: opts.volume } : {}),
      },
      onProgress,
    ),
  restoreApplicationBackupFromS3: (
    id: string,
    body: { execution_id: string; s3_storage_id: string; confirm: boolean },
  ) =>
    request<{ status: string; filename: string }>(
      `/api/v1/applications/${encodeURIComponent(id)}/backups/restore-from-s3`,
      { method: 'POST', body: JSON.stringify(body) },
    ),
  additionalDestinations: (id: string) =>
    request<{ destination_ids: string[] }>(`/api/v1/applications/${encodeURIComponent(id)}/additional-destinations`),
  setAdditionalDestinations: (id: string, destination_ids: string[]) =>
    request<{ destination_ids: string[] }>(`/api/v1/applications/${encodeURIComponent(id)}/additional-destinations`, {
      method: 'PUT',
      body: JSON.stringify({ destination_ids }),
    }),
  applicationMetrics: (id: string) =>
    request<{ containers: AppContainerMetric[] }>(`/api/v1/applications/${encodeURIComponent(id)}/metrics`),
  serviceMetrics: (id: string) =>
    request<{ containers: AppContainerMetric[] }>(`/api/v1/services/${encodeURIComponent(id)}/metrics`),
  databaseMetrics: (id: string) =>
    request<{ containers: AppContainerMetric[] }>(`/api/v1/databases/${encodeURIComponent(id)}/metrics`),
  listAppVolumes: (id: string) =>
    request<{ volumes: AppVolume[] }>(`/api/v1/applications/${encodeURIComponent(id)}/volumes`),
  upsertAppVolume: (
    id: string,
    body: { name: string; mount_path: string; host_path?: string; is_file?: boolean; content?: string },
  ) =>
    request<AppVolume>(`/api/v1/applications/${encodeURIComponent(id)}/volumes`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  deleteAppVolume: (id: string, volumeId: string) =>
    request<{ status: string }>(`/api/v1/applications/${encodeURIComponent(id)}/volumes/${encodeURIComponent(volumeId)}`, {
      method: 'DELETE',
    }),
  listResourceVolumes: (resource: 'application' | 'database', id: string) =>
    request<{ volumes: AppVolume[] }>(volumeURL(resource, id)),
  getResourceVolume: (resource: 'application' | 'database', id: string, volumeId: string) =>
    request<AppVolume>(`${volumeURL(resource, id)}/${encodeURIComponent(volumeId)}`),
  upsertResourceVolume: (
    resource: 'application' | 'database',
    id: string,
    body: { name: string; mount_path: string; host_path?: string; is_file?: boolean; content?: string },
  ) =>
    request<AppVolume>(volumeURL(resource, id), {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  deleteResourceVolume: (resource: 'application' | 'database', id: string, volumeId: string) =>
    request<{ status: string }>(`${volumeURL(resource, id)}/${encodeURIComponent(volumeId)}`, { method: 'DELETE' }),
  detectCompose: (body: {
    git_repository: string
    git_branch?: string
    git_source_id?: string
    private_key_id?: string
  }) =>
    request<{ location: string; candidates: string[] }>('/api/v1/applications/detect-compose', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  detectComposeForApp: (id: string, save = true) =>
    request<{ location: string; candidates: string[]; saved?: boolean }>(
      `/api/v1/applications/${encodeURIComponent(id)}/detect-compose`,
      { method: 'POST', body: JSON.stringify({ save }) },
    ),
  loadComposeForApp: (
    id: string,
    body?: { base_directory?: string; docker_compose_location?: string },
  ) =>
    request<{
      location: string
      base_directory: string
      docker_compose_raw: string
      docker_compose: string
      docker_compose_domains: Record<string, { domain: string; port?: number }>
      units: Array<{ name: string; image: string }>
      volumes: Array<{
        service: string
        name: string
        mount_path: string
        host_path?: string
        type: string
      }>
      application: Application
    }>(`/api/v1/applications/${encodeURIComponent(id)}/load-compose`, {
      method: 'POST',
      body: JSON.stringify(body || {}),
    }),
  rollbackApplication: (id: string, force_rebuild = true, commit_sha?: string, override_freeze = false) =>
    request<Deployment>(`/api/v1/applications/${encodeURIComponent(id)}/rollback`, {
      method: 'POST',
      body: JSON.stringify({ force_rebuild, commit_sha: commit_sha || undefined, override_freeze }),
    }),
  restoreApplicationBackup: (id: string, body: { execution_id?: string; filename?: string }) =>
    request<{ status: string; filename: string }>(`/api/v1/applications/${encodeURIComponent(id)}/backups/restore`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  cloneApplication: (id: string, body: { name?: string; environment_id?: string }) =>
    request<Application>(`/api/v1/applications/${encodeURIComponent(id)}/clone`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  deployPreview: (
    id: string,
    body: {
      pull_request_id: number
      pull_request_title?: string
      git_branch?: string
      commit_sha?: string
      force_rebuild?: boolean
    },
  ) =>
    request<{ preview: ApplicationPreview; deployment_id: string; status: string }>(
      `/api/v1/applications/${encodeURIComponent(id)}/previews/deploy`,
      { method: 'POST', body: JSON.stringify(body) },
    ),
  stopCleanupApplication: (id: string) =>
    request<Application>(`/api/v1/applications/${encodeURIComponent(id)}/stop-cleanup`, { method: 'POST' }),
  listApplicationImages: (id: string) =>
    request<{ images: string[] }>(`/api/v1/applications/${encodeURIComponent(id)}/images`),
  resourceTags: (resource_type: string, resource_id: string) =>
    request<{ tags: Tag[] }>(
      `/api/v1/resource-tags?resource_type=${encodeURIComponent(resource_type)}&resource_id=${encodeURIComponent(resource_id)}`,
    ),
  listPreviews: (appId: string) =>
    request<{ previews: ApplicationPreview[] }>(`/api/v1/applications/${encodeURIComponent(appId)}/previews`),
  deletePreview: (appId: string, prId: number) =>
    request<{ job: BackgroundJob; status: string }>(`/api/v1/applications/${encodeURIComponent(appId)}/previews/${encodeURIComponent(prId)}`, {
      method: 'DELETE',
    }),
  setWebhookSecret: (id: string, secret = '') =>
    request<{ secret: string }>(`/api/v1/applications/${encodeURIComponent(id)}/webhook-secret`, {
      method: 'POST',
      body: JSON.stringify({ secret }),
    }),
  deployments: (appId: string) =>
    request<{ deployments: Deployment[] }>(`/api/v1/applications/${encodeURIComponent(appId)}/deployments`),
  getDeployment: (id: string) => request<Deployment>(`/api/v1/deployments/${encodeURIComponent(id)}`),
  cancelDeployment: (id: string) =>
    request<{ status: string }>(`/api/v1/deployments/${encodeURIComponent(id)}/cancel`, { method: 'POST' }),

  envVars: (resourceType: string, resourceId: string, reveal = false, isPreview?: boolean) =>
    request<{ environment_variables: EnvVar[] }>(
      `/api/v1/env-vars?resource_type=${encodeURIComponent(resourceType)}&resource_id=${encodeURIComponent(resourceId)}${reveal ? '&reveal=1' : ''}${
        isPreview === undefined ? '' : `&is_preview=${isPreview ? 'true' : 'false'}`
      }`,
    ),
  upsertEnvVar: (body: {
    resource_type: string
    resource_id: string
    key: string
    value: string
    is_runtime?: boolean
    is_buildtime?: boolean
    is_literal?: boolean
    is_multiline?: boolean
    is_locked?: boolean
    is_preview?: boolean
    is_build_secret?: boolean
    comment?: string
    keep_value?: boolean
  }) => request<EnvVar>('/api/v1/env-vars', { method: 'POST', body: JSON.stringify(body) }),
  lockEnvVar: (id: string, locked: boolean) =>
    request<EnvVar>(`/api/v1/env-vars/${encodeURIComponent(id)}/lock`, {
      method: 'POST',
      body: JSON.stringify({ locked }),
    }),
  deleteEnvVar: (id: string) =>
    request(`/api/v1/env-vars/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  importEnvVars: (body: EnvImportBody & { resource_type: string; resource_id: string }) =>
    request<EnvImportResult>('/api/v1/env-vars/import', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  exportEnvVars: (resourceType: string, resourceId: string, isPreview = false) =>
    request<EnvExportResult>(
      `/api/v1/env-vars/export?resource_type=${encodeURIComponent(resourceType)}&resource_id=${encodeURIComponent(resourceId)}${isPreview ? '&is_preview=true' : ''}`,
    ),
  importSharedEnvVars: (body: EnvImportBody & { scope_type: string; scope_id?: string }) =>
    request<EnvImportResult>('/api/v1/shared-env-vars/import', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  exportSharedEnvVars: (scopeType = 'team', scopeId?: string) =>
    request<EnvExportResult>(
      `/api/v1/shared-env-vars/export?scope_type=${encodeURIComponent(scopeType)}${scopeId ? `&scope_id=${encodeURIComponent(scopeId)}` : ''}`,
    ),
  envVarValue: (id: string) =>
    request<{ id: string; key: string; value: string; has_value: boolean }>(
      `/api/v1/env-vars/${encodeURIComponent(id)}/value`,
    ),
  sharedEnvVarValue: (id: string) =>
    request<{ id: string; key: string; value: string; has_value: boolean }>(
      `/api/v1/shared-env-vars/${encodeURIComponent(id)}/value`,
    ),
  serverExec: (id: string, command: string) =>
    request<{ stdout?: string; stderr?: string; output?: string; error?: string; exit_error?: boolean }>(
      `/api/v1/servers/${encodeURIComponent(id)}/exec`,
      { method: 'POST', body: JSON.stringify({ command }) },
    ),

  sharedEnvVars: (scope_type = 'team', scope_id?: string, reveal = false) =>
    request<{ shared_environment_variables: SharedEnvVar[] }>(
      `/api/v1/shared-env-vars?scope_type=${encodeURIComponent(scope_type)}${scope_id ? `&scope_id=${encodeURIComponent(scope_id)}` : ''}${reveal ? '&reveal=1' : ''}`,
    ),
  upsertSharedEnvVar: (body: {
    scope_type: string
    scope_id?: string
    key: string
    value: string
    is_literal?: boolean
  }) =>
    request<SharedEnvVar>('/api/v1/shared-env-vars', {
      method: 'POST',
      body: JSON.stringify(body),
    }),

  databases: (environment_id?: string) =>
    request<{ databases: Database[] }>(
      `/api/v1/databases${environment_id ? `?environment_id=${encodeURIComponent(environment_id)}` : ''}`,
    ),
  getDatabase: (id: string) => request<Database>(`/api/v1/databases/${encodeURIComponent(id)}`),
  createDatabase: (body: Record<string, unknown>) =>
    request<{ database: Database; password: string }>('/api/v1/databases', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  updateDatabase: (
    id: string,
    body: {
      name?: string
      description?: string
      image?: string
      is_public?: boolean
      public_port?: number | null
      enable_ssl?: boolean
      destination_id?: string
      sqlite_databases?: string
    },
  ) => request<Database>(`/api/v1/databases/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(body) }),
  connectSqliteApplication: (id: string, application_id: string, mount_path?: string) =>
    request<{ status: string; compose?: string; mount_path?: string; host_path?: string }>(
      `/api/v1/databases/${encodeURIComponent(id)}/connect-application`,
      { method: 'POST', body: JSON.stringify({ application_id, mount_path }) },
    ),
  databaseTLS: (id: string) =>
    request<{
      enabled: boolean
      supported: boolean
      common_name?: string
      valid_until?: string
      subject_alternative_names?: string[]
      ca_common_name?: string
      ca_valid_until?: string
    }>(`/api/v1/databases/${encodeURIComponent(id)}/tls`),
  databaseCA: (id: string) =>
    request<{ common_name: string; certificate: string }>(`/api/v1/databases/${encodeURIComponent(id)}/tls/ca`),
  regenerateDatabaseTLS: (id: string) =>
    request<{ status: string }>(`/api/v1/databases/${encodeURIComponent(id)}/tls/regenerate`, { method: 'POST' }),
  databaseInitScripts: (id: string) =>
    request<{ supported: boolean; scripts: { filename: string; content: string }[] }>(
      `/api/v1/databases/${encodeURIComponent(id)}/init-scripts`,
    ),
  saveDatabaseInitScripts: (id: string, scripts: { filename: string; content: string }[]) =>
    request<{ supported: boolean; scripts: { filename: string; content: string }[] }>(
      `/api/v1/databases/${encodeURIComponent(id)}/init-scripts`,
      { method: 'PUT', body: JSON.stringify({ scripts }) },
    ),
  startDatabase: (id: string) =>
    request(`/api/v1/databases/${encodeURIComponent(id)}/start`, { method: 'POST' }),
  stopDatabase: (id: string) =>
    request(`/api/v1/databases/${encodeURIComponent(id)}/stop`, { method: 'POST' }),
  deleteDatabase: (id: string, body?: DeleteResourceBody) =>
    request<{ job: BackgroundJob; status: string }>(`/api/v1/databases/${encodeURIComponent(id)}`, {
      method: 'DELETE',
      body: body ? JSON.stringify(body) : undefined,
    }),
  importDatabaseBackup: (
    dbId: string,
    file: File,
    opts: { restore: boolean },
    onProgress?: (percent: number) => void,
  ) =>
    uploadBackup<BackupImportResult>(
      `/api/v1/databases/${encodeURIComponent(dbId)}/backups/import`,
      file,
      { restore: String(opts.restore), confirm: String(opts.restore) },
      onProgress,
    ),
  restoreDatabaseBackupFromS3: (
    dbId: string,
    body: { execution_id: string; s3_storage_id: string; confirm: boolean },
  ) =>
    request<{ status: string; filename: string }>(
      `/api/v1/databases/${encodeURIComponent(dbId)}/backups/restore-from-s3`,
      { method: 'POST', body: JSON.stringify(body) },
    ),

  services: (environment_id?: string) =>
    request<{ services: Service[] }>(
      `/api/v1/services${environment_id ? `?environment_id=${encodeURIComponent(environment_id)}` : ''}`,
    ),
  getService: (id: string) => request<Service>(`/api/v1/services/${encodeURIComponent(id)}`),
  serviceDomains: (id: string) =>
    request<{ domains: ServiceDomain[] }>(`/api/v1/services/${encodeURIComponent(id)}/domains`),
  createServiceDomain: (id: string, body: ServiceDomainInput) =>
    request<ServiceDomain & { dns_warnings?: string[] }>(`/api/v1/services/${encodeURIComponent(id)}/domains`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  updateServiceDomain: (id: string, domainId: string, body: ServiceDomainInput) =>
    request<ServiceDomain & { dns_warnings?: string[] }>(`/api/v1/services/${encodeURIComponent(id)}/domains/${encodeURIComponent(domainId)}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  deleteServiceDomain: (id: string, domainId: string) =>
    request<{ status: string; dns_warnings?: string[] }>(`/api/v1/services/${encodeURIComponent(id)}/domains/${encodeURIComponent(domainId)}`, { method: 'DELETE' }),
  updateService: (
    id: string,
    body: {
      name?: string
      description?: string
      fqdn?: string
      docker_compose_raw?: string
      is_force_https?: boolean
    },
  ) => request<Service>(`/api/v1/services/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(body) }),
  serviceContainers: (id: string) =>
    request<{ containers: string[] }>(`/api/v1/services/${encodeURIComponent(id)}/containers`),
  stopService: (id: string) =>
    request<Service>(`/api/v1/services/${encodeURIComponent(id)}/stop`, { method: 'POST' }),
  restartService: (id: string) =>
    request<Service>(`/api/v1/services/${encodeURIComponent(id)}/restart`, { method: 'POST' }),
  deleteService: (id: string, body?: DeleteResourceBody) =>
    request<{ job: BackgroundJob; status: string }>(`/api/v1/services/${encodeURIComponent(id)}`, {
      method: 'DELETE',
      body: body ? JSON.stringify(body) : undefined,
    }),
  templates: () => request<{ templates: Template[] }>('/api/v1/services/templates'),
  createService: (body: Record<string, unknown>) =>
    request<Service>('/api/v1/services', { method: 'POST', body: JSON.stringify(body) }),
  deployService: (id: string) =>
    request(`/api/v1/services/${encodeURIComponent(id)}/deploy`, { method: 'POST' }),
  serviceWebhook: (id: string) =>
    request<{
      uuid: string
      has_secret: boolean
      deploy_url: string
      deploy_webhook_url: string
    }>(`/api/v1/services/${encodeURIComponent(id)}/webhook`),
  setServiceWebhookSecret: (id: string, secret = '') =>
    request<{ secret: string }>(`/api/v1/services/${encodeURIComponent(id)}/webhook-secret`, {
      method: 'POST',
      body: JSON.stringify({ secret }),
    }),
  /** Live SSE deploy — calls onLine for each event; resolves with final status. */
  deployServiceStream: async (
    id: string,
    onLine: (ev: { stage: string; line: string; status?: string }) => void,
    signal?: AbortSignal,
    overrideFreeze = false,
  ): Promise<{ status: string }> => {
    const freeze = overrideFreeze ? '&override_freeze=1' : ''
    const res = await fetch(`${API_BASE}/api/v1/services/${encodeURIComponent(id)}/deploy?stream=1${freeze}`, {
      method: 'POST',
      credentials: 'include',
      headers: { Accept: 'text/event-stream' },
      signal,
    })
    if (!res.ok || !res.body) {
      let msg = res.statusText || `Request failed (${res.status})`
      try {
        msg = errorMessageFromBody(await res.json(), msg)
      } catch {
        /* ignore */
      }
      if (res.status === 401) window.dispatchEvent(new CustomEvent('dockfin:unauthorized'))
      throw new ApiError(res.status, msg)
    }
    const reader = res.body.getReader()
    const decoder = new TextDecoder()
    let buffer = ''
    let finalStatus = 'running'
    const handleChunk = (chunk: string) => {
      const dataLines = chunk
        .split('\n')
        .filter((l) => l.startsWith('data:'))
        .map((l) => l.replace(/^data:\s?/, ''))
      if (!dataLines.length) return
      const raw = dataLines.join('\n')
      try {
        const ev = JSON.parse(raw) as { stage?: unknown; line?: unknown; status?: unknown }
        const line = typeof ev.line === 'string' ? ev.line : raw
        const status = typeof ev.status === 'string' ? ev.status : undefined
        onLine({ stage: typeof ev.stage === 'string' ? ev.stage : '', line, status })
        if (status === 'failed') {
          finalStatus = 'failed'
          throw new ApiError(500, line || 'Deploy failed')
        }
        if (status === 'finished' || status === 'succeeded' || ev.stage === 'done') {
          finalStatus = 'finished'
        }
      } catch (e) {
        if (e instanceof ApiError) throw e
        onLine({ stage: '', line: raw })
      }
    }
    try {
      for (;;) {
        const { done, value } = await reader.read()
        if (done) break
        buffer = (buffer + decoder.decode(value, { stream: true })).replace(/\r\n/g, '\n')
        const parts = buffer.split('\n\n')
        buffer = parts.pop() || ''
        for (const chunk of parts) handleChunk(chunk)
      }
      if (buffer.trim()) handleChunk(buffer)
    } finally {
      await reader.cancel().catch(() => undefined)
    }
    return { status: finalStatus }
  },

  destinations: () => request<{ destinations: Destination[] }>('/api/v1/destinations'),

  s3Storages: () => request<{ s3_storages: S3Storage[] }>('/api/v1/s3-storages'),
  createS3Storage: (body: {
    name: string
    endpoint: string
    bucket: string
    region?: string
    access_key: string
    secret_key: string
    path_style?: boolean
  }) =>
    request<S3Storage>('/api/v1/s3-storages', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  deleteS3Storage: (id: string) =>
    request<{ status: string }>(`/api/v1/s3-storages/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  dockerRegistries: () =>
    request<{ docker_registries: DockerRegistry[] }>('/api/v1/docker-registries'),
  createDockerRegistry: (body: {
    name: string
    url?: string
    username?: string
    password?: string
  }) =>
    request<DockerRegistry>('/api/v1/docker-registries', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  updateDockerRegistry: (
    id: string,
    body: { name?: string; url?: string; username?: string; password?: string },
  ) =>
    request<DockerRegistry>(`/api/v1/docker-registries/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  deleteDockerRegistry: (id: string) =>
    request<{ status: string }>(`/api/v1/docker-registries/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  notifications: () => request<{ notifications: NotificationSetting[] }>('/api/v1/notifications'),
  upsertNotification: (channel: string, body: { enabled: boolean; config: unknown; events?: string[] }) =>
    request<{ status: string }>(`/api/v1/notifications/${encodeURIComponent(channel)}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    }),
  testNotification: (channel: string, body?: { email?: string }) =>
    request<{ status: string }>(`/api/v1/notifications/${encodeURIComponent(channel)}/test`, {
      method: 'POST',
      body: JSON.stringify(body || {}),
    }),
  notificationDeliveries: (limit = 50) =>
    request<{ deliveries: NotificationDelivery[] }>(
      `/api/v1/notifications/deliveries?limit=${limit}`,
    ),
  favorites: () => request<{ favorites: Favorite[] }>('/api/v1/favorites'),
  toggleFavorite: (resourceType: string, resourceId: string, starred?: boolean) =>
    request<{ resource_type: string; resource_id: string; starred: boolean }>(
      '/api/v1/favorites/toggle',
      {
        method: 'POST',
        body: JSON.stringify({
          resource_type: resourceType,
          resource_id: resourceId,
          ...(starred === undefined ? {} : { starred }),
        }),
      },
    ),
  alertRules: () => request<{ alert_rules: AlertRule[] }>('/api/v1/alert-rules'),
  createAlertRule: (body: AlertRuleBody) =>
    request<AlertRule>('/api/v1/alert-rules', { method: 'POST', body: JSON.stringify(body) }),
  updateAlertRule: (id: string, body: AlertRuleBody) =>
    request<AlertRule>(`/api/v1/alert-rules/${encodeURIComponent(id)}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    }),
  deleteAlertRule: (id: string) =>
    request<{ status: string }>(`/api/v1/alert-rules/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),

  instanceSettings: () => request<{ settings: InstanceSettings }>('/api/v1/settings'),
  updaterStatus: () => request<{ updater: UpdaterInfo }>('/api/v1/settings/updater'),
  panelHTTPSStatus: () => request<PanelHTTPSInfo>('/api/v1/settings/https'),
  panelHTTPSRenew: () =>
    request<PanelHTTPSInfo>('/api/v1/settings/https/renew', {
      method: 'POST',
      body: JSON.stringify({}),
    }),
  panelHTTPSToggle: (enabled: boolean) =>
    request<PanelHTTPSInfo>('/api/v1/settings/https/toggle', {
      method: 'POST',
      body: JSON.stringify({ enabled }),
    }),
  triggerUpdate: () =>
    request<{ status: string; image: string }>('/api/v1/settings/updater/update', {
      method: 'POST',
      body: JSON.stringify({}),
    }),
  patchInstanceSettings: (body: Partial<InstanceSettingsPatch>) =>
    request<{ settings: InstanceSettings; panel_route_warning?: string }>('/api/v1/settings', {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  oauthSettings: () => request<{ oauth_settings: OauthSetting[] }>('/api/v1/settings/oauth'),
  patchOauthSetting: (provider: string, body: Partial<OauthSettingPatch>) =>
    request<{ oauth_setting: OauthSetting }>(`/api/v1/settings/oauth/${encodeURIComponent(provider)}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  instanceBackup: () =>
    request<{
      backup: InstanceBackupConfig
      runtime: {
        container: string
        detected_container: string
        data_dir: string
        backup_dir: string
        db_password_set: boolean
      }
      executions: BackupExecution[]
    }>('/api/v1/settings/backup'),
  configureInstanceBackup: () =>
    request<{ backup: InstanceBackupConfig; status: string }>('/api/v1/settings/backup/configure', {
      method: 'POST',
    }),
  patchInstanceBackup: (body: Partial<InstanceBackupPatch>) =>
    request<{ backup: InstanceBackupConfig }>('/api/v1/settings/backup', {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  runInstanceBackup: () =>
    request<{ job: BackgroundJob; status: string }>('/api/v1/settings/backup/run', { method: 'POST' }),
  instanceBackupExecutions: () =>
    request<{ executions: BackupExecution[] }>('/api/v1/settings/backup/executions'),

  teamMembers: () => request<{ members: TeamMember[] }>('/api/v1/team/members'),
  memberProjects: (userId: string) =>
    request<{ projects: Array<{ project_id: string; permission: string }> }>(
      `/api/v1/team/members/${encodeURIComponent(userId)}/projects`,
    ),
  setMemberProjects: (
    userId: string,
    body: { access_scope: 'all' | 'projects'; projects: Array<{ project_id: string; permission: string }> },
  ) =>
    request<{ access_scope: string; projects: Array<{ project_id: string; permission: string }> }>(
      `/api/v1/team/members/${encodeURIComponent(userId)}/projects`,
      { method: 'PUT', body: JSON.stringify(body) },
    ),
  removeTeamMember: (userId: string) =>
    request<{ status: string }>(`/api/v1/team/members/${encodeURIComponent(userId)}`, { method: 'DELETE' }),
  teamInvitations: () => request<{ invitations: TeamInvitation[] }>('/api/v1/team/invitations'),
  createInvitation: (email: string, role = 'member') =>
    request<{ invitation: TeamInvitation; token: string; invite_url: string }>(
      '/api/v1/team/invitations',
      {
        method: 'POST',
        body: JSON.stringify({ email, role }),
      },
    ),
  previewInvitation: (token: string) =>
    request<{
      status: string
      invitation: { email: string; role: string; team_name: string; expires_at: string }
    }>(`/api/v1/invitations/preview?token=${encodeURIComponent(token)}`),
  deleteInvitation: (id: string) =>
    request<{ status: string }>(`/api/v1/team/invitations/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  acceptInvitation: (token: string) =>
    request<{ status: string; team: Team }>('/api/v1/team/invitations/accept', {
      method: 'POST',
      body: JSON.stringify({ token }),
    }),

  apiTokens: () => request<{ api_tokens: ApiToken[] }>('/api/v1/api-tokens'),
  createApiToken: (name: string, abilities: string[] = ['*'], expires_in_days?: number) =>
    request<{ api_token: ApiToken; token: string }>('/api/v1/api-tokens', {
      method: 'POST',
      body: JSON.stringify({ name, abilities, expires_in_days }),
    }),
  deleteApiToken: (id: string) =>
    request<{ status: string }>(`/api/v1/api-tokens/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  patchApiToken: (id: string, body: { name?: string; abilities?: string[]; paused?: boolean; expires_in_days?: number }) =>
    request<{ api_token: ApiToken }>(`/api/v1/api-tokens/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  rollApiToken: (id: string) =>
    request<{ api_token: ApiToken; token: string }>(`/api/v1/api-tokens/${encodeURIComponent(id)}/roll`, { method: 'POST' }),

  // MCP (Model Context Protocol) access for AI agents. Token create/revoke
  // are sensitive actions: a 403 step_up_required is handled by the mounted
  // StepUpPrompt + request() retry, same as API tokens.
  mcpTokens: () => request<{ tokens: McpToken[] }>('/api/v1/mcp-tokens'),
  createMcpToken: (body: { name: string; scopes: McpScope[]; expires_days: number | null }) =>
    request<{ token: McpToken; plaintext: string }>('/api/v1/mcp-tokens', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  deleteMcpToken: (id: string) =>
    request<void>(`/api/v1/mcp-tokens/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  mcpTools: () => request<{ tools: McpTool[]; count: number }>('/api/v1/mcp/tools'),
  mcpActivity: () => request<{ activity: McpActivity[] }>('/api/v1/mcp/activity'),

  scheduledBackups: () => request<{ scheduled_backups: ScheduledBackup[] }>('/api/v1/scheduled-backups'),
  createScheduledBackup: (body: {
    resource_type: string
    resource_id: string
    s3_storage_id?: string
    s3_storage_ids?: string[]
    volume_id?: string
    frequency?: string
    retention?: number
  }) =>
    request<ScheduledBackup>('/api/v1/scheduled-backups', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  updateScheduledBackup: (
    id: string,
    body: {
      frequency?: string
      retention?: number
      enabled?: boolean
      s3_storage_id?: string | null
      s3_storage_ids?: string[]
    },
  ) =>
    request<ScheduledBackup>(`/api/v1/scheduled-backups/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  deleteScheduledBackup: (id: string) =>
    request<{ status: string }>(`/api/v1/scheduled-backups/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  databaseBackups: (dbId: string) =>
    request<{ backup_executions: BackupExecution[] }>(`/api/v1/databases/${encodeURIComponent(dbId)}/backups`),
  runDatabaseBackup: (dbId: string, s3StorageIds?: string[]) =>
    request<BackupExecution>(`/api/v1/databases/${encodeURIComponent(dbId)}/backups`, {
      method: 'POST',
      body: s3StorageIds?.length ? JSON.stringify({ s3_storage_ids: s3StorageIds }) : undefined,
    }),
  restoreDatabaseBackup: (dbId: string, body: { execution_id?: string; filename?: string }) =>
    request<{ status: string; filename: string }>(`/api/v1/databases/${encodeURIComponent(dbId)}/backups/restore`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  serviceBackups: (id: string) =>
    request<{ backup_executions: BackupExecution[] }>(`/api/v1/services/${encodeURIComponent(id)}/backups`),
  runServiceBackup: (id: string, s3StorageIds?: string[]) =>
    request<BackupExecution>(`/api/v1/services/${encodeURIComponent(id)}/backups`, {
      method: 'POST',
      body: s3StorageIds?.length ? JSON.stringify({ s3_storage_ids: s3StorageIds }) : undefined,
    }),
  importServiceBackup: (
    id: string,
    file: File,
    opts: { restore: boolean; volume?: string },
    onProgress?: (percent: number) => void,
  ) =>
    uploadBackup<BackupImportResult>(
      `/api/v1/services/${encodeURIComponent(id)}/backups/import`,
      file,
      {
        restore: String(opts.restore),
        confirm: String(opts.restore),
        ...(opts.volume ? { volume: opts.volume } : {}),
      },
      onProgress,
    ),
  restoreServiceBackupFromS3: (
    id: string,
    body: { execution_id: string; s3_storage_id: string; confirm: boolean },
  ) =>
    request<{ status: string; filename: string }>(
      `/api/v1/services/${encodeURIComponent(id)}/backups/restore-from-s3`,
      { method: 'POST', body: JSON.stringify(body) },
    ),
  restoreServiceBackup: (id: string, body: { execution_id?: string; filename?: string }) =>
    request<{ status: string; filename: string }>(`/api/v1/services/${encodeURIComponent(id)}/backups/restore`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  restoreInstanceBackup: (body: { execution_id?: string; filename?: string; confirm: string }) =>
    request<{ status: string; filename: string }>('/api/v1/settings/backup/restore', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  auditLogs: (params?: {
    q?: string
    action?: string
    category?: string
    resource_type?: string
    limit?: number
    offset?: number
  }) => {
    const q = new URLSearchParams()
    if (params?.q) q.set('q', params.q)
    if (params?.action) q.set('action', params.action)
    if (params?.category) q.set('category', params.category)
    if (params?.resource_type) q.set('resource_type', params.resource_type)
    if (params?.limit) q.set('limit', String(params.limit))
    if (params?.offset) q.set('offset', String(params.offset))
    const qs = q.toString()
    return request<{ audit_logs: AuditLog[]; total: number; limit: number; offset: number }>(
      `/api/v1/audit-logs${qs ? `?${qs}` : ''}`,
    )
  },
  updateMemberRole: (userId: string, role: string) =>
    request<{ status: string; role: string }>(`/api/v1/team/members/${encodeURIComponent(userId)}`, {
      method: 'PATCH',
      body: JSON.stringify({ role }),
    }),
  cloudflareDNS: (body: { hostname: string; server_id?: string; token_id?: string; ipv4?: string }) =>
    request<{ zone: string; name: string; type: string; content: string; action: string }>(
      '/api/v1/domains/cloudflare',
      { method: 'POST', body: JSON.stringify(body) },
    ),
  scheduledTasks: (params?: { resource_type?: string; resource_id?: string }) => {
    const q = new URLSearchParams()
    if (params?.resource_type) q.set('resource_type', params.resource_type)
    if (params?.resource_id) q.set('resource_id', params.resource_id)
    const qs = q.toString()
    return request<{ scheduled_tasks: ScheduledTask[] }>(
      `/api/v1/scheduled-tasks${qs ? `?${qs}` : ''}`,
    )
  },
  createScheduledTask: (body: {
    resource_type?: string
    resource_id: string
    name: string
    command: string
    frequency: string
    container_name?: string
  }) =>
    request<ScheduledTask>('/api/v1/scheduled-tasks', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  patchScheduledTask: (
    id: string,
    body: {
      name?: string
      command?: string
      frequency?: string
      container_name?: string
      enabled?: boolean
    },
  ) =>
    request<ScheduledTask>(`/api/v1/scheduled-tasks/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  deleteScheduledTask: (id: string) =>
    request<{ status: string }>(`/api/v1/scheduled-tasks/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  runScheduledTask: (id: string) =>
    request<{ execution_id: string; status: string }>(`/api/v1/scheduled-tasks/${encodeURIComponent(id)}/run`, {
      method: 'POST',
    }),
  scheduledTaskExecutions: (id: string) =>
    request<{ executions: ScheduledTaskExecution[] }>(
      `/api/v1/scheduled-tasks/${encodeURIComponent(id)}/executions`,
    ),
  scheduledTaskExecutionsForTeam: (status?: string, limit = 50) =>
    request<{ executions: ScheduledTaskExecutionWithTask[] }>(
      `/api/v1/scheduled-task-executions?${new URLSearchParams({
        ...(status ? { status } : {}),
        limit: String(limit),
      }).toString()}`,
    ),
  dockerCleanupExecutionsForTeam: (status?: string, limit = 50) =>
    request<{ executions: DockerCleanupExecution[] }>(
      `/api/v1/docker-cleanup-executions?${new URLSearchParams({
        ...(status ? { status } : {}),
        limit: String(limit),
      }).toString()}`,
    ),
  serverImages: (id: string) =>
    request<{
      images: Array<{ repository: string; tag: string; id: string; size: string; created: string }>
      truncated?: boolean
    }>(`/api/v1/servers/${encodeURIComponent(id)}/images`),
  serverMetrics: (id: string, limit = 60, live = false) =>
    request<{ metrics: ServerMetric[] }>(
      `/api/v1/servers/${encodeURIComponent(id)}/metrics?limit=${encodeURIComponent(String(limit))}${live ? '&live=1' : ''}`,
    ),

  patchServerSettings: (
    id: string,
    body: {
      is_build_server?: boolean
      is_swarm_manager?: boolean
      wildcard_domain?: string
      magic_domain?: string
      public_ip?: string
      jump_host_id?: string | null
    },
  ) =>
    request<{ status: string }>(`/api/v1/servers/${encodeURIComponent(id)}/settings`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  generateDomain: (body: {
    name: string
    destination_id?: string
    server_id?: string
    resource_id?: string
  }) =>
    request<{ fqdn: string; url: string }>('/api/v1/domains/generate', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  checkDomainDNS: (body: {
    domains: string
    destination_id?: string
    server_id?: string
    expected_ip?: string
  }) =>
    request<{
      ok: boolean
      validation_enabled: boolean
      expected_ip: string
      resolvers: string[]
      results: Array<{
        host: string
        expected_ip: string
        resolved_ips: string[]
        matched: boolean
        cloudflare: boolean
        resolvers: string[]
        error?: string
        skip_validation?: boolean
      }>
      instructions: Array<{ type: string; name: string; value: string; host: string }>
    }>('/api/v1/domains/check', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  createDestination: (
    serverId: string,
    body: { name: string; kind?: string; network?: string },
  ) =>
    request<Destination>(`/api/v1/servers/${encodeURIComponent(serverId)}/destinations`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  createTerminal: (serverId: string, container?: string, attach?: boolean) =>
    request<{ session_id: string }>(`/api/v1/servers/${encodeURIComponent(serverId)}/terminal`, {
      method: 'POST',
      body: JSON.stringify({ container: container || '', attach: Boolean(attach) }),
    }),
  fleetMetrics: () =>
    request<{
      servers: Array<{
        server_id: string
        name: string
        ip: string
        reachable: boolean
        proxy_type: string
        proxy_status: string
        cpu_percent?: number | null
        memory_used_bytes?: number | null
        memory_total_bytes?: number | null
        disk_used_bytes?: number | null
        disk_total_bytes?: number | null
        recorded_at?: string | null
      }>
    }>('/api/v1/fleet/metrics'),
  transferServer: (serverId: string, teamId: string, confirm: string) =>
    request<{
      server_id: string
      applications: number
      services: number
      databases: number
      projects: number
      projects_split: number
      warnings: string[]
    }>(`/api/v1/servers/${encodeURIComponent(serverId)}/transfer`, {
      method: 'POST',
      body: JSON.stringify({ team_id: teamId, confirm }),
    }),
  exportServer: (serverId: string) => request<Record<string, unknown>>(`/api/v1/servers/${encodeURIComponent(serverId)}/export`),
  exportBundle: (serverId: string, passphrase: string) =>
    request<{ bundle: string }>(`/api/v1/servers/${encodeURIComponent(serverId)}/bundle`, {
      method: 'POST',
      body: JSON.stringify({ passphrase }),
    }),
  importBundle: (passphrase: string, bundle: string) =>
    request<{ server_id: string; projects: number; applications: number; services: number; databases: number }>(
      '/api/v1/server-bundles',
      { method: 'POST', body: JSON.stringify({ passphrase, bundle }) },
    ),
  imageScanPolicy: () => request<{ enabled: boolean; gate: string }>('/api/v1/settings/image-scanning'),
  setImageScanPolicy: (enabled: boolean, gate: string) =>
    request<{ enabled: boolean; gate: string }>('/api/v1/settings/image-scanning', {
      method: 'PUT',
      body: JSON.stringify({ enabled, gate }),
    }),
  imageScans: () =>
    request<{
      scans: Array<{
        id: string
        resource_type: string
        resource_id: string
        image_ref: string
        status: string
        critical: number
        high: number
        medium: number
        low: number
        unknown: number
        findings: Array<{ id: string; severity: string; package: string; version: string; fixed_version?: string }>
        candidates?: {
          image?: string
          current_tag?: string
          patch?: string
          line?: string
          major?: string
          floating?: boolean
          digests?: Record<string, string>
          note?: string
        }
        error?: string
        created_at: string
      }>
    }>('/api/v1/image-scans'),
  imageCandidates: (scanId: string) =>
    request<{
      image: string
      current_tag: string
      patch?: string
      line?: string
      major?: string
      floating?: boolean
      digests?: Record<string, string>
      note: string
    }>(`/api/v1/image-scans/${encodeURIComponent(scanId)}/candidates`, { method: 'POST', body: '{}' }),
  imageUpgrade: (appId: string, confirm: string, tag?: string) =>
    request<{ id: string }>(`/api/v1/applications/${encodeURIComponent(appId)}/image-upgrade`, {
      method: 'POST',
      body: JSON.stringify({ confirm, tag: tag || '' }),
    }),
  scanApplication: (appId: string, image?: string) =>
    request<BackgroundJob>(`/api/v1/applications/${encodeURIComponent(appId)}/image-scans`, {
      method: 'POST',
      body: JSON.stringify({ image: image || '' }),
    }),
  ignoreVuln: (vulnId: string, reason: string) =>
    request<{ status: string }>('/api/v1/image-scans/ignores', {
      method: 'POST',
      body: JSON.stringify({ vuln_id: vulnId, reason }),
    }),
  importServer: (privateKeyId: string, server: Record<string, unknown>) =>
    request<{ server: { id: string } }>('/api/v1/server-imports', {
      method: 'POST',
      body: JSON.stringify({ private_key_id: privateKeyId, server }),
    }),
  gitScan: (repository: string, branch?: string, token?: string) =>
    request<{
      scan: { build_pack: string; dockerfile?: string; compose_file?: string; publish_directory?: string; reasons: string[] }
      files: number
    }>('/api/v1/git/scan', {
      method: 'POST',
      body: JSON.stringify({ repository, branch, token }),
    }),
  gitlabSystemHooks: () =>
    request<{ hooks: Array<{ id: string; gitlab_url: string; hook_id?: number; created_at: string }> }>(
      '/api/v1/gitlab/system-hooks',
    ),
  createGitLabSystemHook: (gitlab_url: string, token: string) =>
    request<{ hook: { id: string; gitlab_url: string } }>('/api/v1/gitlab/system-hooks', {
      method: 'POST',
      body: JSON.stringify({ gitlab_url, token }),
    }),
  deleteGitLabSystemHook: (id: string) =>
    request<{ status: string }>(`/api/v1/gitlab/system-hooks/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  hostingerOptions: (tokenId: string) =>
    request<{
      virtual_machines: Array<{ id: number; state: string; ipv4?: Array<{ address: string }> }>
      catalog: Array<{ id?: string; name?: string }>
      limits: string[]
    }>(`/api/v1/cloud-tokens/${encodeURIComponent(tokenId)}/hostinger`),
  hostingerLink: (tokenId: string, body: { virtual_machine_id: number; name?: string; private_key_id?: string; proxy_type?: string }) =>
    request<{ server: { id: string } }>(`/api/v1/cloud-tokens/${encodeURIComponent(tokenId)}/hostinger/link`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  hostingerPurchase: (
    tokenId: string,
    body: {
      confirm: string
      item_id: string
      data_center_id: number
      template_id: number
      hostname?: string
      name?: string
      private_key_id: string
      proxy_type?: string
    },
  ) =>
    request<{ server?: { id: string }; status?: string; message?: string; virtual_machine_id?: number }>(
      `/api/v1/cloud-tokens/${encodeURIComponent(tokenId)}/hostinger/purchase`,
      { method: 'POST', body: JSON.stringify(body) },
    ),

  gitSources: () => request<{ git_sources: GitSource[] }>('/api/v1/git-sources'),
  getGitSource: (id: string) => request<GitSource>(`/api/v1/git-sources/${encodeURIComponent(id)}`),
  createGitSource: (body: {
    name: string
    provider?: string
    organization?: string
    app_id?: string
    slug?: string
    private_key?: string
    client_id?: string
    client_secret?: string
    webhook_secret?: string
    html_url?: string
    api_url?: string
    custom_user?: string
    custom_port?: number
  }) =>
    request<GitSource>('/api/v1/git-sources', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  updateGitSource: (id: string, body: Record<string, unknown>) =>
    request<GitSource>(`/api/v1/git-sources/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  deleteGitSource: (id: string) =>
    request<{ status: string }>(`/api/v1/git-sources/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  gitSourceInstallURL: (id: string) =>
    request<{ install_url: string; state: string }>(`/api/v1/git-sources/${encodeURIComponent(id)}/install-url`),
  gitSourceManifest: (
    id: string,
    opts?: { endpoint?: string; preview?: boolean },
  ) => {
    const q = new URLSearchParams()
    if (opts?.endpoint) q.set('endpoint', opts.endpoint)
    if (opts?.preview === false) q.set('preview', '0')
    const qs = q.toString()
    return request<{
      state: string
      action_url: string
      manifest: Record<string, unknown>
      endpoint: string
    }>(`/api/v1/git-sources/${encodeURIComponent(id)}/manifest${qs ? `?${qs}` : ''}`)
  },
  gitSourceRepositories: (id: string, page = 1) =>
    request<{ repositories: Record<string, unknown>[]; page: number; count: number }>(
      `/api/v1/git-sources/${encodeURIComponent(id)}/repositories?page=${encodeURIComponent(String(page))}`,
    ),
  gitSourceRepositoriesAll: (id: string) =>
    request<{ repositories: Record<string, unknown>[]; count: number }>(
      `/api/v1/git-sources/${encodeURIComponent(id)}/repositories?all=1`,
    ),
  gitSourceBranches: (id: string, owner: string, repo: string) =>
    request<{ branches: string[] }>(
      `/api/v1/git-sources/${encodeURIComponent(id)}/repositories/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/branches`,
    ),
  gitSourceApplications: (id: string) =>
    request<{
      applications: Array<{
        id: string
        name: string
        environment_id: string
        project_id: string
        project_name: string
        environment_name: string
        build_pack: string
      }>
    }>(`/api/v1/git-sources/${encodeURIComponent(id)}/applications`),
}

export type Server = {
  id: string
  name: string
  ip: string
  port: number
  user_name: string
  is_reachable: boolean
  is_usable: boolean
  docker_version: string
  proxy_type: string
  proxy_status: string
  description?: string
  is_build_server?: boolean
  is_swarm_manager?: boolean
  wildcard_domain?: string
  magic_domain?: string
  public_ip?: string
  jump_host_id?: string | null
  private_key_id?: string | null
  host_key_fingerprint?: string
  host_key_type?: string
}
export type ServerOpsSettings = {
  sentinel_enabled: boolean
  sentinel_token?: string
  sentinel_metrics_refresh_rate_seconds: number
  docker_cleanup_frequency: string
  docker_cleanup_threshold: number
  force_docker_cleanup: boolean
  cloudflare_tunnel_token?: string
  cloudflare_tunnel_enabled: boolean
  log_drain_enabled: boolean
  log_drain_type?: string
  log_drain_config?: string
  ca_certificate?: string
  terminal_acl_user_ids: string[]
  traffic_analytics_enabled?: boolean
  traffic_sample_threshold?: number
  traffic_retention_days?: number
  traffic_ip_mode?: 'full' | 'anonymized' | 'off' | string
  disk_usage_notification_threshold?: number
  proxy_catchall_enabled?: boolean
  proxy_catchall_url?: string
  proxy_catchall_permanent?: boolean
}
export type GithubRunnerConfig = {
  id: string
  git_source_id: string
  git_source_name?: string
  organization?: string
  labels: string[]
  enabled: boolean
  allow_pull_requests: boolean
  max_runners: number
  docker_mode: 'none' | 'dind' | string
  runner_image: string
  cpu_limit: string
  memory_limit: string
  queue_wait_minutes: number
  idle_timeout_minutes: number
  job_timeout_minutes: number
}

export type GithubRunnerConfigInput = {
  git_source_id: string
  labels: string
  enabled: boolean
  allow_pull_requests: boolean
  max_runners: number
  docker_mode: string
  runner_image: string
  cpu_limit: string
  memory_limit: string
  queue_wait_minutes: number
  idle_timeout_minutes: number
  job_timeout_minutes: number
}

export type GithubRunnerExecution = {
  id: string
  status: string
  repository?: string
  workflow_name?: string
  job_name?: string
  html_url?: string
  conclusion?: string
  error_message?: string
  runner_name?: string
  created_at?: string
  updated_at?: string
}

export type TrafficReport = {
  enabled: boolean
  ip_mode: string
  requests: number
  series: { bucket: string; class: string; requests: number }[]
  hosts: { name: string; requests: number }[]
  paths: { host: string; path: string; requests: number }[]
  statuses: { name: string; requests: number }[]
  clients: { name: string; requests: number }[]
}
export type DockerCleanupExecution = {
  id: string
  server_id: string
  status: string
  message: string
  started_at: string
  finished_at?: string | null
}
export type ServerProxyConfiguration = {
  id: string
  server_id: string
  name: string
  value: string
  created_at: string
  updated_at: string
}
export type GitSource = {
  id: string
  name: string
  provider: string
  organization?: string
  app_id: string
  installation_id?: string
  client_id?: string
  html_url: string
  api_url: string
  custom_user?: string
  custom_port?: number
  is_public: boolean
  is_system_wide?: boolean
  has_private_key?: boolean
  configured?: boolean
  installed?: boolean
  applications_count?: number
  created_at: string
}
export type Key = {
  id: string
  name: string
  description?: string
  fingerprint: string
  public_key: string
  in_use?: boolean
  created_at?: string
}
export type IntegrationTokenMetadata = {
  base_url?: string
  client_id?: string
  namespace?: string
}

export type SecretManagerSettings = {
  project?: string
  config?: string
  project_id?: string
  environment?: string
  secret_path?: string
  mount?: string
  path?: string
}

export type IntegrationToken = {
  id: string
  provider: 'doppler' | 'infisical' | 'vault' | string
  name: string
  metadata: IntegrationTokenMetadata
  created_at: string
}

export type SecretManagerLink = {
  id: string
  resource_type: string
  resource_id: string
  integration_token_id: string
  provider: string
  token_name: string
  settings: SecretManagerSettings
}

export type CloudProviderToken = {
  id: string
  provider: 'hetzner' | 'digitalocean' | 'vultr' | string
  name: string
  description: string
  created_at: string
  updated_at?: string
}
export type CloudInitScript = {
  id: string
  name: string
  script?: string
  created_at: string
  updated_at?: string
}
export type Project = {
  id: string
  name: string
  description: string
  is_empty?: boolean
  created_at?: string
}
export type Environment = {
  id: string
  name: string
  project_id: string
  description?: string
  is_empty?: boolean
  deploy_frozen?: boolean
  deploy_freeze_reason?: string
  deploy_frozen_at?: string
}

export type OverviewDeployment = {
  id: string
  status: string
  resource_type: 'application' | 'service' | string
  resource_id: string
  resource_name: string
  project_id?: string
  project_name?: string
  environment_id?: string
  environment_name?: string
  commit_sha: string
  commit_message: string
  error_message?: string
  created_at: string
  started_at?: string
  finished_at?: string
  duration_seconds?: number
}

export type AttentionItem = {
  kind: 'deploy_failed' | 'unhealthy' | 'backup_failed' | string
  resource_type: string
  resource_id: string
  resource_name: string
  project_id?: string
  project_name?: string
  environment_id?: string
  environment_name?: string
  status?: string
  message: string
  at?: string
}

export type TeamOverview = {
  counts: {
    servers: number
    projects: number
    applications: number
    databases: number
    services: number
  }
  deploy_window: { finished: number; failed: number; active: number; cancelled: number }
  queue: { queued: number; in_progress: number }
  recent_projects: Project[]
  deployments: OverviewDeployment[]
  attention: AttentionItem[]
  frozen_environments: Array<{
    id: string
    name: string
    project_id: string
    project_name: string
    reason: string
    frozen_at?: string
  }>
}
export type Tag = {
  id: string
  team_id: string
  name: string
  color: string
  created_at: string
}
export type TaggedResource = {
  resource_type: string
  resource_id: string
  name: string
}
export type ServiceDomain = {
  id: string
  service_id: string
  unit_name: string
  host: string
  scheme: 'http' | 'https' | string
  internal_port?: number | null
  force_https: boolean
  redirect: 'both' | 'www' | 'non-www' | string
  redirect_permanent?: boolean
  noindex: boolean
}
export type ServiceDomainInput = {
  unit_name?: string
  host: string
  scheme?: string
  internal_port?: number | null
  force_https?: boolean
  redirect?: string
  redirect_permanent?: boolean
  noindex?: boolean
}
export type Service = {
  id: string
  name: string
  service_type: string
  status: string
  environment_id: string
  description?: string
  destination_id?: string | null
  server_id?: string | null
  fqdn?: string
  is_force_https?: boolean
  maintenance_enabled?: boolean
  maintenance_message?: string
  docker_compose?: string
  docker_compose_raw?: string
  links?: { label: string; url: string }[]
  units?: ServiceUnit[]
  volumes?: Array<{
    service: string
    name: string
    mount_path: string
    host_path?: string
    type: string
  }>
}
export type ServiceUnit = {
  name: string
  image: string
  status?: string
  links?: { label: string; url: string }[]
}
export type Application = {
  id: string
  name: string
  status: string
  build_pack: string
  fqdn: string
  environment_id: string
  description?: string
  git_repository?: string
  git_branch?: string
  ports_exposes?: string
  ports_mappings?: string
  custom_network_aliases?: string
  install_command?: string
  build_command?: string
  start_command?: string
  publish_directory?: string
  custom_nginx_configuration?: string
  preview_url_template?: string
  docker_compose_location?: string
  compose_prepare?: boolean
  dockerfile_location?: string
  dockerfile?: string
  docker_compose_raw?: string
  docker_compose?: string
  docker_compose_domains?: Record<string, { domain: string; port?: number; redirect?: string; noindex?: boolean; force_https?: boolean }>
  base_directory?: string
  docker_compose_custom_build_command?: string
  docker_compose_custom_start_command?: string
  custom_docker_run_options?: string
  dockerfile_target_build?: string
  docker_registry_image_name?: string
  docker_registry_image_tag?: string
  docker_registry_id?: string | null
  destination_id?: string | null
  git_source_id?: string | null
  private_key_id?: string | null
  is_build_server_enabled?: boolean
  is_force_https?: boolean
  is_preview_enabled?: boolean
  is_auto_deploy_enabled?: boolean
  is_git_submodules_enabled?: boolean
  is_preserve_repository_enabled?: boolean
  is_disable_build_cache?: boolean
  is_git_shallow_clone_enabled?: boolean
  is_git_lfs_enabled?: boolean
  is_gpu_enabled?: boolean
  gpu_count?: number
  custom_docker_stop_timeout?: number
  custom_docker_restart_policy?: string
  redirect?: string
  redirect_permanent?: boolean
  maintenance_enabled?: boolean
  maintenance_message?: string
  watch_paths?: string
  pre_deployment_command?: string
  post_deployment_command?: string
  custom_labels?: string
  http_basic_auth_username?: string
  has_http_basic_auth?: boolean
  health_check_enabled?: boolean
  health_check_path?: string
  health_check_port?: number | null
  health_check_method?: string
  health_check_return_code?: number
  health_check_interval?: number
  health_check_timeout?: number
  health_check_retries?: number
  health_check_host?: string
  health_check_scheme?: string
  health_check_response_text?: string
  health_check_start_period?: number
  health_check_type?: string
  health_check_command?: string
  is_spa?: boolean
  inject_build_args_to_dockerfile?: boolean
  use_build_secrets?: boolean
  include_source_commit_in_build?: boolean
  docker_images_to_keep?: number
  is_consistent_container_name_enabled?: boolean
  custom_internal_name?: string
  is_gzip_enabled?: boolean
  is_stripprefix_enabled?: boolean
  is_log_drain_enabled?: boolean
  is_debug_enabled?: boolean
  is_env_sorting_enabled?: boolean
  is_pr_deployments_public_enabled?: boolean
  preview_can_access_production_network?: boolean
  skip_rebuild_if_unchanged?: boolean
  gpu_driver?: string
  gpu_device_ids?: string
  gpu_options?: string
  custom_docker_max_restart_count?: number
  pre_deployment_command_container?: string
  post_deployment_command_container?: string
  is_swarm_only_worker_nodes?: boolean
  is_include_timestamps?: boolean
  logs_line_limit?: number
  swarm_replicas?: number
  swarm_placement_constraints?: string
  limits_memory?: string
  limits_cpus?: string
  compose_units?: Array<{
    name: string
    image: string
    is_database?: boolean
    domain?: string
    port?: number
  }>
  compose_volumes?: Array<{
    service: string
    name: string
    mount_path: string
    host_path?: string
    type: string
  }>
  links?: { label: string; url: string }[]
}
export type AppContainerMetric = {
  name: string
  cpu_percent: string
  mem_usage: string
  mem_percent: string
  net_io: string
  block_io: string
}
export type DockerRegistry = {
  id: string
  team_id: string
  name: string
  url: string
  username: string
  has_password: boolean
  created_at: string
}
export type ApplicationPreview = {
  id: string
  application_id: string
  pull_request_id: number
  pull_request_title: string
  git_branch: string
  fqdn: string
  status: string
  created_at: string
}
export type Deployment = {
  id: string
  status: string
  current_stage: string
  created_at: string
  error_message: string
  commit_sha?: string
  commit_message?: string
  logs?: unknown
}
export type EnvVar = {
  id: string
  key: string
  value?: string
  has_value?: boolean
  is_runtime: boolean
  is_buildtime: boolean
  is_literal: boolean
  is_multiline?: boolean
  is_locked?: boolean
  is_preview?: boolean
  is_build_secret?: boolean
  comment: string
}
function volumeURL(resource: 'application' | 'database', id: string) {
  const root = resource === 'database' ? 'databases' : 'applications'
  return `/api/v1/${encodeURIComponent(root)}/${encodeURIComponent(id)}/volumes`
}

export type AppVolume = {
  id: string
  name: string
  mount_path: string
  host_path?: string
  is_file?: boolean
  has_content?: boolean
  content?: string
  created_at?: string
}
export type SharedEnvVar = {
  id: string
  scope_type: string
  scope_id?: string | null
  key: string
  value?: string
  has_value?: boolean
  is_literal: boolean
}
export type Database = {
  id: string
  name: string
  engine: string
  status: string
  environment_id: string
  description?: string
  image?: string
  is_public?: boolean
  public_port?: number | null
  enable_ssl?: boolean
  destination_id?: string | null
  engine_config?: { sqlite_databases?: string }
}
export type Template = {
  type: string
  name: string
  description: string
  category?: string
  logo?: string
}
export type Destination = {
  id: string
  name: string
  server_id: string
  network: string
  kind?: string
}
export type S3Storage = {
  id: string
  name: string
  endpoint: string
  bucket: string
  region: string
  path_style: boolean
  created_at: string
}
export type NotificationSetting = {
  id?: string
  channel: string
  enabled: boolean
  events: string[]
  config?: Record<string, unknown>
  secrets_configured?: string[]
  created_at?: string
}
export type TeamMember = {
  user_id: string
  email: string
  name: string
  role: string
  access_scope?: string
  created_at: string
}
export type TeamInvitation = {
  id: string
  team_id: string
  email: string
  role: string
  token?: string
  invited_by: string
  expires_at: string
  created_at: string
}
export type ContainerFile = {
  name: string
  path: string
  is_dir: boolean
  size: number
  mod_unix: number
}
export type ServerHealth = {
  server_id: string
  reachable: boolean
  consecutive_failures: number
  disk_used_percent?: number | null
  disk_mount: string
  traefik_image: string
  traefik_outdated: boolean
  patch_count: number
  last_checked_at?: string | null
  last_reachable_at?: string | null
  last_error?: string
}
export type ApiToken = {
  id: string
  name: string
  token_prefix: string
  abilities: string[]
  last_used_at?: string | null
  expires_at?: string | null
  paused_at?: string | null
  created_at: string
}
export type McpScope = 'read' | 'write' | 'deploy' | 'destructive' | 'admin'
export type McpToken = {
  id: string
  name: string
  scopes: string[]
  expires_at?: string | null
  last_used_at?: string | null
  created_at: string
  revoked_at?: string | null
}
export type McpTool = {
  name: string
  description: string
  group: string
  scope: string
  destructive: boolean
}
export type McpActivity = {
  id: string
  created_at: string
  tool: string
  success: boolean
  resource_id?: string | null
  user_name?: string | null
}
export type ScheduledBackup = {
  id: string
  resource_type: string
  resource_id: string
  s3_storage_id?: string | null
  s3_storage_ids?: string[]
  volume_id?: string | null
  frequency: string
  enabled: boolean
  retention: number
  created_at: string
}
export type BackupExecution = {
  id: string
  resource_type: string
  resource_id: string
  status: string
  size_bytes: number
  filename: string
  error_message: string
  s3_uploaded?: boolean
  s3_key?: string
  s3_replicas?: {
    id: string
    s3_storage_id?: string | null
    storage_name: string
    uploaded: boolean
    object_key?: string
    message?: string
  }[]
  started_at: string
  finished_at?: string | null
}
export type AuditLog = {
  id: string
  team_id: string
  user_id?: string | null
  user_email?: string
  actor_email?: string
  method: string
  path: string
  action: string
  category?: string
  summary?: string
  resource_type: string
  resource_id: string
  status_code: number
  ip: string
  user_agent: string
  created_at: string
}
export type ScheduledTask = {
  id: string
  resource_type: string
  resource_id: string
  name: string
  command: string
  frequency: string
  container_name?: string
  enabled: boolean
  created_at: string
  updated_at?: string
}
export type ScheduledTaskExecution = {
  id: string
  status: string
  output: string
  started_at: string
  finished_at?: string | null
}
export type ScheduledTaskExecutionWithTask = ScheduledTaskExecution & {
  task_id: string
  task_name: string
  resource_type: string
  resource_id: string
}
export type InstanceSettings = {
  id: number
  public_url: string
  instance_name: string
  instance_timezone: string
  public_ipv4: string
  public_ipv6: string
  is_registration_enabled: boolean
  do_not_track: boolean
  is_dns_validation_enabled: boolean
  custom_dns_servers: string
  is_api_enabled: boolean
  allowed_ips: string
  webhook_allowed_internal_hosts: string
  webhook_allow_localhost: boolean
  is_mcp_server_enabled: boolean
  disable_two_step_confirmation: boolean
  is_sponsorship_popup_enabled: boolean
  update_channel: string
  is_auto_update_enabled: boolean
  auto_update_frequency: string
  update_check_frequency: string
  docker_registry_url: string
  smtp_enabled: boolean
  smtp_from_name: string
  smtp_from_address: string
  smtp_host: string
  smtp_port: number
  smtp_encryption: string
  smtp_username?: string
  smtp_password_set: boolean
  smtp_timeout?: number | null
  resend_enabled: boolean
  resend_api_key_set: boolean
  auto_update_last_at?: string | null
  auto_update_last_status?: string
  auto_update_last_message?: string
  oidc_allow_register: boolean
  oidc_auto_join_root: boolean
  updated_at: string
}
export type UpdaterInfo = {
  configured: boolean
  healthy: boolean
  state: 'healthy' | 'unreachable' | 'not_configured'
  message: string
  helper_status?: string
  helper_image?: string
}
export type PanelHTTPSInfo = {
  enabled: boolean
  state: 'disabled' | 'waiting' | 'issuing' | 'active' | 'failed' | 'invalid_ip'
  identifier?: string
  is_ip: boolean
  url?: string
  issuer?: string
  not_after?: string
  last_error?: string
  last_attempt?: string
}
export type InstanceSettingsPatch = {
  public_url?: string
  instance_name?: string
  instance_timezone?: string
  public_ipv4?: string
  public_ipv6?: string
  is_registration_enabled?: boolean
  do_not_track?: boolean
  is_dns_validation_enabled?: boolean
  custom_dns_servers?: string
  is_api_enabled?: boolean
  allowed_ips?: string
  webhook_allowed_internal_hosts?: string
  webhook_allow_localhost?: boolean
  is_mcp_server_enabled?: boolean
  disable_two_step_confirmation?: boolean
  is_sponsorship_popup_enabled?: boolean
  update_channel?: string
  is_auto_update_enabled?: boolean
  auto_update_frequency?: string
  update_check_frequency?: string
  docker_registry_url?: string
  smtp_enabled?: boolean
  smtp_from_name?: string
  smtp_from_address?: string
  smtp_host?: string
  smtp_port?: number
  smtp_encryption?: string
  smtp_username?: string
  smtp_password?: string
  smtp_timeout?: number | null
  resend_enabled?: boolean
  resend_api_key?: string
  oidc_allow_register?: boolean
  oidc_auto_join_root?: boolean
}
export type OauthSetting = {
  id: string
  provider: string
  enabled: boolean
  client_id: string
  client_secret_set: boolean
  redirect_uri: string
  tenant: string
  base_url: string
  updated_at: string
}
export type OauthSettingPatch = {
  enabled?: boolean
  client_id?: string
  client_secret?: string
  redirect_uri?: string
  tenant?: string
  base_url?: string
}
export type InstanceBackupConfig = {
  configured: boolean
  enabled: boolean
  frequency: string
  retention: number
  description: string
  db_user: string
  db_name: string
  container: string
  name: string
  uuid: string
}
export type InstanceBackupPatch = {
  enabled?: boolean
  frequency?: string
  retention?: number
  description?: string
  container?: string
  db_user?: string
  db_name?: string
}
export type ServerMetric = {
  cpu_percent: number
  memory_used_bytes: number
  memory_total_bytes: number
  disk_used_bytes: number
  disk_total_bytes: number
  recorded_at: string
}

/** Fetch all environments across projects for dropdowns. */
export async function fetchAllEnvironments(): Promise<
  { id: string; name: string; project_id: string; project_name: string }[]
> {
  const { projects } = await api.projects()
  const nested = await Promise.all(
    (projects || []).map(async (p) => {
      const { environments } = await api.environments(p.id)
      return (environments || []).map((e) => ({
        id: e.id,
        name: e.name,
        project_id: p.id,
        project_name: p.name,
      }))
    }),
  )
  return nested.flat()
}

export type EnvImportBody = {
  content: string
  mode: 'overwrite' | 'skip'
  dry_run?: boolean
  is_preview?: boolean
  is_runtime?: boolean
  is_buildtime?: boolean
}
export type EnvImportResult = {
  dry_run: boolean
  mode: string
  total: number
  created: number
  updated: number
  skipped: number
  unchanged: number
  skipped_locked: number
  new_keys: string[]
  changed_keys: string[]
  unchanged_keys: string[]
  locked_keys: string[]
}
export type EnvExportResult = { content: string; count: number; locked_skipped: number }
export type Favorite = {
  resource_type: 'project' | 'environment' | 'application' | 'database' | 'service' | 'server'
  resource_id: string
  name: string
  status?: string
  project_id?: string
  environment_id?: string
  created_at: string
}
export type AlertRule = {
  id: string
  name: string
  kind: 'cpu' | 'memory' | 'container_down' | 'container_unhealthy'
  threshold_percent?: number
  server_id?: string
  resource_type?: string
  resource_id?: string
  channels: string[]
  enabled: boolean
  cooldown_minutes: number
  firing: boolean
  last_fired_at?: string
  created_at: string
}
export type AlertRuleBody = {
  name: string
  kind: AlertRule['kind']
  threshold_percent?: number
  server_id?: string
  resource_type?: string
  resource_id?: string
  channels: string[]
  enabled: boolean
  cooldown_minutes: number
}
export type NotificationDelivery = {
  id: string
  channel: string
  event_type: string
  title: string
  status: 'sent' | 'failed'
  error?: string
  alert_rule_id?: string
  created_at: string
}
