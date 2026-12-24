import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { ConfirmProvider } from './ConfirmDialog'
import { appendDomainEntry, DomainsPanel } from './DomainsPanel'
import { HealthcheckNote } from './HealthcheckNote'
import { PersistentStoragesPanel } from './PersistentStoragesPanel'
import { Btn } from './ui/Button'

vi.mock('../lib/api', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../lib/api')>()
  return {
    ...actual,
    api: {
      ...actual.api,
      generateDomain: vi.fn(async () => ({ fqdn: 'http://web.203.0.113.10.sslip.io' })),
      getServer: vi.fn(async () => ({ public_ip: '203.0.113.10', ip: '203.0.113.10' })),
      checkDomainDNS: vi.fn(async () => ({ ok: true, records: [] })),
      listResourceVolumes: vi.fn(async () => ({
        volumes: [
          { id: 'v1', name: 'uploads', mount_path: '/app/uploads', host_path: '', is_file: false },
        ],
      })),
      deleteResourceVolume: vi.fn(async () => ({})),
    },
  }
})

describe('appendDomainEntry', () => {
  it('appends a generated domain instead of replacing existing ones', () => {
    expect(appendDomainEntry(['https://app.example.com'], 'http://web.203.0.113.10.sslip.io')).toEqual([
      'https://app.example.com',
      'http://web.203.0.113.10.sslip.io',
    ])
  })

  it('dedupes and ignores empty values', () => {
    expect(appendDomainEntry(['https://app.example.com'], 'app.example.com')).toEqual([
      'https://app.example.com',
    ])
    expect(appendDomainEntry(['https://app.example.com'], '')).toEqual(['https://app.example.com'])
  })
})

describe('DomainsPanel', () => {
  it('has a visible Add button and generate keeps existing domains', async () => {
    const onChange = vi.fn()
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <DomainsPanel value="https://app.example.com" onChange={onChange} resourceName="web" />
      </QueryClientProvider>,
    )
    const add = screen.getByRole('button', { name: 'Add' })
    expect(add).toBeDisabled()
    expect(add).toHaveAttribute('title', 'Type a domain first')

    await userEvent.type(screen.getByPlaceholderText('Add domain…'), 'api.example.com')
    await userEvent.click(add)
    expect(onChange).toHaveBeenLastCalledWith('https://app.example.com,https://api.example.com')

    await userEvent.click(screen.getByRole('button', { name: 'Generate free domain' }))
    // Existing domains survive; the generated one is appended.
    expect(onChange).toHaveBeenLastCalledWith(
      'https://app.example.com,https://api.example.com,http://web.203.0.113.10.sslip.io',
    )
  })
})

describe('Btn disabledReason', () => {
  it('explains why a button is disabled', () => {
    render(
      <Btn disabled disabledReason="Enter a name first">
        Save
      </Btn>,
    )
    expect(screen.getByRole('button', { name: 'Save' })).toHaveAttribute(
      'title',
      'Enter a name first',
    )
  })
})

describe('HealthcheckNote', () => {
  it('tells service users healthcheck lives in compose YAML', () => {
    render(<HealthcheckNote kind="service" status="healthy" />)
    expect(screen.getByText(/add a/)).toBeTruthy()
    expect(screen.getByText('healthcheck:')).toBeTruthy()
  })

  it('tells database users the engine healthcheck is built in', () => {
    render(<HealthcheckNote kind="database" status="running" />)
    expect(screen.getByText(/ships its own healthcheck/)).toBeTruthy()
  })
})

describe('PersistentStoragesPanel volume remove', () => {
  it('asks for confirmation before removing a mount', async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <ConfirmProvider>
          <PersistentStoragesPanel editable applicationId="app-1" />
        </ConfirmProvider>
      </QueryClientProvider>,
    )
    await userEvent.click(await screen.findByRole('button', { name: 'Remove' }))
    expect(await screen.findByText(/Remove the "uploads" mount/)).toBeTruthy()
    expect(screen.getByText(/Files already on the host are not deleted/)).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }))
  })
})
