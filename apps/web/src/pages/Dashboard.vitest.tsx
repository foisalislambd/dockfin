import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ConfirmProvider } from '../components/ConfirmDialog'
import { ToastProvider } from '../components/Toast'
import { DashboardPage } from './Dashboard'

const overview = vi.fn()
const fleetMetrics = vi.fn()
const favorites = vi.fn()
const toggleFavorite = vi.fn()
const deletions = vi.fn()

vi.mock('../lib/api', () => ({
  api: {
    overview: (...args: unknown[]) => overview(...args),
    fleetMetrics: (...args: unknown[]) => fleetMetrics(...args),
    favorites: (...args: unknown[]) => favorites(...args),
    toggleFavorite: (...args: unknown[]) => toggleFavorite(...args),
    deletions: (...args: unknown[]) => deletions(...args),
    retryDeletion: vi.fn(),
    forgetDeletion: vi.fn(),
  },
}))

vi.mock('../lib/auth', () => ({
  useAuth: () => ({ user: { name: 'Demo Admin' } }),
}))

vi.mock('@tanstack/react-router', () => ({
  Link: ({
    to,
    params,
    className,
    children,
  }: {
    to: string
    params?: Record<string, string>
    className?: string
    children: React.ReactNode
  }) => {
    let href = to
    for (const [key, value] of Object.entries(params ?? {})) {
      href = href.replace(`$${key}`, value)
    }
    return (
      <a href={href} className={className}>
        {children}
      </a>
    )
  },
}))

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <ConfirmProvider>
          <DashboardPage />
        </ConfirmProvider>
      </ToastProvider>
    </QueryClientProvider>,
  )
}

const richOverview = {
  counts: { servers: 2, projects: 2, applications: 3, databases: 1, services: 2 },
  deploy_window: { finished: 8, failed: 2, active: 1, cancelled: 0 },
  queue: { queued: 0, in_progress: 0 },
  recent_projects: [
    { id: 'p1', name: 'Demo Shop', description: 'Storefront and checkout' },
    { id: 'p2', name: 'Internal Tools', description: '' },
  ],
  deployments: [
    {
      id: 'd1',
      status: 'finished',
      resource_type: 'application',
      resource_id: 'a1',
      resource_name: 'demo-web',
      project_id: 'p1',
      environment_id: 'e1',
      commit_sha: 'abc',
      commit_message: 'Fix checkout totals',
      created_at: new Date(Date.now() - 11 * 60_000).toISOString(),
      duration_seconds: 73,
    },
    {
      id: 'd2',
      status: 'in_progress',
      resource_type: 'service',
      resource_id: 's1',
      resource_name: 'demo-dashy',
      commit_sha: '',
      commit_message: '',
      created_at: new Date(Date.now() - 2 * 60_000).toISOString(),
    },
  ],
  attention: [
    {
      kind: 'backup_failed',
      resource_type: 'application',
      resource_id: 'a1',
      resource_name: 'demo-web',
      project_id: 'p1',
      environment_id: 'e1',
      status: 'failed',
      message: 'no volume paths or named volumes found on server',
      at: new Date(Date.now() - 30 * 60_000).toISOString(),
    },
  ],
  frozen_environments: [
    {
      id: 'e2',
      name: 'staging',
      project_id: 'p2',
      project_name: 'Internal Tools',
      reason: 'maintenance window',
    },
  ],
}

beforeEach(() => {
  vi.clearAllMocks()
  overview.mockResolvedValue(richOverview)
  fleetMetrics.mockResolvedValue({
    servers: [
      {
        server_id: 'srv1',
        name: 'prod-1',
        ip: '203.0.113.10',
        reachable: true,
        proxy_type: 'traefik',
        proxy_status: 'running',
        cpu_percent: 42,
        memory_used_bytes: 6_000,
        memory_total_bytes: 10_000,
        disk_used_bytes: 30_000,
        disk_total_bytes: 100_000,
        recorded_at: new Date(Date.now() - 60_000).toISOString(),
      },
      {
        server_id: 'srv2',
        name: 'backup-1',
        ip: '203.0.113.11',
        reachable: false,
        proxy_type: 'traefik',
        proxy_status: 'unknown',
        cpu_percent: null,
        memory_used_bytes: null,
        memory_total_bytes: null,
        disk_used_bytes: null,
        disk_total_bytes: null,
        recorded_at: null,
      },
    ],
  })
  favorites.mockResolvedValue({
    favorites: [
      {
        resource_type: 'application',
        resource_id: 'a1',
        name: 'demo-web',
        status: 'running',
        project_id: 'p1',
        environment_id: 'e1',
        created_at: '2026-12-20T10:00:00Z',
      },
    ],
  })
  toggleFavorite.mockResolvedValue({})
  deletions.mockResolvedValue({ deletions: [] })
})

