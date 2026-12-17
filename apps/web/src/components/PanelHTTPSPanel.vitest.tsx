import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { PanelHTTPSView } from './PanelHTTPSPanel'

describe('PanelHTTPSView', () => {
  it('shows active IP certificate with expiry', () => {
    render(
      <PanelHTTPSView
        info={{
          enabled: true,
          state: 'active',
          identifier: '178.18.243.148',
          is_ip: true,
          url: 'https://178.18.243.148/',
          issuer: 'YR2',
          not_after: '2026-12-23T23:29:19Z',
        }}
        canEdit
        busy={false}
        onRenew={vi.fn()}
        onToggle={vi.fn()}
      />,
    )
    expect(screen.getByText(/Panel HTTPS: Active/)).toBeTruthy()
    expect(screen.getByText(/IP certificate for 178\.18\.243\.148/)).toBeTruthy()
    expect(screen.getByRole('link', { name: 'https://178.18.243.148/' })).toBeTruthy()
  })

  it('shows issuance failure with the error and fallback note', () => {
    render(
      <PanelHTTPSView
        info={{
          enabled: true,
          state: 'failed',
          identifier: '178.18.243.148',
          is_ip: true,
          last_error: 'proxy not running yet',
        }}
        canEdit
        busy={false}
        onRenew={vi.fn()}
        onToggle={vi.fn()}
      />,
    )
    expect(screen.getByText(/Issuance failed/)).toBeTruthy()
    expect(screen.getByText(/proxy not running yet/)).toBeTruthy()
    expect(screen.getByText(/never be locked out/)).toBeTruthy()
  })
})
