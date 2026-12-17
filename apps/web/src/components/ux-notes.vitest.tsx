import { render, screen } from '@testing-library/react'
import { LayoutGrid, Settings } from 'lucide-react'
import { describe, expect, it, vi } from 'vitest'
import type { Deployment } from '../lib/api'
import { DeploymentRows, productionStatus } from './AppOverview'
import { ConfigSideNav } from './ConfigSideNav'

const dep = (over: Partial<Deployment>): Deployment => ({
  id: 'bce57b6e-0000-0000-0000-000000000000',
  status: 'in_progress',
  current_stage: 'scan',
  created_at: new Date().toISOString(),
  error_message: '',
  ...over,
})

describe('productionStatus', () => {
  it('shows the live app status while only the image scan runs', () => {
    expect(productionStatus('running', dep({}))).toEqual({ badge: 'running', scanning: true })
    expect(productionStatus('healthy', dep({}))).toEqual({ badge: 'healthy', scanning: true })
  })

  it('keeps In Progress while the deploy itself is still running', () => {
    expect(productionStatus('running', dep({ current_stage: 'build' }))).toEqual({
      badge: 'in_progress',
      scanning: false,
    })
    expect(productionStatus('exited', dep({}))).toEqual({ badge: 'in_progress', scanning: true })
    expect(productionStatus('running', dep({ status: 'finished', current_stage: 'finalize' }))).toEqual({
      badge: 'finished',
      scanning: false,
    })
  })
})

describe('DeploymentRows', () => {
  it('labels the scan stage and offers no cancel for it', () => {
    render(<DeploymentRows deployments={[dep({})]} onOpen={vi.fn()} onCancel={vi.fn()} />)
    expect(screen.getByText('Image scan')).toBeTruthy()
    expect(screen.queryByText('Cancel')).toBeNull()
  })

  it('still offers cancel during a real deploy stage', () => {
    render(
      <DeploymentRows deployments={[dep({ current_stage: 'build' })]} onOpen={vi.fn()} onCancel={vi.fn()} />,
    )
    expect(screen.getByText('Building')).toBeTruthy()
    expect(screen.getByText('Cancel')).toBeTruthy()
  })
})

describe('ConfigSideNav mobile tabs', () => {
  it('renders a horizontal tab bar for small screens and hides the side nav there', () => {
    const { container } = render(
      <ConfigSideNav
        items={[
          { id: 'overview', label: 'Overview', icon: LayoutGrid },
          { id: 'general', label: 'General', icon: Settings },
        ]}
        groups={[{ label: 'Settings', ids: ['general'] }]}
        pinned={['overview']}
        active="overview"
        onSelect={vi.fn()}
      />,
    )
    const mobile = container.querySelector('nav[aria-label="Resource sections"]')
    expect(mobile?.className).toContain('overflow-x-auto')
    expect(mobile?.className).toContain('md:hidden')
    expect(mobile?.querySelector('[aria-current="page"]')?.textContent).toContain('Overview')
    const aside = container.querySelector('aside')
    expect(aside?.className).toContain('hidden')
    expect(aside?.className).toContain('md:flex')
  })
})

import { UpdaterStatusView, UPDATER_REPAIR_COMMAND } from './UpdaterStatusPanel'

describe('UpdaterStatusView', () => {
  it('healthy: Update now enabled, no repair box', () => {
    render(
      <UpdaterStatusView
        info={{ configured: true, healthy: true, state: 'healthy', message: 'ok', helper_status: 'idle' }}
        canEdit
        onCheck={vi.fn()}
        onUpdate={vi.fn()}
      />,
    )
    expect(screen.getByText(/Updater helper: Healthy/)).toBeTruthy()
    expect((screen.getByText('Update now') as HTMLButtonElement).disabled).toBe(false)
    expect(screen.queryByText(UPDATER_REPAIR_COMMAND)).toBeNull()
  })

  it('unreachable: Update now disabled with repair command and copy', () => {
    render(
      <UpdaterStatusView
        info={{ configured: true, healthy: false, state: 'unreachable', message: 'down' }}
        canEdit
        onCheck={vi.fn()}
        onUpdate={vi.fn()}
      />,
    )
    expect(screen.getByText(/Updater helper: Unreachable/)).toBeTruthy()
    expect((screen.getByText('Update now') as HTMLButtonElement).disabled).toBe(true)
    expect(screen.getByText(UPDATER_REPAIR_COMMAND)).toBeTruthy()
    expect(screen.getByText('Copy')).toBeTruthy()
    expect(screen.getByText('Check now')).toBeTruthy()
  })

  it('not configured legacy state', () => {
    render(
      <UpdaterStatusView
        info={{ configured: false, healthy: false, state: 'not_configured', message: 'legacy' }}
        canEdit
        onCheck={vi.fn()}
        onUpdate={vi.fn()}
      />,
    )
    expect(screen.getByText(/Not configured \(legacy\)/)).toBeTruthy()
  })
})
