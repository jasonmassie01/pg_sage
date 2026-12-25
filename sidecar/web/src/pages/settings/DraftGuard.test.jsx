import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { DraftGuard } from './DraftGuard'
import { withNavigation } from '../../lib/navigation'

afterEach(() => vi.restoreAllMocks())

it('warns on reload and only discards a draft after explicit consent', async () => {
  const next = vi.fn()
  const discard = vi.fn()
  render(<DraftGuard count={2} onDiscard={discard} />)
  const close = new Event('beforeunload', { cancelable: true })
  expect(window.dispatchEvent(close)).toBe(false)
  fireEvent(window, new CustomEvent('unrelated'))
  const go = () => withNavigation(next)
  const button = document.createElement('button')
  button.onclick = go
  fireEvent.click(button)
  expect(await screen.findByRole('dialog')).toHaveTextContent('2 unsaved changes')
  fireEvent.click(screen.getByText('Stay here'))
  expect(next).not.toHaveBeenCalled()
  expect(discard).not.toHaveBeenCalled()
  fireEvent.click(button)
  fireEvent.click(await screen.findByText('Drop them'))
  await waitFor(() => expect(next).toHaveBeenCalledTimes(1))
  expect(discard).toHaveBeenCalledTimes(1)
})

it('lets clean navigation through and drops the guard on unmount', () => {
  const next = vi.fn()
  const { unmount } = render(<DraftGuard count={0} onDiscard={vi.fn()} />)
  withNavigation(next)
  unmount()
  withNavigation(next)
  expect(next).toHaveBeenCalledTimes(2)
})
