import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { answerConfirm } from '../../test/confirmDialog'
import { ToastProvider } from '../../components/Toast'
import { LifecycleBanner } from './SettingsSections'
import { useRestartNow } from './useRestartNow'

function Waiting() {
  const restart = useRestartNow({ status: 'waiting', instance: 7, revision: 47,
    for: ['Add an index on orders'] })
  return <LifecycleBanner supported restart={restart} />
}

afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

it.each([
  ['replacement process', { ok: true, json: async () => ({ status: 'idle', instance: 8 }) }],
  ['expired session', { ok: false, status: 401, json: async () => ({}) }],
])('reconnects if polling misses the short restart window, %s', async (_, response) => {
  vi.useFakeTimers()
  const send = vi.fn().mockResolvedValue(response)
  vi.stubGlobal('fetch', send)
  render(<ToastProvider><Waiting /></ToastProvider>)
  await act(async () => { await vi.advanceTimersByTimeAsync(2000) })
  expect(send).toHaveBeenCalledWith('/api/v1/restart', expect.objectContaining({ method: 'GET' }))
  expect(screen.queryByText(/index on orders/)).toBeNull()
  expect(screen.getByRole('button', { name: 'Restarting…' })).toBeDisabled()
})

it('recognizes cancellation by another admin without a reload', async () => {
  vi.useFakeTimers()
  const send = vi.fn().mockResolvedValue({
    ok: true, json: async () => ({ status: 'idle', instance: 7 }),
  })
  vi.stubGlobal('fetch', send)
  render(<ToastProvider><Waiting /></ToastProvider>)
  await act(async () => { await vi.advanceTimersByTimeAsync(8000) })
  expect(send).toHaveBeenCalledTimes(1)
  expect(screen.getByTestId('settings-restart-btn')).toBeEnabled()
})

it('shows the current wait and cancels without scheduling a restart', async () => {
  const send = vi.fn().mockResolvedValue({ ok: true, json: async () => ({ status: 'idle' }) })
  vi.stubGlobal('fetch', send)
  render(<ToastProvider><Waiting /></ToastProvider>)
  expect(screen.getByText(/index on orders/)).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Cancel restart' }))
  await waitFor(() => expect(screen.queryByText(/index on orders/)).toBeNull())
  expect(send).toHaveBeenCalledWith('/api/v1/restart', expect.objectContaining({ method: 'DELETE' }))
  expect(send).toHaveBeenCalledTimes(1)
})

it('names interrupted work and binds the override to its current revision', async () => {
  const send = vi.fn().mockResolvedValue({ ok: false, status: 409,
    json: async () => ({ error: 'Work changed.' }) })
  vi.stubGlobal('fetch', send)
  render(<ToastProvider><Waiting /></ToastProvider>)
  fireEvent.click(screen.getByRole('button', { name: 'Restart now' }))
  expect(screen.getByRole('dialog')).toHaveTextContent('Add an index on orders')
  expect(send).not.toHaveBeenCalled()
  await answerConfirm()
  expect(await screen.findByText('Work changed.')).toBeInTheDocument()
  const [, request] = send.mock.calls[0]
  expect(JSON.parse(request.body)).toEqual({ when: 'now', revision: 47 })
  expect(screen.getByRole('button', { name: 'Cancel restart' })).toBeEnabled()
})
