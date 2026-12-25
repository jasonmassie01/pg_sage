import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import App from './App'
import { stubFetch } from './test/fetchStub'

const api = '/api/v1/'
const visits = api + 'databases/discovered?view=coverage'
const orders = { id: 1, name: 'orders', status: { trust_level: 'advisory' } }
const refresh = ms => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
const entry = {
  registration_id: '83', name: 'trial-82', dbname: 'trial', status: 'failed', enabled: true,
  tier: 'observe_only', limited: true, urgency: 'review', next_action: 'inspect_sweep',
  reason: 'Check the sweeper and confirm the next visit completes.',
}
const snapshot = { as_of: '2026-12-21T02:00:00Z', members: [entry], partial: true,
  truncated: false, stale_after_seconds: 1800, interval_seconds: 900 }

function calls(path) {
  return fetch.mock.calls.map(([url]) => url).filter(url => url.split('?')[0] === api + path)
}

beforeEach(() => {
  vi.useFakeTimers()
  localStorage.clear()
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  localStorage.clear()
})

async function open({ role = 'admin', rows = [orders], hash = '#/', stored = 'all', mode = 'meta',
  coverage = { json: snapshot }, reply, queue = [] } = {}) {
  localStorage.setItem('pg_sage_db', stored)
  window.history.replaceState(null, '', hash)
  const fleet = { mode, summary: { total_databases: rows?.length || 0 }, databases: rows }
  stubFetch({
    '/api/v1/auth/mode': { json: { mode: 'session' } },
    '/api/v1/auth/me': { json: { role, id: 5 } },
    '/api/v1/databases': reply || { json: fleet },
    [visits]: coverage,
    '/api/v1/trust': { json: {} },
    '/api/v1/onboarding': { json: { databases: [] } },
    '/api/v1/first-look': { json: { databases: [] } },
    '/api/v1/briefings/latest': { status: 404, json: { error: 'No briefing' } },
    '/api/v1/llm/status': { json: { clients: {} } },
    '/api/v1/inbox': { json: {
      items: queue, total: queue.length, errors: [], lower_bound: false, truncated: false,
    } },
    '/api/v1/inbox/count': { json: { total: queue.length } },
    '/api/v1/inbox/seen': { json: { database: 'orders', seen_at: null, scope_id: 'a'.repeat(64) } },
    '/api/v1/outcomes': { json: { rows: [], errors: [], truncated: false } },
    '/api/v1/value': { json: {} },
  })
  render(<App />)
  await refresh(0)
  expect(screen.getByTestId('app-loaded')).toBeVisible()
}

function checkPending() {
  expect(screen.queryByText(/No follow-up due/)).toBeNull()
  expect(screen.queryByTestId('inbox-goal')).toBeNull()
}

it.each([[], null].map(rows => [rows]))('covers an empty runtime inventory %j', async rows => {
  await open({ rows })
  const card = screen.getByTestId('periodic-visits')
  expect(card).toHaveTextContent(/trial-82/)
  expect(card).toHaveTextContent(/failed|missed/i)
  expect(card).toHaveTextContent(/incomplete/i)
  expect(screen.getByTestId('setup-wizard')).toBeVisible()
  expect(calls('databases/discovered')).toEqual([visits])
  for (const path of ['inbox', 'inbox/seen', 'outcomes', 'databases/managed', 'value']) {
    expect(calls(path), path).toEqual([])
  }
  await refresh(60000)
  expect(calls('databases/discovered')).toEqual([visits])
  expect(fetch.mock.calls.filter(([, init]) => init?.method && init.method !== 'GET')).toEqual([])
})

it('keeps singleton work scoped, hides a clean lead and avoids reading other pages', async () => {
  await open({ mode: 'fleet' })
  const card = screen.getByTestId('periodic-visits')
  expect(within(card).getByRole('link', { name: /trial-82/ })).toHaveAttribute('href',
    '#/manage-databases?tab=discovered&registration_id=83')
  expect(card).toHaveTextContent(/fleet/i)
  expect(card).toHaveTextContent(/read.only/i)
  expect(screen.getByTestId('database-picker')).toHaveValue('orders')
  checkPending()
  await refresh(6000)
  expect(calls('inbox')).toEqual([api + 'inbox?attention=true&database=orders'])
  expect(calls('databases/discovered')).toEqual([visits])
  expect(calls('databases/managed')).toEqual([])
  expect(fetch.mock.calls.filter(([, init]) => init?.method && init.method !== 'GET')).toEqual([])
})

