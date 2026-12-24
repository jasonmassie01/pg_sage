import { act, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import App from './App'
import { settleView } from './test/settleView'
import { stubFetch } from './test/fetchStub'

// Keep the shell, real Inbox components and polling hooks. Delay only inventory,
// so a duplicate initial request is visible even if the browser later aborts it.
const advance = ms => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
const singleton = {
  json: { summary: { total_databases: 1 }, databases: [
    { id: 1, name: 'orders', status: { trust_level: 'advisory' } },
  ] },
}

function scopes(endpoint) {
  return fetch.mock.calls.map(([url]) => new URL(url, window.location.href))
    .filter(url => url.pathname === '/api/v1/' + endpoint)
    .map(url => url.searchParams.get('database') || 'all')
}

beforeEach(() => {
  vi.useFakeTimers()
  localStorage.clear()
  window.history.replaceState(null, '', '#/')
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  localStorage.clear()
})

async function startInbox() {
  const inventory = Promise.withResolvers()
  stubFetch({
    '/api/v1/auth/mode': { json: { mode: 'session' } },
    '/api/v1/auth/me': { json: { role: 'viewer', id: 5 } },
    '/api/v1/databases': () => inventory.promise,
    '/api/v1/trust': { json: {} },
    '/api/v1/onboarding': { json: { databases: [] } },
    '/api/v1/first-look': { json: { databases: [] } },
    '/api/v1/briefings/latest': { status: 404, json: { error: 'No briefing' } },
    '/api/v1/llm/status': { json: { clients: {} } },
    '/api/v1/inbox': { json: {
      items: [], total: 0, errors: [], lower_bound: false, truncated: false,
    } },
    '/api/v1/inbox/seen': { json: { seen_at: null } },
    '/api/v1/outcomes': { json: { rows: [], errors: [], truncated: false } },
    '/api/v1/value': { json: {} },
  })
  render(<App />)
  await advance(0)
  expect(screen.getByTestId('app-loaded')).toBeVisible()
  expect(scopes('databases')).toEqual(['all'])
  return inventory
}

it.each(['all', 'removed'])(
  'waits for the singleton inventory before issuing reads for stored scope %s',
  async stored => {
    localStorage.setItem('pg_sage_db', stored)
    const inventory = await startInbox()
    await advance(250)
    for (const endpoint of ['onboarding', 'first-look', 'briefings/latest', 'inbox', 'inbox/seen',
      'outcomes', 'value']) {
      expect(scopes(endpoint), endpoint).toEqual([])
    }
    inventory.resolve(singleton)
    await advance(0)
    expect(screen.getByTestId('inbox-goal')).toBeVisible()
    expect(screen.getByTestId('database-picker')).toHaveValue('orders')
    for (const endpoint of ['first-look', 'briefings/latest', 'inbox', 'outcomes', 'value']) {
      expect(scopes(endpoint), endpoint).toEqual(['orders'])
    }
    expect(new Set(scopes('onboarding'))).toEqual(new Set(['orders']))
    expect(scopes('inbox/seen')).toHaveLength(1)
    await advance(1000)
    expect(scopes('inbox')).toEqual(['orders'])
  },
)

it('renders the Inbox immediately on inventory error without hiding the outage', async () => {
  const inventory = await startInbox()
  inventory.resolve({ status: 503, json: { error: 'Inventory unavailable' } })
  await advance(0)
  expect(screen.queryByTestId('inbox-goal')).toBeNull()
  expect(screen.getByTestId('inbox-lead')).toHaveTextContent(/inventory/i)
  expect(scopes('inbox')).toEqual(['all'])
  expect(screen.getByText(/Monitoring status is incomplete/)).toBeVisible()
})

it('unblocks at one second and follows a later inventory response', async () => {
  const inventory = await startInbox()
  await advance(999)
  expect(scopes('inbox')).toEqual([])
  await advance(1)
  expect(screen.queryByTestId('inbox-goal')).toBeNull()
  expect(screen.getByTestId('inbox-lead')).toHaveTextContent(/inventory/i)
  expect(scopes('inbox')).toEqual(['all'])
  inventory.resolve(singleton)
  await advance(0)
  expect(screen.getByTestId('database-picker')).toHaveValue('orders')
  expect(scopes('inbox')).toEqual(['all', 'orders'])
  expect(screen.getByTestId('inbox-goal')).toBeVisible()
})

it('keeps setup as the only home content when the inventory is empty', async () => {
  const inventory = await startInbox()
  inventory.resolve({ json: { summary: { total_databases: 0 }, databases: [] } })
  await advance(0)
  expect(screen.getByTestId('setup-wait-admin')).toBeVisible()
  expect(screen.queryByTestId('inbox-page')).toBeNull()
  expect(scopes('inbox')).toEqual([])
  expect(scopes('inbox/seen')).toEqual([])
})

it('discards the startup wait when the user leaves before inventory resolves', async () => {
  const inventory = await startInbox()
  act(() => {
    window.history.replaceState(null, '', '#/review?db=orders&run=0')
    window.dispatchEvent(new HashChangeEvent('hashchange'))
  })
  await settleView()
  await advance(1100)
  inventory.resolve(singleton)
  await advance(0)
  expect(screen.getByText(/Invalid investigation link/)).toBeVisible()
  expect(scopes('inbox')).toEqual([])
  expect(scopes('value')).toEqual([])
})
