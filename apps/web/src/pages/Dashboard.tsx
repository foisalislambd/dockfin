import type { ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import {
  Boxes,
  Check,
  ChevronRight,
  Database,
  FolderKanban,
  Plus,
  Rocket,
  Server,
  Snowflake,
} from 'lucide-react'
import { PendingDeletions } from '../components/PendingDeletions'
import { FavoriteStar, useFavorites } from '../components/FavoriteStar'
import { DashboardSkeleton } from '../components/ui/Skeleton'
import { api, type AttentionItem, type OverviewDeployment, type Project } from '../lib/api'
import { useAuth } from '../lib/auth'

/* One bordered surface for every section: 1px hairline, white in light
   mode, no shadow. Rows inside are separated by hairlines, not cards. */
const surface =
  'overflow-hidden rounded-xl border border-gray-200 bg-white dark:border-gray-800 dark:bg-white/[0.03]'
const rowHover = 'transition-colors hover:bg-gray-50 dark:hover:bg-white/[0.03]'
const divideRows = 'divide-y divide-gray-100 dark:divide-gray-800'
const headerRow =
  'flex flex-wrap items-center justify-between gap-x-3 gap-y-1 border-b border-gray-100 px-4 py-3 dark:border-gray-800'
const sectionTitle = 'text-sm font-semibold text-gray-900 dark:text-white'
const headerLink =
  'inline-flex items-center gap-0.5 text-xs font-medium text-brand-600 hover:text-brand-700 dark:text-brand-400 dark:hover:text-brand-300'
const iconBox =
  'flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-gray-200 bg-gray-50 text-gray-500 dark:border-gray-800 dark:bg-white/[0.04] dark:text-gray-400'

function ago(iso?: string | null) {
  if (!iso) return ''
  const t = Date.parse(iso)
  if (!t) return ''
  const s = Math.max(0, Math.round((Date.now() - t) / 1000))
  if (s < 60) return `${s}s ago`
  const m = Math.round(s / 60)
  if (m < 60) return `${m}m ago`
  const h = Math.round(m / 60)
  if (h < 48) return `${h}h ago`
  return `${Math.round(h / 24)}d ago`
}

function statusClass(status: string) {
  const s = status.toLowerCase()
  if (s === 'finished' || s === 'running' || s === 'healthy') return 'bg-success-500'
  if (s === 'queued' || s === 'in_progress') return 'bg-warning-500'
  if (s === 'failed' || s === 'error' || s === 'unhealthy') return 'bg-error-500'
  return 'bg-gray-400'
}

function ResourceLink({
  item,
  children,
  className,
}: {
  item: { resource_type: string; resource_id: string; project_id?: string; environment_id?: string }
  children: ReactNode
  className?: string
}) {
  const classNames =
    className || 'font-medium text-gray-900 hover:text-brand-600 dark:text-white dark:hover:text-brand-400'
  if (item.project_id && item.environment_id && item.resource_type === 'application') {
    return (
      <Link
        to="/projects/$projectId/environments/$envId/applications/$appId"
        params={{ projectId: item.project_id, envId: item.environment_id, appId: item.resource_id }}
        className={classNames}
      >
        {children}
      </Link>
    )
  }
  if (item.project_id && item.environment_id && item.resource_type === 'database') {
    return (
      <Link
        to="/projects/$projectId/environments/$envId/databases/$dbId"
        params={{ projectId: item.project_id, envId: item.environment_id, dbId: item.resource_id }}
        className={classNames}
      >
        {children}
      </Link>
    )
  }
  if (item.project_id && item.environment_id && item.resource_type === 'service') {
    return (
      <Link
        to="/projects/$projectId/environments/$envId/services/$svcId"
        params={{ projectId: item.project_id, envId: item.environment_id, svcId: item.resource_id }}
        className={classNames}
      >
        {children}
      </Link>
    )
  }
  if (item.resource_type === 'application') {
    return (
      <Link to="/applications/$appId" params={{ appId: item.resource_id }} className={classNames}>
        {children}
      </Link>
    )
  }
  if (item.resource_type === 'service') {
    return (
      <Link to="/services/$svcId" params={{ svcId: item.resource_id }} className={classNames}>
        {children}
      </Link>
    )
  }
  if (item.resource_type === 'project') {
    return (
      <Link to="/projects/$projectId" params={{ projectId: item.resource_id }} className={classNames}>
        {children}
      </Link>
    )
  }
  if (item.resource_type === 'environment' && item.project_id) {
    return (
      <Link
        to="/projects/$projectId/environments/$envId"
        params={{ projectId: item.project_id, envId: item.resource_id }}
        className={classNames}
      >
        {children}
      </Link>
    )
  }
  if (item.resource_type === 'server') {
    return (
      <Link to="/servers/$serverId" params={{ serverId: item.resource_id }} className={classNames}>
        {children}
      </Link>
    )
  }
  if (item.resource_type === 'database') {
    return (
      <Link to="/databases/$dbId" params={{ dbId: item.resource_id }} className={classNames}>
        {children}
      </Link>
    )
  }
  return <span className={classNames}>{children}</span>
}

function DeploymentLink({ dep, children }: { dep: OverviewDeployment; children: ReactNode }) {
  const className =
    'block truncate text-sm font-medium text-gray-900 hover:text-brand-600 dark:text-white dark:hover:text-brand-400'
  if (dep.project_id && dep.environment_id && dep.resource_type === 'application') {
    return (
      <Link
        to="/projects/$projectId/environments/$envId/applications/$appId/deployments/$deploymentId"
        params={{
          projectId: dep.project_id,
          envId: dep.environment_id,
          appId: dep.resource_id,
          deploymentId: dep.id,
        }}
        className={className}
      >
        {children}
      </Link>
    )
  }
  return (
    <ResourceLink item={dep} className={className}>
      {children}
    </ResourceLink>
  )
}

function attentionLabel(item: AttentionItem) {
  if (item.kind === 'backup_failed') return 'Backup failed'
  if (item.kind === 'deploy_failed') return 'Deploy failed'
  return 'Needs a look'
}

function favoriteIcon(resourceType: string) {
  const cls = 'h-4 w-4'
  if (resourceType === 'application') return <Rocket className={cls} />
  if (resourceType === 'database') return <Database className={cls} />
  if (resourceType === 'service') return <Boxes className={cls} />
  if (resourceType === 'server') return <Server className={cls} />
  return <FolderKanban className={cls} />
}

function CountBadge({ value }: { value: number }) {
  return (
    <span className="inline-flex h-5 min-w-5 items-center justify-center rounded-full bg-gray-100 px-1.5 text-[11px] font-medium text-gray-600 tabular-nums dark:bg-white/10 dark:text-gray-300">
      {value}
    </span>
  )
}

/* Thin usage bar. Brand blue normally; status colors only when the
   server is actually running hot. */
function UsageBar({ label, percent }: { label: string; percent: number | null }) {
  const clamped = percent == null ? null : Math.min(100, Math.max(0, percent))
  const fill =
    clamped == null
      ? ''
      : clamped >= 90
        ? 'bg-error-500'
        : clamped >= 75
          ? 'bg-warning-500'
          : 'bg-brand-500'
  return (
    <div className="flex items-center gap-2 text-xs">
      <span className="w-9 shrink-0 text-gray-500 dark:text-gray-400">{label}</span>
      <span
        className="h-1 min-w-0 flex-1 overflow-hidden rounded-full bg-gray-100 dark:bg-white/10"
        role="img"
        aria-label={clamped == null ? `${label}: no sample` : `${label}: ${Math.round(clamped)}%`}
      >
        {clamped != null && (
          <span className={`block h-full rounded-full ${fill}`} style={{ width: `${clamped}%` }} />
        )}
      </span>
      <span className="w-9 shrink-0 text-right text-gray-600 tabular-nums dark:text-gray-300">
        {clamped == null ? '—' : `${Math.round(clamped)}%`}
      </span>
    </div>
  )
}

function ratioPercent(used?: number | null, total?: number | null): number | null {
  if (used == null || total == null || total <= 0) return null
  return (used / total) * 100
}

export function DashboardPage() {
  const { user } = useAuth()
  const overview = useQuery({ queryKey: ['overview'], queryFn: api.overview })
  const fleet = useQuery({ queryKey: ['fleet-metrics'], queryFn: api.fleetMetrics })
  const favorites = useFavorites()

  if (overview.isLoading) return <DashboardSkeleton />

  const data = overview.data
  const counts = data?.counts
  const hasServers = (counts?.servers ?? 0) > 0
  const hasProjects = (counts?.projects ?? 0) > 0
  const recent = data?.recent_projects ?? []
  const attention = data?.attention ?? []
  const deployments = data?.deployments ?? []
  const frozen = data?.frozen_environments ?? []
  const deployWindow = data?.deploy_window
  const queue = data?.queue
  const favoriteRows = favorites.data?.favorites ?? []

  const attentionCount = attention.length + frozen.length
  const deploys7d = deployWindow
    ? deployWindow.finished + deployWindow.failed + deployWindow.active
    : 0

  const summaryParts: string[] = []
  if (!overview.error) {
    if (attentionCount > 0) {
      summaryParts.push(
        `${attentionCount} ${attentionCount === 1 ? 'item needs' : 'items need'} attention`,
      )
    } else if (hasProjects || hasServers) {
      summaryParts.push('All healthy')
    } else {
      summaryParts.push('Set up your first deploy')
    }
    if (deployWindow) {
      summaryParts.push(
        deploys7d > 0
          ? `${deploys7d} ${deploys7d === 1 ? 'deploy' : 'deploys'} in the last 7 days`
          : 'No deploys in the last 7 days',
      )
    }
    if (queue && (queue.queued > 0 || queue.in_progress > 0)) {
      summaryParts.push(`Queue: ${queue.in_progress} active, ${queue.queued} waiting`)
    }
  }

  const fleetServers = fleet.data?.servers ?? []
  const reachableCount = fleetServers.filter((s) => s.reachable).length
  const resourceTotal = counts
    ? counts.applications + counts.databases + counts.services
    : null
  const topServers = [...fleetServers]
    .sort((a, b) => {
      const peak = (s: (typeof fleetServers)[number]) =>
        Math.max(
          s.cpu_percent ?? -1,
          ratioPercent(s.memory_used_bytes, s.memory_total_bytes) ?? -1,
          ratioPercent(s.disk_used_bytes, s.disk_total_bytes) ?? -1,
        )
      return peak(b) - peak(a)
    })
    .slice(0, 3)

  const stats: Array<{
    label: string
    value: string | number
    sub: string
    to: string
    icon: ReactNode
  }> = [
    {
      label: 'Servers',
      value: counts?.servers ?? '—',
      sub: fleetServers.length
        ? `${reachableCount} reachable`
        : counts && counts.servers === 0
          ? 'No hosts yet'
          : 'Docker hosts',
      to: '/servers',
      icon: <Server className="h-4 w-4" />,
    },
    {
      label: 'Projects',
      value: counts?.projects ?? '—',
      sub:
        resourceTotal == null
          ? 'Environments & resources'
          : `${resourceTotal} ${resourceTotal === 1 ? 'resource' : 'resources'}`,
      to: '/projects',
      icon: <FolderKanban className="h-4 w-4" />,
    },
    {
      label: 'Applications',
      value: counts?.applications ?? '—',
      sub: 'From Git or Docker',
      to: '/projects',
      icon: <Rocket className="h-4 w-4" />,
    },
    {
      label: 'Databases',
      value: counts?.databases ?? '—',
      sub: 'Managed databases',
      to: '/projects',
      icon: <Database className="h-4 w-4" />,
    },
    {
      label: 'Services',
      value: counts?.services ?? '—',
      sub: 'One-click & Compose',
      to: '/projects',
      icon: <Boxes className="h-4 w-4" />,
    },
  ]

  return (
    <div className="space-y-5">
      <PendingDeletions />

      {/* Header: greeting + health summary, quick actions on the right */}
      <div className="flex flex-wrap items-end justify-between gap-x-4 gap-y-3">
        <div className="min-w-0">
          <h1 className="text-xl font-semibold tracking-tight text-gray-900 sm:text-2xl dark:text-white">
            Welcome{user?.name ? `, ${user.name}` : ''}
          </h1>
          {summaryParts.length > 0 && (
            <p className="mt-1 flex items-start gap-2 text-sm text-gray-500 dark:text-gray-400">
              <span
                aria-hidden
                className={`mt-[7px] h-2 w-2 shrink-0 rounded-full ${
                  attentionCount > 0 ? 'bg-warning-500' : 'bg-success-500'
                }`}
              />
              <span className="min-w-0">{summaryParts.join(' · ')}</span>
            </p>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Link
            to="/applications/new"
            className="inline-flex h-9 items-center gap-1.5 rounded-lg bg-brand-500 px-3.5 text-sm font-medium text-white transition-colors hover:bg-brand-600"
          >
            <Plus className="h-4 w-4" />
            New application
          </Link>
          <Link
            to="/services/new"
            className="inline-flex h-9 items-center gap-1.5 rounded-lg border border-gray-200 bg-white px-3.5 text-sm font-medium text-gray-700 transition-colors hover:bg-gray-50 dark:border-gray-800 dark:bg-white/[0.03] dark:text-gray-200 dark:hover:bg-white/[0.06]"
          >
            <Plus className="h-4 w-4 text-gray-400" />
            New service
          </Link>
          <Link
            to="/projects"
            className="inline-flex h-9 items-center gap-1.5 rounded-lg border border-gray-200 bg-white px-3.5 text-sm font-medium text-gray-700 transition-colors hover:bg-gray-50 dark:border-gray-800 dark:bg-white/[0.03] dark:text-gray-200 dark:hover:bg-white/[0.06]"
          >
            <Plus className="h-4 w-4 text-gray-400" />
            New project
          </Link>
        </div>
      </div>

      {overview.error ? (
        <div
          className="rounded-xl border border-error-200 bg-white p-4 text-sm text-error-500 dark:border-error-500/40 dark:bg-white/[0.03]"
          role="alert"
        >
          Could not load the fleet pulse. {overview.error.message}
        </div>
      ) : null}

      {/* Getting started (no projects yet) */}
      {!overview.error && !hasProjects && (
        <section className={surface} aria-label="Getting started">
          <div className="border-b border-gray-100 px-4 py-3 dark:border-gray-800">
            <h2 className={sectionTitle}>Get the first deploy out</h2>
            <p className="mt-0.5 text-sm text-gray-500 dark:text-gray-400">
              Dockfin deploys to a Docker host you control. Three steps, then this page fills in.
            </p>
          </div>
          <ol className={divideRows}>
            <li className="flex items-start gap-3 px-4 py-3.5">
              <span
                className={`mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center rounded-full text-xs font-semibold ${
                  hasServers
                    ? 'bg-success-500 text-white'
                    : 'border border-gray-200 text-gray-600 dark:border-gray-700 dark:text-gray-300'
                }`}
              >
                {hasServers ? <Check className="h-3.5 w-3.5" /> : '1'}
              </span>
              <div className="min-w-0">
                <p className="text-sm font-medium text-gray-900 dark:text-white">Add a server</p>
                <p className="text-sm text-gray-500 dark:text-gray-400">
                  {hasServers
                    ? 'This host is already registered.'
                    : 'A VPS install usually adds itself. Otherwise add the host under Servers.'}
                </p>
                {!hasServers && (
                  <Link to="/servers" className={`${headerLink} mt-1`}>
                    Go to Servers
                    <ChevronRight className="h-3.5 w-3.5" />
                  </Link>
                )}
              </div>
            </li>
            <li className="flex items-start gap-3 px-4 py-3.5">
              <span className="mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center rounded-full border border-gray-200 text-xs font-semibold text-gray-600 dark:border-gray-700 dark:text-gray-300">
                2
              </span>
              <div className="min-w-0">
                <p className="text-sm font-medium text-gray-900 dark:text-white">Create a project</p>
                <p className="text-sm text-gray-500 dark:text-gray-400">
                  Projects group environments, applications, databases, and services.
                </p>
                <Link to="/projects" className={`${headerLink} mt-1`}>
                  Create a project
                  <ChevronRight className="h-3.5 w-3.5" />
                </Link>
              </div>
            </li>
            <li className="flex items-start gap-3 px-4 py-3.5">
              <span className="mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center rounded-full border border-gray-200 text-xs font-semibold text-gray-600 dark:border-gray-700 dark:text-gray-300">
                3
              </span>
              <div className="min-w-0">
                <p className="text-sm font-medium text-gray-900 dark:text-white">Deploy something</p>
                <p className="text-sm text-gray-500 dark:text-gray-400">
                  Add an application from Git, or start a one-click service. Freeze the environment
                  later if you need a quiet window.
                </p>
              </div>
            </li>
          </ol>
        </section>
      )}

      {/* No-servers notice (projects exist, no host yet) */}
      {!hasServers && hasProjects && !overview.error && (
        <section className={`${surface} flex flex-wrap items-center gap-4 px-4 py-4`}>
          <span className={iconBox}>
            <Server className="h-4 w-4" />
          </span>
          <div className="min-w-0 flex-1 basis-64">
            <h2 className={sectionTitle}>No servers yet</h2>
            <p className="mt-0.5 text-sm text-gray-500 dark:text-gray-400">
              On a VPS install the first account should auto-add this host with its public IP. You
              can also add any host under Servers.
            </p>
          </div>
          <Link
            to="/servers"
            className="inline-flex h-9 shrink-0 items-center rounded-lg bg-brand-500 px-3.5 text-sm font-medium text-white transition-colors hover:bg-brand-600"
          >
            Go to Servers
          </Link>
        </section>
      )}

      {/* Unified stats strip: one container, five divided cells */}
      <nav
        aria-label="Fleet counts"
        className={`${surface} grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-5`}
      >
        {stats.map((stat, i) => (
          <Link
            key={stat.label}
            to={stat.to}
            className={`${rowHover} min-w-0 px-4 py-4 ${
              /* Hairline dividers that follow the wrapping grid. */
              i > 0 ? 'border-gray-100 dark:border-gray-800' : ''
            } ${i % 2 === 1 ? 'border-l sm:border-l-0' : ''} ${
              i >= 2 ? 'border-t sm:border-t-0' : ''
            } ${i % 3 !== 0 ? 'sm:border-l lg:border-l-0' : ''} ${
              i >= 3 ? 'sm:border-t lg:border-t-0' : ''
            } ${i > 0 ? 'lg:border-l' : ''} ${i === 4 ? 'col-span-2 sm:col-span-1' : ''}`}
          >
            <span className="flex items-center gap-1.5 text-xs font-medium tracking-wide text-gray-500 uppercase dark:text-gray-400">
              <span className="text-gray-400 dark:text-gray-500">{stat.icon}</span>
              <span className="truncate">{stat.label}</span>
            </span>
            <span className="mt-1.5 block text-2xl font-semibold tracking-tight text-gray-900 tabular-nums dark:text-white">
              {stat.value}
            </span>
            <span className="mt-0.5 block truncate text-xs text-gray-500 dark:text-gray-400">
              {stat.sub}
            </span>
          </Link>
        ))}
      </nav>

      {/* Deploy activity, last 7 days */}
      {deployWindow && deploys7d > 0 && (
        <section className={`${surface} px-4 py-3.5`} aria-label="Deploy activity, last 7 days">
          <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1">
            <h2 className={sectionTitle}>Deploy activity</h2>
            <p className="text-xs text-gray-500 dark:text-gray-400">Last 7 days</p>
          </div>
          <div
            className="mt-3 flex h-2 overflow-hidden rounded-full bg-gray-100 dark:bg-white/10"
            role="img"
            aria-label={`Last 7 days: ${deployWindow.finished} finished, ${deployWindow.failed} failed, ${deployWindow.active} active`}
          >
            {deployWindow.finished > 0 && (
              <span
                className="min-w-[3px] bg-success-500"
                style={{ width: `${(deployWindow.finished / deploys7d) * 100}%` }}
              />
            )}
            {deployWindow.failed > 0 && (
              <span
                className="min-w-[3px] bg-error-500"
                style={{ width: `${(deployWindow.failed / deploys7d) * 100}%` }}
              />
            )}
            {deployWindow.active > 0 && (
              <span
                className="min-w-[3px] bg-warning-500"
                style={{ width: `${(deployWindow.active / deploys7d) * 100}%` }}
              />
            )}
          </div>
          <ul className="mt-2.5 flex flex-wrap gap-x-5 gap-y-1 text-xs text-gray-500 dark:text-gray-400">
            <li className="flex items-center gap-1.5">
              <span aria-hidden className="h-2 w-2 rounded-full bg-success-500" />
              <span className="font-medium text-gray-700 tabular-nums dark:text-gray-200">
                {deployWindow.finished}
              </span>
              finished
            </li>
            <li className="flex items-center gap-1.5">
              <span aria-hidden className="h-2 w-2 rounded-full bg-error-500" />
              <span className="font-medium text-gray-700 tabular-nums dark:text-gray-200">
                {deployWindow.failed}
              </span>
              failed
            </li>
            <li className="flex items-center gap-1.5">
              <span aria-hidden className="h-2 w-2 rounded-full bg-warning-500" />
              <span className="font-medium text-gray-700 tabular-nums dark:text-gray-200">
                {deployWindow.active}
              </span>
              active
            </li>
          </ul>
        </section>
      )}

      {/* Main grid: projects/favorites left, status rail right */}
      <div className="grid items-start gap-5 lg:grid-cols-3">
        <div className="min-w-0 space-y-5 lg:col-span-2">
          <section className={surface} aria-label="Projects">
            <div className={headerRow}>
              <h2 className={`${sectionTitle} flex items-center gap-2`}>
                Projects
                {counts ? <CountBadge value={counts.projects} /> : null}
              </h2>
              <div className="flex items-center gap-4">
                <Link to="/projects" className={headerLink}>
                  View all
                  <ChevronRight className="h-3.5 w-3.5" />
                </Link>
                <Link to="/projects" className={headerLink}>
                  <Plus className="h-3.5 w-3.5" />
                  New project
                </Link>
              </div>
            </div>
            {recent.length === 0 ? (
              <div className="px-4 py-10 text-center">
                <span className={`${iconBox} mx-auto h-10 w-10 rounded-xl`}>
                  <FolderKanban className="h-5 w-5" />
                </span>
                <p className="mt-3 text-sm font-medium text-gray-900 dark:text-white">
                  No projects yet
                </p>
                <p className="mx-auto mt-1 max-w-xs text-sm text-gray-500 dark:text-gray-400">
                  A project groups environments, applications, databases, and services.
                </p>
                <Link
                  to="/projects"
                  className="mt-4 inline-flex h-9 items-center gap-1.5 rounded-lg bg-brand-500 px-3.5 text-sm font-medium text-white transition-colors hover:bg-brand-600"
                >
                  <Plus className="h-4 w-4" />
                  Create a project
                </Link>
              </div>
            ) : (
              <ul className={divideRows}>
                {recent.map((p: Project) => (
                  <li key={p.id}>
                    <Link
                      to="/projects/$projectId"
                      params={{ projectId: p.id }}
                      className={`${rowHover} flex items-center gap-3 px-4 py-3.5`}
                    >
                      <span className={iconBox}>
                        <FolderKanban className="h-4 w-4" />
                      </span>
                      <span className="min-w-0 flex-1">
                        <span className="block truncate text-sm font-medium text-gray-900 dark:text-white">
                          {p.name}
                        </span>
                        {p.description ? (
                          <span
                            className="block truncate text-sm text-gray-500 dark:text-gray-400"
                            title={p.description}
                          >
                            {p.description}
                          </span>
                        ) : (
                          <span className="block truncate text-sm text-gray-400 dark:text-gray-500">
                            No description
                          </span>
                        )}
                      </span>
                      <FavoriteStar resourceType="project" resourceId={p.id} name={p.name} />
                      <ChevronRight className="h-4 w-4 shrink-0 text-gray-300 dark:text-gray-600" />
                    </Link>
                  </li>
                ))}
              </ul>
            )}
          </section>

          {favoriteRows.length > 0 && (
            <section className={surface} aria-label="Favorites">
              <div className={headerRow}>
                <h2 className={`${sectionTitle} flex items-center gap-2`}>
                  Favorites
                  <CountBadge value={favoriteRows.length} />
                </h2>
              </div>
              <ul className={divideRows}>
                {favoriteRows.map((f) => (
                  <li
                    key={`${f.resource_type}:${f.resource_id}`}
                    className={`${rowHover} flex items-center gap-3 px-4 py-3`}
                  >
                    <span className={`${iconBox} h-8 w-8`}>{favoriteIcon(f.resource_type)}</span>
                    <span className="min-w-0 flex-1">
                      <ResourceLink
                        item={{
                          resource_type: f.resource_type,
                          resource_id: f.resource_id,
                          project_id: f.project_id,
                          environment_id: f.environment_id,
                        }}
                        className="block truncate text-sm font-medium text-gray-900 hover:text-brand-600 dark:text-white dark:hover:text-brand-400"
                      >
                        {f.name}
                      </ResourceLink>
                      <span className="flex items-center gap-1.5 truncate text-xs text-gray-500 capitalize dark:text-gray-400">
                        {f.status ? (
                          <span
                            aria-hidden
                            className={`h-1.5 w-1.5 shrink-0 rounded-full ${statusClass(f.status)}`}
                          />
                        ) : null}
                        <span className="truncate">
                          {f.resource_type}
                          {f.status ? ` · ${f.status}` : ''}
                        </span>
                      </span>
                    </span>
                    <FavoriteStar resourceType={f.resource_type} resourceId={f.resource_id} name={f.name} />
                  </li>
                ))}
              </ul>
            </section>
          )}
        </div>

        <div className="min-w-0 space-y-5">
          {/* Needs attention, frozen environments included */}
          <section className={surface} aria-label="Needs attention">
            <div className={headerRow}>
              <h2 className={`${sectionTitle} flex items-center gap-2`}>
                Needs attention
                {attentionCount > 0 ? <CountBadge value={attentionCount} /> : null}
              </h2>
            </div>
            {attentionCount === 0 ? (
              <p className="flex items-start gap-2.5 px-4 py-4 text-sm text-gray-500 dark:text-gray-400">
                <span
                  aria-hidden
                  className="mt-0.5 flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-success-50 text-success-600 dark:bg-success-500/15 dark:text-success-500"
                >
                  <Check className="h-3 w-3" />
                </span>
                <span className="min-w-0">
                  All clear. No failed deploys, unhealthy resources, or backup errors.
                </span>
              </p>
            ) : (
              <ul className={divideRows}>
                {frozen.map((env) => (
                  <li key={env.id} className="flex items-start gap-2.5 px-4 py-3">
                    <Snowflake className="mt-0.5 h-4 w-4 shrink-0 text-gray-400 dark:text-gray-500" />
                    <div className="min-w-0 flex-1">
                      <Link
                        to="/projects/$projectId/environments/$envId"
                        params={{ projectId: env.project_id, envId: env.id }}
                        className="block truncate text-sm font-medium text-gray-900 hover:text-brand-600 dark:text-white dark:hover:text-brand-400"
                      >
                        {env.project_name} / {env.name}
                      </Link>
                      <p className="text-sm break-words text-gray-500 dark:text-gray-400">
                        Deployments paused{env.reason ? `: ${env.reason}` : ''}
                      </p>
                    </div>
                  </li>
                ))}
                {attention.map((item) => (
                  <li
                    key={`${item.kind}:${item.resource_type}:${item.resource_id}:${item.at || ''}`}
                    className="flex items-start gap-2.5 px-4 py-3"
                  >
                    <span
                      aria-hidden
                      className={`mt-1.5 h-2 w-2 shrink-0 rounded-full ${statusClass(item.status || 'failed')}`}
                    />
                    <div className="min-w-0 flex-1">
                      <ResourceLink
                        item={item}
                        className="block truncate text-sm font-medium text-gray-900 hover:text-brand-600 dark:text-white dark:hover:text-brand-400"
                      >
                        {item.resource_name || item.resource_type}
                      </ResourceLink>
                      <p
                        className="line-clamp-3 text-sm break-words text-gray-500 dark:text-gray-400"
                        title={item.message || attentionLabel(item)}
                      >
                        {attentionLabel(item)}
                        {item.message && item.message !== attentionLabel(item)
                          ? ` — ${item.message}`
                          : ''}
                        {item.at ? ` · ${ago(item.at)}` : ''}
                      </p>
                    </div>
                  </li>
                ))}
              </ul>
            )}
          </section>

          {/* Server usage from the latest fleet metrics sample */}
          <section className={surface} aria-label="Server usage">
            <div className={headerRow}>
              <h2 className={sectionTitle}>Server usage</h2>
              <Link to="/fleet" className={headerLink}>
                View fleet
                <ChevronRight className="h-3.5 w-3.5" />
              </Link>
            </div>
            {fleet.isLoading ? (
              <div className="space-y-3 px-4 py-4" aria-label="Loading server usage">
                {[0, 1].map((i) => (
                  <div key={i} className="space-y-2">
                    <div className="h-3.5 w-28 animate-pulse rounded bg-gray-100 dark:bg-white/10" />
                    <div className="h-1 w-full animate-pulse rounded-full bg-gray-100 dark:bg-white/10" />
                    <div className="h-1 w-full animate-pulse rounded-full bg-gray-100 dark:bg-white/10" />
                  </div>
                ))}
              </div>
            ) : fleet.error ? (
              <p className="px-4 py-4 text-sm text-gray-500 dark:text-gray-400" role="alert">
                Could not load server usage. {fleet.error.message}
              </p>
            ) : topServers.length === 0 ? (
              <p className="px-4 py-4 text-sm text-gray-500 dark:text-gray-400">
                No servers yet.{' '}
                <Link to="/servers" className="font-medium text-brand-600 hover:text-brand-700 dark:text-brand-400">
                  Add a server
                </Link>
              </p>
            ) : (
              <ul className={divideRows}>
                {topServers.map((s) => {
                  const cpu = s.cpu_percent ?? null
                  const ram = ratioPercent(s.memory_used_bytes, s.memory_total_bytes)
                  const disk = ratioPercent(s.disk_used_bytes, s.disk_total_bytes)
                  const hasSample = cpu != null || ram != null || disk != null
                  return (
                    <li key={s.server_id} className="px-4 py-3.5">
                      <div className="flex items-center gap-2">
                        <span
                          aria-hidden
                          title={s.reachable ? 'Reachable' : 'Unreachable'}
                          className={`h-2 w-2 shrink-0 rounded-full ${
                            s.reachable ? 'bg-success-500' : 'bg-gray-300 dark:bg-gray-600'
                          }`}
                        />
                        <Link
                          to="/servers/$serverId"
                          params={{ serverId: s.server_id }}
                          className="min-w-0 flex-1 truncate text-sm font-medium text-gray-900 hover:text-brand-600 dark:text-white dark:hover:text-brand-400"
                        >
                          {s.name}
                        </Link>
                        <span className="shrink-0 text-xs text-gray-400 tabular-nums dark:text-gray-500">
                          {s.recorded_at ? ago(s.recorded_at) : s.ip}
                        </span>
                      </div>
                      {hasSample ? (
                        <div className="mt-2.5 space-y-1.5 pl-4">
                          <UsageBar label="CPU" percent={cpu} />
                          <UsageBar label="RAM" percent={ram} />
                          <UsageBar label="Disk" percent={disk} />
                        </div>
                      ) : (
                        <p className="mt-1.5 pl-4 text-xs text-gray-500 dark:text-gray-400">
                          No Sentinel sample yet
                          {s.reachable ? '' : ' · unreachable'}
                        </p>
                      )}
                    </li>
                  )
                })}
              </ul>
            )}
          </section>

          {/* Recent deployments timeline */}
          <section className={surface} aria-label="Recent deployments">
            <div className={headerRow}>
              <h2 className={sectionTitle}>Recent deployments</h2>
            </div>
            {deployments.length === 0 ? (
              <p className="px-4 py-4 text-sm text-gray-500 dark:text-gray-400">
                No deployments yet.
              </p>
            ) : (
              <ul className="px-4 py-3.5">
                {deployments.map((dep, i) => (
                  <li key={dep.id} className="relative flex gap-3 pb-4 last:pb-0">
                    {i < deployments.length - 1 && (
                      <span
                        aria-hidden
                        className="absolute top-4 bottom-0 left-[3.5px] w-px bg-gray-200 dark:bg-gray-800"
                      />
                    )}
                    <span
                      aria-hidden
                      title={dep.status}
                      className={`relative mt-1.5 h-2 w-2 shrink-0 rounded-full ${statusClass(dep.status)}`}
                    />
                    <div className="min-w-0 flex-1">
                      <DeploymentLink dep={dep}>{dep.resource_name || 'Deployment'}</DeploymentLink>
                      <p className="truncate text-xs text-gray-500 dark:text-gray-400">
                        {dep.status.replace('_', ' ').replace(/^./, (c) => c.toUpperCase())}
                        {typeof dep.duration_seconds === 'number'
                          ? ` · ${dep.duration_seconds}s`
                          : ''}
                        {` · ${ago(dep.created_at)}`}
                      </p>
                      {dep.commit_message ? (
                        <p
                          className="truncate text-xs text-gray-400 dark:text-gray-500"
                          title={dep.commit_message}
                        >
                          {dep.commit_message}
                        </p>
                      ) : null}
                    </div>
                  </li>
                ))}
              </ul>
            )}
          </section>
        </div>
      </div>
    </div>
  )
}
