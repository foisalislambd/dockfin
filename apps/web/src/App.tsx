import { lazy, type ComponentType } from 'react'
import {
  Navigate,
  Outlet,
  RouterProvider,
  createRootRoute,
  createRoute,
  createRouter,
  redirect,
} from '@tanstack/react-router'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { AuthProvider, useAuth } from './lib/auth'
import { ThemeProvider } from './components/theme/ThemeProvider'
import { ToastProvider } from './components/Toast'
import { ConfirmProvider } from './components/ConfirmDialog'
import { AppShell } from './components/AppShell'
import { AppShellSkeleton } from './components/ui/Skeleton'
import { ForgotPasswordPage, LoginPage, RegisterPage, ResetPasswordPage } from './pages/Auth'
import { InvitePage } from './pages/Invite'
import { api, ApiError } from './lib/api'
import './index.css'

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      // Retrying a 401/403/404 only delays the error state and hammers the API.
      retry: (failureCount, error) => {
        if (error instanceof ApiError && error.status >= 400 && error.status < 500) return false
        return failureCount < 2
      },
    },
  },
})

/** Keep only defined string query keys so optional search stays optional for <Link>. */
function pickStringSearch<K extends string>(s: Record<string, unknown>, keys: readonly K[]): Partial<Record<K, string>> {
  const out: Partial<Record<K, string>> = {}
  for (const k of keys) {
    if (typeof s[k] === 'string') out[k] = s[k] as string
  }
  return out
}

/** Named-export page → React.lazy default component. */
function lazyPage(loader: () => Promise<Record<string, unknown>>, name: string) {
  return lazy(async () => {
    const mod = await loader()
    const Comp = mod[name]
    if (typeof Comp !== 'function') {
      throw new Error(`lazyPage: ${name} is not a component export`)
    }
    return { default: Comp as ComponentType }
  })
}

const DashboardPage = lazyPage(() => import('./pages/Dashboard'), 'DashboardPage')
const ServersPage = lazyPage(() => import('./pages/Servers'), 'ServersPage')
const FleetPage = lazyPage(() => import('./pages/Fleet'), 'FleetPage')
const VulnerabilitiesPage = lazyPage(() => import('./pages/Vulnerabilities'), 'VulnerabilitiesPage')
const CreateServerPage = lazyPage(() => import('./pages/Servers'), 'CreateServerPage')
const ProjectsPage = lazyPage(() => import('./pages/Resources'), 'ProjectsPage')
const CreateApplicationPage = lazyPage(() => import('./pages/CreateApplication'), 'CreateApplicationPage')
const CreateDatabasePage = lazyPage(() => import('./pages/CreateDatabase'), 'CreateDatabasePage')
const CreateServicePage = lazyPage(() => import('./pages/CreateService'), 'CreateServicePage')
const ApplicationDetailPage = lazyPage(() => import('./pages/ApplicationDetail'), 'ApplicationDetailPage')
const NotificationsPage = lazyPage(() => import('./pages/Notifications'), 'NotificationsPage')
const ProjectShowPage = lazyPage(() => import('./pages/ProjectShow'), 'ProjectShowPage')
const ProjectEditPage = lazyPage(() => import('./pages/ProjectEdit'), 'ProjectEditPage')
const EnvironmentEditPage = lazyPage(() => import('./pages/ProjectEdit'), 'EnvironmentEditPage')
const EnvironmentResourcesPage = lazyPage(
  () => import('./pages/EnvironmentResources'),
  'EnvironmentResourcesPage',
)
const NewResourcePage = lazyPage(() => import('./pages/NewResource'), 'NewResourcePage')
const DatabaseDetailPage = lazyPage(() => import('./pages/ResourceDetails'), 'DatabaseDetailPage')
const ServerDetailPage = lazyPage(() => import('./pages/ResourceDetails'), 'ServerDetailPage')
const ServiceDetailPage = lazyPage(() => import('./pages/ServiceDetail'), 'ServiceDetailPage')
const DeploymentShowPage = lazyPage(() => import('./pages/DeploymentShow'), 'DeploymentShowPage')
const SettingsPage = lazyPage(() => import('./pages/Settings'), 'SettingsPage')
const SecurityPage = lazyPage(() => import('./pages/Security'), 'SecurityPage')
const CreateStoragePage = lazyPage(() => import('./pages/OpsPages'), 'CreateStoragePage')
const EnvironmentSharedVariablesPage = lazyPage(
  () => import('./pages/OpsPages'),
  'EnvironmentSharedVariablesPage',
)
const ProjectSharedVariablesPage = lazyPage(
  () => import('./pages/OpsPages'),
  'ProjectSharedVariablesPage',
)
const SharedVariablesPage = lazyPage(() => import('./pages/OpsPages'), 'SharedVariablesPage')
const StoragesPage = lazyPage(() => import('./pages/OpsPages'), 'StoragesPage')
const TeamPage = lazyPage(() => import('./pages/TeamPage'), 'TeamPage')
const GitSourcesPage = lazyPage(() => import('./pages/GitSources'), 'GitSourcesPage')
const GitSourceDetailPage = lazyPage(() => import('./pages/GitSources'), 'GitSourceDetailPage')
const DestinationsPage = lazyPage(() => import('./pages/NavSurfaces'), 'DestinationsPage')
const TagsPage = lazyPage(() => import('./pages/NavSurfaces'), 'TagsPage')
const TerminalPickerPage = lazyPage(() => import('./pages/TerminalPage'), 'TerminalPickerPage')
const AuditLogPage = lazyPage(() => import('./pages/NavSurfaces'), 'AuditLogPage')
const McpPage = lazyPage(() => import('./pages/Mcp'), 'McpPage')