it.each([
  { stored: 'orders' }, { stored: 'retired' }, { hash: '#/?database=orders' },
  { hash: '#/?database=retired' }, { hash: '#/?tag=blue' }, { hash: '#/?database=' },
  { hash: '#/?registration_id=18' }, { hash: '#/?database=orders&database=old' },
  { role: 'viewer' }, { role: 'operator' }, { role: 'operator', rows: [] },
  { mode: 'standalone' }, { mode: '' }, { rows: [orders, { id: 2, name: 'billing' }] },
  { reply: { status: 503, json: { error: 'Unavailable' } } },
  { reply: { json: { mode: 'meta', summary: { total_databases: 1 }, databases: [] } } },
])('does not request broad metadata for %j', async options => {
  await open(options)
  await refresh(500)
  expect(calls('databases/discovered')).toEqual([])
  expect(screen.queryByText(/trial-82/)).toBeNull()
})

it('does not block runtime recovery or claim a clean visit while reading coverage', async () => {
  const pending = Promise.withResolvers()
  await open({ coverage: () => pending.promise })
  await refresh(2000)
  checkPending()
  expect(screen.getByTestId('periodic-visits')).toHaveTextContent(/checking periodic/i)
  expect(calls('outcomes')).toHaveLength(1)
  pending.resolve({ json: snapshot })
  await refresh(0)
  expect(screen.getByTestId('periodic-visits')).toHaveTextContent('trial-82')
  checkPending()
})

it('preserves active runtime warnings even if a visit is also due', async () => {
  const queue = [{ id: '4', kind: 'change_approval', title: 'Rebuild the index', database: 'orders',
    source: 'sage.action_queue', risk: 'high', actionable: false }]
  await open({ queue })
  expect(screen.getByTestId('periodic-visits')).toHaveTextContent('trial-82')
  expect(screen.getByTestId('inbox-lead')).toHaveTextContent('orders')
  expect(screen.getByTestId('inbox-page')).toHaveTextContent('Rebuild the index')
})

it('drops a slow fleet response after manually choosing the same runtime', async () => {
  const pending = Promise.withResolvers()
  await open({ coverage: () => pending.promise })
  const req = fetch.mock.calls.find(([url]) => url === visits)
  expect(req?.[1]?.signal.aborted).toBe(false)
  act(() => {
    window.history.replaceState(null, '', '#/?database=orders')
    window.dispatchEvent(new HashChangeEvent('hashchange'))
  })
  pending.resolve({ json: snapshot })
  await refresh(0)
  expect(req[1].signal.aborted).toBe(true)
  expect(screen.queryByTestId('periodic-visits')).toBeNull()
  expect(screen.queryByText(/trial-82/)).toBeNull()
  expect(screen.getByTestId('inbox-goal')).toBeVisible()
})

it('keeps setup and a clean singleton when the metadata list is truly empty', async () => {
  await open({ coverage: { json: { ...snapshot, members: [], partial: false } } })
  expect(calls('databases/discovered')).toEqual([visits])
  expect(screen.queryByTestId('periodic-visits')).toBeNull()
  expect(screen.getByTestId('inbox-goal')).toBeVisible()
})

it('discards stale links on refresh failure and retries coverage alone', async () => {
  const problem = { status: 503, json: { error: 'private-error-content' } }
  await open({ coverage: [{ json: snapshot }, problem, { json: snapshot }] })
  expect(screen.getByTestId('periodic-visits')).toHaveTextContent('trial-82')
  await refresh(900000)
  const card = screen.getByTestId('periodic-visits')
  expect(card).toHaveTextContent(/unavailable/i)
  expect(card).not.toHaveTextContent(/trial-82|private-error-content/)
  checkPending()
  const count = fetch.mock.calls.length
  fireEvent.click(within(card).getByRole('button', { name: /retry/i }))
  await refresh(0)
  expect(fetch.mock.calls.slice(count).map(([url]) => url)).toEqual([visits])
  expect(screen.getByTestId('periodic-visits')).toHaveTextContent('trial-82')
})

it('distinguishes continuous monitoring from the first periodic visit', async () => {
  await open({ rows: [], coverage: { json: { ...snapshot, members: [], partial: false } } })
  const empty = screen.getByTestId('scope-empty')
  expect(empty).toHaveTextContent(/continuous monitoring/i)
  expect(within(empty).getByRole('link')).toHaveAttribute('href', '#/manage-databases')
  expect(screen.getByTestId('monitoring-context')).toHaveTextContent(/periodic|read.only/i)
  expect(screen.queryByText(/No databases yet/)).toBeNull()
  expect(screen.getByTestId('setup-wizard')).toBeVisible()
  expect(screen.queryByTestId('periodic-visits')).toBeNull()
})
