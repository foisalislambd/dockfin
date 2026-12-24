import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { PreviewNetworkToggle } from './PreviewNetworkToggle'

describe('PreviewNetworkToggle', () => {
  it('defaults off with isolation warning and reports changes', async () => {
    const onChange = vi.fn()
    render(<PreviewNetworkToggle checked={false} onChange={onChange} />)
    const box = screen.getByRole('checkbox', { name: /Preview can access production network/ })
    expect(box).not.toBeChecked()
    expect(screen.getByText(/own isolated network/)).toBeInTheDocument()
    expect(screen.getByText(/Public \(fork\) previews never/)).toBeInTheDocument()
    await userEvent.click(box)
    expect(onChange).toHaveBeenCalledWith(true)
  })
})