function RootComponent() {
  return (
    <ThemeProvider>
      <ToastProvider>
        <ConfirmProvider>
          <AuthProvider>
            <Outlet />
          </AuthProvider>
        </ConfirmProvider>
      </ToastProvider>
    </ThemeProvider>
  )
}

function RequireAuth() {
  const { user, loading } = useAuth()
  if (loading) {
    return <AppShellSkeleton />
  }
  if (!user) {
    // Preserve the deep link so login returns here instead of the dashboard.
    const here = `${window.location.pathname}${window.location.search}`
    return <Navigate to="/login" search={{ redirect: here } as never} replace />
  }
  // AppShell stays mounted; page Suspense lives inside main (Outlet)
  return <AppShell />
}

const rootRoute = createRootRoute({ component: RootComponent })

const loginRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/login',
  component: LoginPage,
})

const registerRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/register',
  component: RegisterPage,
})

const forgotPasswordRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/forgot-password',
  component: ForgotPasswordPage,
})

const resetPasswordRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/reset-password',
  component: ResetPasswordPage,
})

const inviteRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/invite',
  component: InvitePage,
})

const appRoute = createRoute({
  getParentRoute: () => rootRoute,
  id: 'app',
  component: RequireAuth,
})

const indexRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/',
  beforeLoad: async () => {
    try {
      await api.me()
      throw redirect({ to: '/dashboard' })
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) {
        throw redirect({ to: '/login' })
      }
      throw e
    }
  },
})

const dashboardRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/dashboard',
  component: DashboardPage,
})

const serversRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/servers',
  component: ServersPage,
})

const fleetRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/fleet',
  component: FleetPage,
})

const vulnerabilitiesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/vulnerabilities',
  component: VulnerabilitiesPage,
})

const createServerRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/servers/new',
  component: CreateServerPage,
})

const serverDetailRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/servers/$serverId',
  validateSearch: (search: Record<string, unknown>): { tab?: string } => ({
    tab: typeof search.tab === 'string' ? search.tab : undefined,
  }),
  component: ServerDetailPage,
})

const projectsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects',
  component: ProjectsPage,
})

const projectShowRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId',
  component: ProjectShowPage,
})

const projectEditRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/edit',
  component: ProjectEditPage,
})

const envResourcesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/environments/$envId',
  component: EnvironmentResourcesPage,
})

const envEditRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/environments/$envId/edit',
  component: EnvironmentEditPage,
})

const newResourceRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/environments/$envId/new',
  component: NewResourcePage,
})

const nestedCreateAppRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/environments/$envId/applications/new',
  validateSearch: (s: Record<string, unknown>) => ({
    build_pack: typeof s.build_pack === 'string' ? s.build_pack : undefined,
    environment_id: typeof s.environment_id === 'string' ? s.environment_id : undefined,
    source_type: typeof s.source_type === 'string' ? s.source_type : undefined,
  }),
  component: CreateApplicationPage,
})

const nestedAppDetailRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/environments/$envId/applications/$appId',
  validateSearch: (s: Record<string, unknown>) =>
    pickStringSearch(s, ['tab', 'side'] as const),
  component: ApplicationDetailPage,
})

const nestedDeploymentRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/environments/$envId/applications/$appId/deployments/$deploymentId',
  component: DeploymentShowPage,
})

const nestedCreateDbRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/environments/$envId/databases/new',
  validateSearch: (s: Record<string, unknown>) => ({
    engine: typeof s.engine === 'string' ? s.engine : undefined,
    environment_id: typeof s.environment_id === 'string' ? s.environment_id : undefined,
  }),
  component: CreateDatabasePage,
})

const nestedDbDetailRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/environments/$envId/databases/$dbId',
  component: DatabaseDetailPage,
})

const nestedCreateSvcRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/environments/$envId/services/new',
  validateSearch: (s: Record<string, unknown>) => ({
    // TanStack parses ?empty_compose=1 / =true into number/boolean;
    // normalize instead of dropping (deep link / refresh broke).
    empty_compose:
      s.empty_compose === 1 || s.empty_compose === true || s.empty_compose === '1' || s.empty_compose === 'true'
        ? '1'
        : undefined,
    environment_id: typeof s.environment_id === 'string' ? s.environment_id : undefined,
  }),
  component: CreateServicePage,
})

const envSharedVarsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/environments/$envId/shared-variables',
  component: EnvironmentSharedVariablesPage,
})

const projectSharedVarsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/shared-variables',
  component: ProjectSharedVariablesPage,
})

const nestedSvcDetailRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/environments/$envId/services/$svcId',
  validateSearch: (s: Record<string, unknown>) =>
    pickStringSearch(s, ['deploy', 'tab', 'side'] as const),
  component: ServiceDetailPage,
})

const applicationsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/applications',
  beforeLoad: () => {
    throw redirect({ to: '/projects' })
  },
})

const createApplicationRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/applications/new',
  beforeLoad: () => {
    throw redirect({ to: '/projects' })
  },
})

const applicationDetailRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/applications/$appId',
  validateSearch: (s: Record<string, unknown>) =>
    pickStringSearch(s, ['tab', 'side'] as const),
  component: ApplicationDetailPage,
})

const deploymentShowRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/applications/$appId/deployments/$deploymentId',
  component: DeploymentShowPage,
})

const databasesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/databases',
  beforeLoad: () => {
    throw redirect({ to: '/projects' })
  },
})

const createDatabaseRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/databases/new',
  beforeLoad: () => {
    throw redirect({ to: '/projects' })
  },
})

const databaseDetailRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/databases/$dbId',
  component: DatabaseDetailPage,
})

const servicesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/services',
  beforeLoad: () => {
    throw redirect({ to: '/projects' })
  },
})

const createServiceRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/services/new',
  beforeLoad: () => {
    throw redirect({ to: '/projects' })
  },
})

const serviceDetailRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/services/$svcId',
  validateSearch: (s: Record<string, unknown>) =>
    pickStringSearch(s, ['deploy', 'tab', 'side'] as const),
  component: ServiceDetailPage,
})

const notificationsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/notifications',
  component: NotificationsPage,
})

const settingsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/settings',
  component: SettingsPage,
})

const storagesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/storages',
  component: StoragesPage,
})

const createStorageRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/storages/new',
  component: CreateStoragePage,
})

const teamRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/team',
  component: TeamPage,
})

const sharedVariablesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/shared-variables',
  validateSearch: (search: Record<string, unknown>): { scope?: string; server_id?: string } => ({
    scope: typeof search.scope === 'string' ? search.scope : undefined,
    server_id: typeof search.server_id === 'string' ? search.server_id : undefined,
  }),
  component: SharedVariablesPage,
})

const securityRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/security',
  validateSearch: (search: Record<string, unknown>): { tab?: string } => ({
    tab: typeof search.tab === 'string' ? search.tab : undefined,
  }),
  component: SecurityPage,
})

const privateKeysRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/security/private-keys',
  beforeLoad: () => {
    throw redirect({ to: '/security', search: { tab: 'private-keys' } })
  },
})

const apiTokensRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/security/api-tokens',
  beforeLoad: () => {
    throw redirect({ to: '/security', search: { tab: 'api-tokens' } })
  },
})

const gitSourcesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/git-sources',
  component: GitSourcesPage,
})

const gitSourceDetailRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/git-sources/$sourceId',
  component: GitSourceDetailPage,
})

const destinationsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/destinations',
  component: DestinationsPage,
})

const tagsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/tags',
  component: TagsPage,
})

const terminalRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/terminal',
  component: TerminalPickerPage,
})

const auditRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/audit',
  component: AuditLogPage,
})

const mcpRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/mcp',
  component: McpPage,
})

const routeTree = rootRoute.addChildren([
  indexRoute,
  loginRoute,
  registerRoute,
  forgotPasswordRoute,
  resetPasswordRoute,
  inviteRoute,
  appRoute.addChildren([
    dashboardRoute,
    serversRoute,
    fleetRoute,
    vulnerabilitiesRoute,
    createServerRoute,
    serverDetailRoute,
    projectsRoute,
    projectShowRoute,
    projectEditRoute,
    envResourcesRoute,
    envEditRoute,
    envSharedVarsRoute,
    projectSharedVarsRoute,
    newResourceRoute,
    nestedCreateAppRoute,
    nestedAppDetailRoute,
    nestedDeploymentRoute,
    nestedCreateDbRoute,
    nestedDbDetailRoute,
    nestedCreateSvcRoute,
    nestedSvcDetailRoute,
    applicationsRoute,
    createApplicationRoute,
    applicationDetailRoute,
    deploymentShowRoute,
    databasesRoute,
    createDatabaseRoute,
    databaseDetailRoute,
    servicesRoute,
    createServiceRoute,
    serviceDetailRoute,
    notificationsRoute,
    settingsRoute,
    storagesRoute,
    createStorageRoute,
    teamRoute,
    sharedVariablesRoute,
    securityRoute,
    privateKeysRoute,
    gitSourcesRoute,
    gitSourceDetailRoute,
    apiTokensRoute,
    destinationsRoute,
    tagsRoute,
    terminalRoute,
    auditRoute,
    mcpRoute,
  ]),
])

function NotFoundPage() {
  return (
    <div className="flex min-h-dvh flex-col items-center justify-center gap-3 bg-white px-5 text-center dark:bg-gray-900">
      <h1 className="text-xl font-semibold text-gray-900 dark:text-white">Page not found</h1>
      <p className="text-sm text-gray-500 dark:text-gray-400">That page does not exist in Dockfin.</p>
      <a href="/dashboard" className="text-sm font-medium text-brand-600 hover:underline dark:text-brand-400">
        Go to dashboard
      </a>
    </div>
  )
}

function RouteErrorPage() {
  return (
    <div className="flex min-h-dvh flex-col items-center justify-center gap-3 bg-white px-5 text-center dark:bg-gray-900">
      <h1 className="text-xl font-semibold text-gray-900 dark:text-white">Something went wrong</h1>
      <p className="max-w-md text-sm text-gray-500 dark:text-gray-400">
        Dockfin could not load this page. This can happen right after an update, when your browser
        still holds an older version of the dashboard.
      </p>
      <button
        type="button"
        onClick={() => window.location.reload()}
        className="rounded-lg bg-brand-500 px-4 py-2 text-sm font-semibold text-white hover:bg-brand-600"
      >
        Reload
      </button>
    </div>
  )
}

const router = createRouter({
  routeTree,
  defaultNotFoundComponent: NotFoundPage,
  defaultErrorComponent: RouteErrorPage,
})

declare module '@tanstack/react-router' {
  interface Register {
    router: typeof router
  }
}

export function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
}
