import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { MaskedSecret, SecretValue } from './SecretValue'

describe('MaskedSecret', () => {
  it('masks by default, reveals on demand, and re-masks on value change', async () => {
    const user = userEvent.setup()
    const { rerender } = render(<MaskedSecret value="s3cr3t-value" label="token" />)
    expect(screen.queryByText('s3cr3t-value')).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Reveal token' }))
    expect(screen.getByText('s3cr3t-value')).toBeInTheDocument()
    rerender(<MaskedSecret value="other-value" label="token" />)
    expect(screen.queryByText('other-value')).not.toBeInTheDocument()
    expect(screen.queryByText('s3cr3t-value')).not.toBeInTheDocument()
  })
})

describe('SecretValue identity', () => {
  it('re-masks when identity changes even if masked value/hasValue are identical', async () => {
    const user = userEvent.setup()
    const onReveal = vi.fn(async () => 'revealed-a')
    const { rerender } = render(
      <SecretValue identityKey="a" value="" hasValue secret onReveal={onReveal} />,
    )
    await user.click(screen.getByRole('button', { name: 'Show value' }))
    expect(await screen.findByText('revealed-a')).toBeInTheDocument()
    rerender(<SecretValue identityKey="b" value="" hasValue secret onReveal={onReveal} />)
    expect(screen.queryByText('revealed-a')).not.toBeInTheDocument()
  })

  it('drops a reveal that resolves after the identity changed', async () => {
    const user = userEvent.setup()
    let resolveReveal: (v: string) => void = () => undefined
    const onReveal = vi.fn(
      () =>
        new Promise<string>((resolve) => {
          resolveReveal = resolve
        }),
    )
    const { rerender } = render(
      <SecretValue identityKey="a" value="" hasValue secret onReveal={onReveal} />,
    )
    await user.click(screen.getByRole('button', { name: 'Show value' }))
    rerender(<SecretValue identityKey="b" value="" hasValue secret onReveal={onReveal} />)
    resolveReveal('stale-secret')
    // Let the promise settle.
    await Promise.resolve()
    expect(screen.queryByText('stale-secret')).not.toBeInTheDocument()
  })
})
