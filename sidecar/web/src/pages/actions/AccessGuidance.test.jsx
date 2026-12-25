import { render, screen, fireEvent } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { AccessGuidance } from './AccessGuidance'

it('shows reversible read-only instructions for the acting role', () => {
  const onCheck = vi.fn()
  const info = { reason: 'Access is missing', fix: 'Ask the owner', script: 'GRANT MAINTAIN',
    take_back: 'REVOKE MAINTAIN' }
  render(<AccessGuidance report={info} onCheck={onCheck} />)
  expect(screen.getByText('Ask the owner')).toBeTruthy()
  expect(screen.getByText('GRANT MAINTAIN')).toBeTruthy()
  expect(screen.getByText('REVOKE MAINTAIN')).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: /check access again/i }))
  expect(onCheck).toHaveBeenCalledOnce()
})

it('never offers a grant or undo when access is uncertain', () => {
  const { container, rerender } = render(<AccessGuidance />)
  expect(container.textContent).toBe('')
  rerender(<AccessGuidance report={{ reason: 'Could not check access.' }} />)
  expect(container.textContent).toContain('Could not check access.')
  expect(container.querySelector('pre')).toBeNull()
})
