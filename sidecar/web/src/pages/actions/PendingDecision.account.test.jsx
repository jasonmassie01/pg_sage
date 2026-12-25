import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { Actions } from '../Actions'

// Keep real API state, cancellation, polling and scope keys. Trigger the
// registered live refresh callbacks directly to avoid wall-clock waits.
const h = vi.hoisted(() => ({
  subscribe: vi.fn(), count: vi.fn(), success: vi.fn(), error: vi.fn(),
}))
vi.mock('../../context/TimeRangeContext', () => ({
  useTimeRange: () => ({ from: null, to: null }),
}))
vi.mock('../../hooks/useLiveEvents', () => ({ useLiveRefetch: h.subscribe }))
vi.mock('../../components/Layout', () => ({ usePendingActionsRefetch: () => h.count }))
vi.mock('../../components/Toast', () => ({ useToast: () => h }))

const row = {
  id: 97, database_name: 'analytics', status: 'pending', action_type: 'analyze_table',
  proposed_sql: 'ANALYZE events', action_risk: 'moderate', eligible: true,
}
const card = {
  queue_id: 97, database: 'analytics', status: 'pending', action_type: 'analyze_table',
  title: 'Refresh event statistics', sql: row.proposed_sql, risk: { tier: 'moderate' },
  card_hash: 'e'.repeat(64), targets: ['events'],
}
const page = (id = 9, role = 'operator') => <Actions database="analytics" user={{ id, role }} />
const answer = data => new Response(JSON.stringify(data))
const receipt = () => answer({ ok: true, status: 'approved', executed: true })
const lateDetail = () => answer({ eligible: true, card })
const link = id => '#/changes?tab=pending&database=analytics&queue=' + id
const path = '/api/v1/approvals/97?database=analytics'
const reads = () => fetch.mock.calls.filter(([url]) => url === path)
const posts = () => fetch.mock.calls.filter(([, init]) => init.method === 'POST')

function server(state) {
  vi.stubGlobal('fetch', vi.fn(async (url, init) => {
    if (init.method === 'POST') return receipt()
    if (url === path) return state.delayed?.promise || lateDetail()
    if (url.startsWith('/api/v1/approvals')) return answer({ cards: state.cards || [] })
    if (url.startsWith('/api/v1/actions/pending')) return answer({ pending: [state.row || row] })
    return answer({ actions: [], cases: [], items: [], recommendations: [], total: 0 })
  }))
}

beforeEach(() => {
  vi.clearAllMocks()
  window.history.replaceState(null, '', '/' + link(97))
})
afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

it.each([
  ['a different operator', [31, 'operator']], ['an admin', [9, 'admin']],
  ['a viewer', [9, 'viewer']], ['a different request', null],
])('does not attach a delayed review to %s', async (_, account) => {
  const delayed = Promise.withResolvers()
  server({ delayed })
  const ui = render(page())
  fireEvent.click(await screen.findByTestId('approve-button'))
  await screen.findByText(/Checking the current request/)
  expect(reads()).toHaveLength(1)
  const signal = reads()[0][1].signal
  expect(signal.aborted).toBe(false)
  if (account) ui.rerender(page(...account))
  else {
    window.history.replaceState(null, '', '/' + link(100))
    fireEvent(window, new HashChangeEvent('hashchange'))
  }
  await waitFor(() => expect(signal.aborted).toBe(true))
  await act(async () => delayed.resolve(lateDetail()))
  if (account?.[1] === 'viewer') {
    expect(screen.queryByTestId('actions-tab-pending')).toBeNull()
    expect(screen.queryByTestId('approve-button')).toBeNull()
  }
  if (!account) expect(screen.getByTestId('approval-queue-missing')).toHaveTextContent('#100')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(screen.queryByText(card.title)).toBeNull()
  expect(posts()).toHaveLength(0)
  expect(h.success).not.toHaveBeenCalled()
})

it.each([
  ['policy hold', { eligible: false, defer_reason: 'policy has changed' }, {}],
  ['new SQL', { proposed_sql: 'ANALYZE archived_events' }, {}],
  ['new hash', {}, { card_hash: 'c'.repeat(64) }],
])('drops consent when live data shows a %s after the card view', async (_, change, revision) => {
  const state = { cards: [card], row }
  server(state)
  render(page())
  fireEvent.click(await screen.findByTestId('pending-view-table'))
  fireEvent.click(screen.getByTestId('approve-button'))
  const final = await screen.findByTestId('pending-review-confirm')
  expect(final).toBeEnabled()
  expect(reads()).toHaveLength(1)
  state.row = { ...row, ...change }
  state.cards = [{ ...card, ...revision }]
  const refresh = new Set(h.subscribe.mock.calls
    .filter(([names]) => names.includes('actions')).map(([, callback]) => callback))
  await act(async () => Promise.all([...refresh].map(callback => callback?.())))
  expect(screen.queryByRole('dialog')).toBeNull()
  fireEvent.click(final)
  expect(posts()).toHaveLength(0)
  expect(h.count).not.toHaveBeenCalled()
})