describe('DashboardPage', () => {
  it('renders greeting without summary line, quick actions, stats strip and deploy bar', async () => {
    renderPage()
    expect(
      await screen.findByRole('heading', { name: 'Welcome, Demo Admin' }),
    ).toBeInTheDocument()
    // No health-summary line under the greeting (owner request).
    expect(screen.queryByText(/items need attention/)).not.toBeInTheDocument()
    expect(screen.queryByText(/deploys in the last 7 days/)).not.toBeInTheDocument()

    expect(screen.getByRole('link', { name: /New application/ })).toHaveAttribute(
      'href',
      '/applications/new',
    )
    expect(screen.getByRole('link', { name: /New service/ })).toHaveAttribute(
      'href',
      '/services/new',
    )
    expect(screen.getAllByRole('link', { name: /New project/ })[0]).toHaveAttribute(
      'href',
      '/projects',
    )

    const strip = screen.getByRole('navigation', { name: 'Fleet counts' })
    for (const label of ['Servers', 'Projects', 'Applications', 'Databases', 'Services']) {
      expect(within(strip).getByText(label)).toBeInTheDocument()
    }
    expect(within(strip).getByText('1 reachable')).toBeInTheDocument()
    expect(within(strip).getByText('6 resources')).toBeInTheDocument()

    expect(
      screen.getByRole('img', {
        name: 'Last 7 days: 8 finished, 2 failed, 1 active',
      }),
    ).toBeInTheDocument()
    expect(screen.getByText('finished')).toBeInTheDocument()
    expect(screen.getByText('failed')).toBeInTheDocument()
    expect(screen.getByText('active')).toBeInTheDocument()
  })

  it('renders project rows, favorites, attention, server usage and deployments', async () => {
    const user = userEvent.setup()
    renderPage()

    const projects = await screen.findByRole('region', { name: 'Projects' })
    expect(within(projects).getByText('Demo Shop')).toBeInTheDocument()
    expect(within(projects).getByText('Storefront and checkout')).toBeInTheDocument()
    expect(within(projects).getByRole('link', { name: /View all/ })).toHaveAttribute(
      'href',
      '/projects',
    )
    await user.click(within(projects).getByRole('button', { name: 'Star Demo Shop' }))
    expect(toggleFavorite).toHaveBeenCalledWith('project', 'p1')

    const favs = screen.getByRole('region', { name: 'Favorites' })
    expect(within(favs).getByRole('link', { name: 'demo-web' })).toHaveAttribute(
      'href',
      '/projects/p1/environments/e1/applications/a1',
    )

    const attention = screen.getByRole('region', { name: 'Needs attention' })
    expect(within(attention).getByText('Internal Tools / staging')).toBeInTheDocument()
    expect(
      within(attention).getByText(/Deployments paused: maintenance window/),
    ).toBeInTheDocument()
    expect(within(attention).getByText(/Backup failed — no volume paths/)).toBeInTheDocument()

    const usage = await screen.findByRole('region', { name: 'Server usage' })
    expect(await within(usage).findByText('prod-1')).toBeInTheDocument()
    expect(within(usage).getByRole('img', { name: 'CPU: 42%' })).toBeInTheDocument()
    expect(within(usage).getByRole('img', { name: 'RAM: 60%' })).toBeInTheDocument()
    expect(within(usage).getByRole('img', { name: 'Disk: 30%' })).toBeInTheDocument()
    expect(within(usage).getByText(/No Sentinel sample yet/)).toBeInTheDocument()
    expect(within(usage).getByRole('link', { name: /View fleet/ })).toHaveAttribute(
      'href',
      '/fleet',
    )

    const deploys = screen.getByRole('region', { name: 'Recent deployments' })
    expect(within(deploys).getByRole('link', { name: 'demo-web' })).toHaveAttribute(
      'href',
      '/projects/p1/environments/e1/applications/a1/deployments/d1',
    )
    expect(within(deploys).getByText(/Finished · 73s/)).toBeInTheDocument()
    expect(within(deploys).getByText('Fix checkout totals')).toBeInTheDocument()
  })

  it('shows getting-started checklist and empty states with no projects', async () => {
    overview.mockResolvedValue({
      counts: { servers: 0, projects: 0, applications: 0, databases: 0, services: 0 },
      deploy_window: { finished: 0, failed: 0, active: 0, cancelled: 0 },
      queue: { queued: 0, in_progress: 0 },
      recent_projects: [],
      deployments: [],
      attention: [],
      frozen_environments: [],
    })
    fleetMetrics.mockResolvedValue({ servers: [] })
    favorites.mockResolvedValue({ favorites: [] })
    renderPage()

    expect(await screen.findByText('Get the first deploy out')).toBeInTheDocument()
    const checklist = screen.getByRole('region', { name: 'Getting started' })
    expect(within(checklist).getByText('Add a server')).toBeInTheDocument()
    // Step title + its link share the label.
    expect(within(checklist).getAllByText('Create a project')).toHaveLength(2)
    expect(within(checklist).getByText('Deploy something')).toBeInTheDocument()
    expect(screen.queryByText(/Set up your first deploy/)).not.toBeInTheDocument()
    // Deploy bar hidden when the window is all zero.
    expect(screen.queryByText('Deploy activity')).not.toBeInTheDocument()
    expect(screen.getByText('No projects yet')).toBeInTheDocument()
    expect(screen.getByText(/All clear/)).toBeInTheDocument()
    expect(await screen.findByText(/No servers yet/)).toBeInTheDocument()
    expect(screen.getByText('No deployments yet.')).toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Favorites' })).not.toBeInTheDocument()
  })

  it('keeps the error state and placeholder counts when overview fails', async () => {
    overview.mockRejectedValue(new Error('boom'))
    renderPage()
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Could not load the fleet pulse. boom',
    )
    const strip = screen.getByRole('navigation', { name: 'Fleet counts' })
    expect(within(strip).getAllByText('—')).toHaveLength(5)
  })
})
