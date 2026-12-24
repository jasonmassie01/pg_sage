import { render, screen, fireEvent } from '@testing-library/react'
import { vi, it, expect, afterEach } from 'vitest'
import { AIConnection } from './AIConnection'

afterEach(() => vi.unstubAllGlobals())
it('does not fetch providers or history for a read-only user', async () => {
  const fetch = vi.fn(async () => Response.json({ state: 'connected', can_edit: true }))
  vi.stubGlobal('fetch', fetch)
  render(<AIConnection canEdit={false} />)
  expect(await screen.findByText('Connected')).toBeInTheDocument()
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(fetch).toHaveBeenCalledWith('/api/v1/ai/status',
    expect.objectContaining({ cache: 'no-store' }))
  expect(screen.queryByText('View recent AI requests')).toBeNull()
})

it('requires an explicit save and discards a refused key', async () => {
  const fetch = vi.fn(async url => {
    if (url.endsWith('/status')) return { ok: true, json: async () => ({
      state: 'not_connected', can_edit: true, generation: 2, daily_tokens: 500000 }) }
    if (url.endsWith('/providers')) return { ok: true, json: async () => ({
      providers: [{ id: 'other', name: 'Other', endpoint_editable: true, key: 'needed' }] }) }
    return { ok: false, json: async () => ({ error: 'Key refused.', code: 'key_refused' }) }
  })
  vi.stubGlobal('fetch', fetch)
  render(<AIConnection canEdit />)
  const set = (key, value) => fireEvent.change(screen.getByLabelText(key), { target: { value } })
  await screen.findByLabelText('AI service')
  set('Service address', 'https://provider.example/v1')
  set('API key', 'local-test')
  set('Model name', 'example')
  expect(fetch).toHaveBeenCalledTimes(2)
  fireEvent.click(screen.getByRole('button', { name: 'Test and connect' }))
  expect(await screen.findByText('Key refused.')).toBeTruthy()
  expect(screen.getByLabelText('API key').value).toBe('')
  expect(JSON.parse(fetch.mock.calls[2][1].body).expected_generation).toBe(2)
})
