import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { RulesTab } from './RulesTab'

const channel = { id: 8, type: 'email', name: 'Primary mail', enabled: true }
const rule = {
  id: 20, event: 'finding_opened', min_severity: 'critical', channel_id: 8, enabled: true,
}

afterEach(() => vi.unstubAllGlobals())

function setup(remove) {
  let active = true
  const mock = vi.fn(async (url, init) => {
    if (init?.method === 'DELETE') {
      const result = remove()
      active = !result.ok
      return result
    }
    return Response.json(url.endsWith('/channels')
      ? { channels: [channel] } : { rules: active ? [rule] : [] })
  })
  vi.stubGlobal('fetch', mock)
  render(<RulesTab />)
  return () => mock.mock.calls.filter(([, init]) => init?.method === 'DELETE')
}

it('shows no empty claims during a failed load and offers another read', async () => {
  vi.stubGlobal('fetch', vi.fn(async () => new Response('', { status: 503 })))
  render(<RulesTab />)
  expect(screen.queryByText('No rules configured.')).toBeNull()
  await screen.findByRole('button', { name: /retry/i })
  expect(screen.queryByText('No rules configured.')).toBeNull()
})

it('asks about the named destination and sends one bodyless JSON write', async () => {
  const deleted = setup(() => new Response(null, { status: 204 }))
  fireEvent.click(await screen.findByTestId('rule-delete-button'))
  expect((await screen.findByRole('dialog')).textContent).toContain('Primary mail')
  expect(deleted()).toHaveLength(0)
  fireEvent.click(screen.getByTestId('confirm-dialog-cancel'))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  fireEvent.click(screen.getByTestId('rule-delete-button'))
  fireEvent.click(await screen.findByTestId('confirm-dialog-confirm'))
  expect(await screen.findByText('Rule deleted.')).toBeVisible()
  await waitFor(() => expect(screen.queryByTestId('rule-row')).toBeNull())
  expect(deleted()).toHaveLength(1)
  const [url, init] = deleted()[0]
  expect(url).toBe('/api/v1/notifications/rules/20')
  expect(init.headers['Content-Type']).toBe('application/json')
})

it('keeps the row on a refusal', async () => {
  setup(() => Response.json({ error: 'Rule changed' }, { status: 409 }))
  fireEvent.click(await screen.findByTestId('rule-delete-button'))
  fireEvent.click(await screen.findByTestId('confirm-dialog-confirm'))
  await screen.findByText(/Rule changed/)
  expect(screen.getByTestId('rule-row')).toHaveTextContent('Primary mail')
  expect(screen.queryByText('Rule deleted.')).toBeNull()
})
