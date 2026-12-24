import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ConfirmProvider } from '../components/ConfirmDialog'
import { ToastProvider } from '../components/Toast'
import { McpPage } from './Mcp'

const mcpTokens = vi.fn()
const createMcpToken = vi.fn()
const deleteMcpToken = vi.fn()
const mcpTools = vi.fn()
const mcpActivity = vi.fn()
let isInstanceAdmin = false

vi.mock('../lib/api', () => ({
  api: {
    mcpTokens: (...args: unknown[]) => mcpTokens(...args),
    createMcpToken: (...args: unknown[]) => createMcpToken(...args),
    deleteMcpToken: (...args: unknown[]) => deleteMcpToken(...args),
    mcpTools: (...args: unknown[]) => mcpTools(...args),
    mcpActivity: (...args: unknown[]) => mcpActivity(...args),
    stepUp: async () => ({ status: 'ok', step_up_window_seconds: 300 }),
  },
  ApiError: class ApiError extends Error {
    status = 0
    code?: string
  },
  setStepUpHandler: () => undefined,
}))

vi.mock('../lib/auth', () => ({
  useAuth: () => ({ isInstanceAdmin, team: { role: 'owner' } }),
}))

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <ConfirmProvider>
          <McpPage />
        </ConfirmProvider>
      </ToastProvider>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  isInstanceAdmin = false
  mcpTokens.mockResolvedValue({
    tokens: [
      {
        id: 'tok-1',
        name: 'claude-code',
        scopes: ['read', 'deploy'],
        expires_at: '2027-01-01T00:00:00Z',
        last_used_at: '2026-12-20T10:00:00Z',
        created_at: '2026-12-01T10:00:00Z',
        revoked_at: null,
      },
      {
        id: 'tok-2',
        name: 'old-agent',
        scopes: ['destructive'],
        expires_at: null,
        last_used_at: null,
        created_at: '2026-11-01T10:00:00Z',
        revoked_at: '2026-12-10T10:00:00Z',
      },
    ],
  })
  mcpTools.mockResolvedValue({
    count: 3,
    tools: [
      {
        name: 'list_projects',
        description: 'List all projects',
        group: 'Projects',
        scope: 'read',
        destructive: false,
      },
      {
        name: 'delete_project',
        description: 'Delete a project',
        group: 'Projects',
        scope: 'destructive',
        destructive: true,
      },
      {
        name: 'deploy_app',
        description: 'Deploy an application',
        group: 'Deployments',
        scope: 'deploy',
        destructive: false,
      },
    ],
  })
  mcpActivity.mockResolvedValue({
    activity: [
      {
        id: 'act-1',
        created_at: '2026-12-24T09:00:00Z',
        tool: 'deploy_app',
        success: true,
        resource_id: 'app-1',
        user_name: 'Foisal',
      },
      { id: 'act-2', created_at: '2026-12-24T08:00:00Z', tool: 'delete_project', success: false },
    ],
  })
  createMcpToken.mockResolvedValue({
    token: {
      id: 'tok-3',
      name: 'cursor',
      scopes: ['read', 'deploy'],
      expires_at: null,
      last_used_at: null,
      created_at: '2026-12-24T10:00:00Z',
      revoked_at: null,
    },
    plaintext: 'dfmcp_testsecret123',
  })
  deleteMcpToken.mockResolvedValue(undefined)
})

