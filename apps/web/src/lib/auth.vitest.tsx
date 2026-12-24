import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { AuthProvider, useAuth } from './auth'

const me = vi.fn()
const logoutApi = vi.fn()

vi.mock('./api', () => ({
  LAST_ENV_KEY: 'dockfin:last_environment_id',
  LAST_TERM_SERVER_KEY: 'dockfin:last_terminal_server_id',
  ApiError: class ApiError extends Error {
    status: number
    constructor(status: number, message: string) {
      super(message)
      this.status = status
    }
  },
  api: {
    me: (...args: unknown[]) => me(...args),
    logout: (...args: unknown[]) => logoutApi(...args),
  },
}))

function Probe() {
  const { user, team, refresh, logout } = useAuth()
  return (
    <div>
      <span>{user ? `${user.id}:${team?.id}` : 'signed-out'}</span>
      <button type="button" onClick={() => void refresh()}>
        refresh
      </button>
      <button type="button" onClick={() => void logout()}>
        logout
      </button>
    </div>
  )
}

function renderAuth(client: QueryClient) {
  return render(
    <QueryClientProvider client={client}>
      <AuthProvider>
        <Probe />
      </AuthProvider>
    </QueryClientProvider>,
  )
}

const asUser = (userId: string, teamId: string) => ({
  user: { id: userId, email: `${userId}@example.com`, name: userId },
  team: { id: teamId, name: teamId, personal: true },
  teams: [],
  is_instance_admin: false,
})

beforeEach(() => {
  vi.clearAllMocks()
  window.localStorage.clear()
  logoutApi.mockResolvedValue(undefined)
})

describe('AuthProvider identity changes', () => {
  it('clears the query cache and last-resource keys on team switch and logout', async () => {
    const user = userEvent.setup()
    const client = new QueryClient()
    me.mockResolvedValue(asUser('u1', 't1'))
    renderAuth(client)
    expect(await screen.findByText('u1:t1')).toBeInTheDocument()

    client.setQueryData(['projects'], [{ id: 'secret-project' }])
    window.localStorage.setItem('dockfin:last_environment_id', 'env-t1')

    // Same user, different team: previous team's cache must not survive.
    me.mockResolvedValue(asUser('u1', 't2'))
    await user.click(screen.getByRole('button', { name: 'refresh' }))
    expect(await screen.findByText('u1:t2')).toBeInTheDocument()
    expect(client.getQueryData(['projects'])).toBeUndefined()
    expect(window.localStorage.getItem('dockfin:last_environment_id')).toBeNull()

    client.setQueryData(['env-vars'], [{ key: 'TOKEN' }])
    window.localStorage.setItem('dockfin:last_terminal_server_id', 'srv-1')
    await user.click(screen.getByRole('button', { name: 'logout' }))
    expect(await screen.findByText('signed-out')).toBeInTheDocument()
    await waitFor(() => expect(client.getQueryData(['env-vars'])).toBeUndefined())
    expect(window.localStorage.getItem('dockfin:last_terminal_server_id')).toBeNull()
  })

  it('keeps the cache when refresh returns the same identity', async () => {
    const user = userEvent.setup()
    const client = new QueryClient()
    me.mockResolvedValue(asUser('u1', 't1'))
    renderAuth(client)
    expect(await screen.findByText('u1:t1')).toBeInTheDocument()
    client.setQueryData(['projects'], [{ id: 'p1' }])
    await user.click(screen.getByRole('button', { name: 'refresh' }))
    expect(client.getQueryData(['projects'])).toEqual([{ id: 'p1' }])
  })
})