describe('McpPage', () => {
  it('renders endpoint, tokens with scope badges, grouped tools and activity', async () => {
    renderPage()
    expect(screen.getByRole('heading', { name: 'MCP' })).toBeInTheDocument()
    expect(screen.getByText(`${window.location.origin}/mcp`)).toBeInTheDocument()

    expect(await screen.findByText('claude-code')).toBeInTheDocument()
    expect(screen.getByText('Active')).toBeInTheDocument()
    expect(screen.getByText('Revoked')).toBeInTheDocument()
    // Scope badges appear in both the token table and the tools catalog.
    expect(screen.getAllByText('Read').length).toBeGreaterThan(1)
    expect(screen.getAllByText('Deploy').length).toBeGreaterThan(1)
    expect(screen.getAllByText('Destructive').length).toBeGreaterThan(1)

    expect(await screen.findByText('Tools (3)')).toBeInTheDocument()
    expect(screen.getByText('Projects (2)')).toBeInTheDocument()
    expect(screen.getByText('Deployments (1)')).toBeInTheDocument()
    expect(screen.getByText('list_projects')).toBeInTheDocument()

    expect(await screen.findByText('Success')).toBeInTheDocument()
    expect(screen.getByText('Failed')).toBeInTheDocument()
  })

  it('filters tools by search', async () => {
    const user = userEvent.setup()
    renderPage()
    expect(await screen.findByText('list_projects')).toBeInTheDocument()
    await user.type(screen.getByLabelText('Search tools'), 'deploy_app')
    // deploy_app also appears in recent activity.
    expect(screen.getAllByText('deploy_app').length).toBeGreaterThan(0)
    expect(screen.queryByText('list_projects')).not.toBeInTheDocument()
  })

  it('disables the admin scope for non-instance-admins and enables it for admins', async () => {
    const { unmount } = renderPage()
    expect(await screen.findByText('claude-code')).toBeInTheDocument()
    expect(screen.getByLabelText(/Admin/)).toBeDisabled()
    expect(screen.getByText(/Instance admins only/)).toBeInTheDocument()
    unmount()

    isInstanceAdmin = true
    renderPage()
    expect(await screen.findByText('claude-code')).toBeInTheDocument()
    expect(screen.getByLabelText(/Admin/)).toBeEnabled()
  })

  it('create flow masks the plaintext by default, reveals on demand, then dismiss removes it', async () => {
    const user = userEvent.setup()
    renderPage()
    expect(await screen.findByText('claude-code')).toBeInTheDocument()

    await user.type(screen.getByLabelText('Name'), 'cursor')
    await user.click(screen.getByLabelText(/Deploy/))
    await user.click(screen.getByRole('button', { name: 'Create token' }))

    expect(createMcpToken).toHaveBeenCalledWith({
      name: 'cursor',
      scopes: ['read', 'deploy'],
      expires_days: 30,
    })
    expect(await screen.findByRole('button', { name: 'Reveal MCP token' })).toBeInTheDocument()
    expect(document.body.textContent).not.toContain('dfmcp_testsecret123')
    // Warning banner + success toast both carry this phrase.
    expect(screen.getAllByText(/will not be shown again/).length).toBeGreaterThan(0)
    expect(
      screen.getByText(
        `claude mcp add --transport http dockfin ${window.location.origin}/mcp --header "Authorization: Bearer <` + 'redacted>' + '"',
      ),
    ).toBeInTheDocument()
    const json = screen.getByText(/"mcpServers"/)
    expect(json.textContent).toContain(`${window.location.origin}/mcp`)
    expect(json.textContent).toContain('Bearer ' + '<' + 'redacted>')
    await user.click(screen.getByRole('button', { name: 'Reveal MCP token' }))
    expect(screen.getByText('dfmcp_testsecret123')).toBeInTheDocument()

    const createdSection = screen.getByLabelText('New MCP token')
    await user.click(within(createdSection).getByRole('button', { name: 'Dismiss' }))
    expect(screen.queryByText('dfmcp_testsecret123')).not.toBeInTheDocument()
    expect(screen.queryByText(/claude mcp add/)).not.toBeInTheDocument()
  })

  it('revokes a token after confirmation', async () => {
    const user = userEvent.setup()
    renderPage()
    const row = (await screen.findByText('claude-code')).closest('tr')!
    await user.click(within(row).getByRole('button', { name: 'Revoke' }))
    expect(await screen.findByText(/Any agent using it stops working/)).toBeInTheDocument()
    const dialog = screen.getByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: 'Revoke' }))
    expect(deleteMcpToken).toHaveBeenCalledWith('tok-1')
  })

  it('shows empty and error states', async () => {
    mcpTokens.mockResolvedValue({ tokens: [] })
    mcpTools.mockRejectedValue(new Error('boom'))
    mcpActivity.mockResolvedValue({ activity: [] })
    renderPage()
    expect(await screen.findByText(/No MCP tokens yet/)).toBeInTheDocument()
    expect(await screen.findByText('Could not load MCP tools.')).toBeInTheDocument()
    expect(screen.getByText('No agent activity yet.')).toBeInTheDocument()
  })
})
