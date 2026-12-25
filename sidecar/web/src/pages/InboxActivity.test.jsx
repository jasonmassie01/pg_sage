import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { InboxPage } from './InboxPage'

const tests = vi.hoisted(() => ({ read: vi.fn() }))
vi.mock('../hooks/useAPI', () => ({ useAPI: tests.read }))
vi.mock('../components/Toast', () => ({ useToast: () => ({ success: vi.fn() }) }))

const user = { id: 8, role: 'operator' }
const scope = '9'.repeat(64)
const from = '2026-12-20T08:00:00.000000560Z'
const through = '2026-12-20T11:59:55.123456789Z'
const issued = '2026-12-20T07:40:00Z'
const verdict = '2026-12-20T10:00:00Z'
const seen = '/api/v1/inbox/seen'
const id = '9007199254740993'
const key = 'orders & lines'
const tick = async ms => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
const lead = () => screen.getByTestId('inbox-lead')
const page = (db = 'all', props = {}) =>
  <InboxPage database={db} user={user} {...props} />
const q = data => ({ data, error: null, loading: false, stale: false,
  updatedAt: Date.now(), refetch: vi.fn() })
const bad = {
  database: key, action_id: Number(id), action_id_text: id, action_type: 'create_index',
  executed_at: issued, decided_at: verdict, activity_at: verdict, activity_kind: 'verdict',
  what: 'Index checkout', verdict: 'regressed', rollback_state: 'rollback_failed',
  outstanding: true, rollback_candidate: false, reason: 'Rollback failed',
  measured: { metric: 'blocks_per_call', change_pct: 50 },
}
const attention = {
  kind: 'advice', id: '9', database: key, risk: 'high', actionable: false,
  title: 'Check uncertain execution', why: 'Verify the affected index.',
  created_at: issued, href: '#/actions?tab=executed&database=orders%20%26%20lines',
  attention: { category: 'execution_uncertain', owner: 'operator', task: 'recover',
    change: 'unknown', attempt_id: '98231111' },
}
let inbox, query, posts, receipt
beforeEach(() => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-12-20T12:00:00Z'))
  inbox = q({ items: [], total: 0, lower_bound: false, errors: [], truncated: false })
  query = q({ rows: [], outstanding: [], truncated: false, outstanding_truncated: false,
    errors: [], coverage: { requested: 2, read: 2, from, through, missed: false }, partial: false })
  tests.read.mockReset().mockImplementation(url => {
    if (url?.startsWith('/api/v1/inbox')) return inbox
    if (url?.startsWith('/api/v1/outcomes')) return query
    return q(null)
  })
  receipt = { seen_at: from }
  posts = []
  vi.stubGlobal('fetch', vi.fn(async (url, init = {}) => {
    if (!url.startsWith(seen)) throw new Error('unexpected request ' + url)
    if (init.method === 'POST') posts.push([url, JSON.parse(init.body)])
    return new Response(JSON.stringify(receipt), { status: 200 })
  }))
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('puts a late regression before a newer success, including for a viewer', async () => {
  query.data.rows = [{ ...bad, database: 'north', verdict: 'improved', outstanding: false,
    rollback_state: 'available', reason: '', measured: { metric: 'blocks_per_call',
      change_pct: -9 }, activity_at: through, decided_at: through }, bad]
  query.data.outstanding = [bad]
  render(page('all', { user: { role: 'viewer', id: 1 } }))
  await tick(0)
  expect(lead()).toHaveTextContent(key)
  expect(lead()).toHaveTextContent(/operator/i)
  expect(lead()).toHaveTextContent(/regress/i)
  expect(lead()).toHaveTextContent(/rollback failed/i)
  expect(lead()).toHaveTextContent(/\+50%/)
  expect(lead()).toHaveTextContent(id)
  expect(lead()).not.toHaveTextContent('north')
  expect(screen.queryByText(/nothing needs you|all verified/i)).toBeNull()
  expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull()
  expect(screen.getAllByTestId(/^inbox-change-/)).toHaveLength(2)
  expect(tests.read.mock.calls.some(([u]) => u === '/api/v1/inbox?attention=true')).toBe(true)
  expect(tests.read.mock.calls.some(([u]) =>
    u === '/api/v1/outcomes?view=activity&after=' + encodeURIComponent(from))).toBe(true)
})

it('keeps an older unresolved issue visible across visits until confirmed recovery', async () => {
  query.data.outstanding = [bad]
  const view = render(page())
  await tick(0)
  expect(lead()).toHaveTextContent(/regress/i)
  expect(lead()).toHaveTextContent(key)
  query.data.outstanding = []
  query.data.rows = [{ ...bad, outstanding: false, rollback_state: 'rolled_back',
    reason: '', activity_at: through, recovered_at: through, activity_kind: 'recovery' }]
  view.rerender(page())
  expect(lead()).toHaveTextContent(/reversed/i)
  expect(lead()).toHaveTextContent(/verify/i)
  expect(lead()).toHaveTextContent(/regress/i)
  expect(lead()).not.toHaveTextContent(/rollback failed/i)
})

it.each([
  ['ledger error', () => { query = q(null); query.error = 'ledger offline' }],
  ['refresh error', () => { query.stale = true; query.error = 'lost connection' }],
  ['slow verdict', () => { query.loading = true }],
  ['absent', () => { query.data = null }],
  ['no requests list', () => { inbox.data.items = null }],
  ['wrong count', () => { inbox.data.total = 1 }],
  ['truncated inbox', () => { inbox.data.truncated = true }],
  ['failed source', () => { inbox.data.lower_bound = true }],
  ['incomplete receipt', () => { receipt = {} }],
  ['stale queue', () => { inbox.stale = true; inbox.error = 'try again' }],
  ['bad clock', () => { receipt.seen_at = 'late' }],
  ['bad calendar', () => { receipt.seen_at = '2026-02-30T00:00:00Z' }],
  ['partial', () => { query.data.partial = true }],
  ['no members', () => { query.data.coverage.read = query.data.coverage.requested = 0 }],
  ['one missing', () => { query.data.coverage.read = 1 }],
  ['uncertain horizon', () => { query.data.coverage.missed = true }],
  ['bad through', () => { query.data.coverage.through = 'never' }],
  ['bad window', () => { query.data.coverage.from = through }],
  ['truncated', () => { query.data.truncated = true }],
  ['truncated harm', () => { query.data.outstanding_truncated = true }],
  ['bad row', () => { query.data.rows = [null] }],
  ['missing exact id', () => { query.data.rows = [{ ...bad, action_id_text: undefined }] }],
  ['missing harm', () => { delete query.data.outstanding }],
  ['bad error list', () => { query.data.errors = 'offline' }],
])('withholds the all-clear and the receipt for %s', async (_, setup) => {
  setup()
  render(page())
  await tick(0)
  expect(tests.read.mock.calls.some(([url]) => url?.startsWith('/api/v1/outcomes'))).toBe(true)
  await tick(7000)
  expect(posts).toEqual([])
  expect(screen.queryByTestId('inbox-goal')).toBeNull()
  expect(screen.queryByText(/nothing needs you|all verified/i)).toBeNull()
  expect(screen.getByTestId('inbox-page')).toBeVisible()
})


it('waits five contiguous visible seconds after both reads finish', async () => {
  query.loading = true
  const view = render(page())
  await tick(15000)
  expect(posts).toEqual([])
  query.loading = false
  view.rerender(page())
  await tick(4000)
  const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
  fireEvent(document, new Event('visibilitychange'))
  await tick(9000)
  visibility.mockReturnValue('visible')
  fireEvent(document, new Event('visibilitychange'))
  await tick(4999)
  expect(posts).toEqual([])
  await tick(1)
  expect(posts).toEqual([[seen, { seen_at: through }]])
})

it.each([null, 'other', 'invalid'])('does not advance a scoped visit without binding %s',
  async marker => {
    if (marker) receipt = { ...receipt, database: marker === 'other' ? 'west' : key,
      scope_id: marker === 'other' ? scope : marker }
    render(page(key))
    await tick(0)
    await tick(6000)
    expect(posts).toEqual([])
  })

it('marks the exact database only, never a global receipt', async () => {
  receipt = { ...receipt, database: key, scope_id: scope }
  Object.assign(query.data.coverage, { read: 1, requested: 1 })
  render(page(key))
  await tick(0)
  expect(tests.read.mock.calls.some(([url]) =>
    url?.endsWith('&database=' + encodeURIComponent(key)) && url.includes('activity'))).toBe(true)
  await tick(6000)
  const path = seen + '?database=' + encodeURIComponent(key)
  expect(fetch.mock.calls[0][0]).toBe(path)
  expect(posts).toEqual([[path, { seen_at: through, scope_id: scope }]])
})

it('keeps scope changes and delayed responses out of an unrelated visit', async () => {
  const later = Promise.withResolvers()
  fetch.mockImplementationOnce(() => later.promise)
  const view = render(page('other'))
  await tick(6000)
  expect(posts).toEqual([])
  view.rerender(page('all'))
  await tick(0)
  expect(screen.getByTestId('inbox-goal')).toBeVisible()
  await tick(1000)
  later.resolve(new Response(JSON.stringify({ database: 'other', scope_id: scope,
    seen_at: '2026-12-20T09:00:00Z' })))
  await tick(4100)
  expect(posts).toEqual([[seen, { seen_at: through }]])
  expect(JSON.stringify(tests.read.mock.calls)).not.toContain('09%3A00')
})

it('ignores claims about another member in a scoped response', async () => {
  receipt = { ...receipt, database: key, scope_id: scope }
  Object.assign(query.data.coverage, { read: 1, requested: 1 })
  query.data.rows = [{ ...bad, database: 'OTHER' }]
  inbox.data.items = [{ ...attention, database: 'OTHER', title: 'WRONG' }]
  inbox.data.total = 1
  render(page(key))
  await tick(0)
  expect(tests.read.mock.calls.some(([url]) =>
    url?.endsWith('&database=' + encodeURIComponent(key)) && url.includes('activity'))).toBe(true)
  await tick(6000)
  expect(posts).toEqual([])
  expect(screen.queryByTestId('inbox-goal')).toBeNull()
  expect(screen.getByTestId('inbox-page')).not.toHaveTextContent(/WRONG|OTHER/)
})

it('pins unrecorded effects and never turns them into an approval', async () => {
  Object.assign(inbox.data, { items: [attention], total: 1 })
  render(page())
  await tick(0)
  expect(lead()).toHaveTextContent('98231111')
  expect(lead()).toHaveTextContent(/unknown/i)
  expect(lead()).toHaveTextContent(/operator/i)
  expect(lead()).toHaveTextContent(/do not retry/i)
  const row = screen.getByTestId('inbox-item-advice-9')
  expect(row).not.toHaveTextContent(/decides|approval/i)
  expect(within(row).queryByRole('button', { name: /approve|undo/i })).toBeNull()
  expect(posts).toEqual([])
})

it('separates a paused review from the person allowed to resume it', async () => {
  Object.assign(inbox.data, { items: [{ ...attention, title: 'Review paused',
    attention: { category: 'review_paused', owner: 'admin', change: 'held',
      run_id: id, task: 'review' },
    href: '#/review?db=orders%20%26%20lines&run=' + id }], total: 1 })
  render(page('all', { user: { role: 'viewer', id: 33 } }))
  await tick(0)
  expect(lead()).toHaveTextContent(/administrator/i)
  expect(lead()).toHaveTextContent(/review paused/i)
  expect(lead()).toHaveTextContent(id)
  expect(lead()).toHaveTextContent(/no database change/i)
  expect(screen.queryByRole('button', { name: /resume|approve/i })).toBeNull()
})

it('keeps a failed reversal distinct from pending plan approval', async () => {
  const issue = { ...attention, attention: null, kind: 'plan_approval', id: '987',
    title: 'Failed reversal', recovery: { state: 'failed', verdict: 'regressed', step: 1,
      action_id: '51' } }
  Object.assign(inbox.data, { items: [issue], total: 1 })
  render(page())
  await tick(0)
  expect(lead()).toHaveTextContent(/recovery|recover/i)
  expect(lead()).toHaveTextContent(/failed/i)
  expect(lead()).not.toHaveTextContent(/pending approval/i)
  expect(screen.getByTestId('inbox-item-plan_approval-987')).not.toHaveTextContent('Plan approval')
  expect(posts).toEqual([])
})

it('never hides earlier harm behind a newer success with a matching local ID', async () => {
  const older = { database: 'accounts', action_id: 3, action_type: 'create_index',
    what: 'Add an index', executed_at: issued, verdict: 'regressed', rollback_state: 'available',
    measured: { metric: 'blocks_per_call', change_pct: 29 } }
  query.data = { rows: [{ ...older, database: 'accounts-shadow', executed_at: verdict,
    verdict: 'improved', measured: { metric: 'blocks_per_call', change_pct: -27 } }, older],
    errors: [], truncated: false }
  render(page())
  await tick(0)
  expect(lead()).toHaveTextContent('accounts')
  expect(lead()).not.toHaveTextContent('accounts-shadow')
  expect(lead()).toHaveTextContent('+29%')
  expect(screen.getByTestId('inbox-summary')).toHaveTextContent(/1 earlier change/i)
  expect(screen.getByTestId('inbox-summary')).toHaveTextContent(/1 change since/i)
  expect(screen.queryByText(/nothing needs you|all verified/i)).toBeNull()
  expect(screen.getAllByTestId(/^inbox-change-/)).toHaveLength(2)
  expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull()
  await tick(6000)
  expect(posts).toEqual([])
})

it('shows the comparison, exact call support and timing without mixing the forecast', async () => {
  query.data.rows = [{ ...bad, verdict: 'improved', rollback_state: 'available', reason: '',
    measured: { metric: 'mean_exec_time', change_pct: -60 }, outstanding: false,
    expected: { metric: 'blocks_per_call', change_pct: -82 }, measurement: {
      metric: 'mean_exec_time', before: 1.25, after: 0.5, before_calls: '9007199254740993',
      after_calls: '187', window_start: issued, window_end: verdict,
    } }]
  render(page())
  await tick(0)
  expect(lead()).toHaveTextContent('1.25 ms')
  expect(lead()).toHaveTextContent('0.5 ms')
  expect(lead()).toHaveTextContent('-60%')
  expect(lead()).not.toHaveTextContent('-82%')
  expect(lead().textContent.replaceAll(',', '')).toContain('9007199254740993')
  expect(lead()).toHaveTextContent('187 calls')
  expect(lead()).toHaveTextContent(/verification window/i)
})

it.each([
  { metric: 'rows_deleted' }, { before: null }, { after: '0' }, { after: 0 },
  { before_calls: '3', after_calls: '0' },
])('keeps invalid details out of the first screen %j', async patch => {
  query.data.rows = [{ ...bad, measurement: { metric: 'blocks_per_call',
    before: 42, after: 63, ...patch } }]
  render(page())
  await tick(0)
  expect(lead()).toHaveTextContent('Rollback failed')
  expect(lead()).not.toHaveTextContent(/42 →|42 blocks|3 calls|0 calls/)
})

it.each([
  ['extended', /next check/i, /deadline/i, /pg_sage is watching/i],
  ['overdue', /deadline/i, /overdue/i, /operator/i],
  ['unconfirmed', /verify/i, /unconfirmed/i, /operator/i],
])('names the next person and exact watch status when %s', async (state, a, b, c) => {
  const watch = { state }
  if (state !== 'unconfirmed') Object.assign(watch, { next: '2026-12-20T10:05:00Z',
    deadline: state === 'overdue' ? '2026-12-20T10:30:00Z' : '2026-12-20T13:15:00Z' })
  query.data.rows = [{ ...bad, activity_at: verdict, executed_at: verdict,
    activity_kind: 'executed', decided_at: null, rollback_state: 'available', verdict: 'pending',
    outstanding: false, reason: '', measured: null, watch }]
  render(page())
  await tick(0)
  expect(lead()).toHaveTextContent(a)
  expect(lead()).toHaveTextContent(b)
  expect(lead()).toHaveTextContent(c)
  expect(lead()).toHaveTextContent(/benefit unproven/i)
  expect(screen.queryByTestId('inbox-goal')).toBeNull()
})

it('distinguishes an unsupported improvement claim from a measured outcome', async () => {
  query.data.rows = [{ ...bad, verdict: 'improved', outstanding: false, reason: '',
    measured_reason: 'No matching measurement for this verdict.', measured: null,
    rollback_state: 'available' }]
  render(page())
  await tick(0)
  expect(lead()).toHaveTextContent(/operator/i)
  expect(lead()).toHaveTextContent(/benefit unproven/i)
  expect(lead()).toHaveTextContent(/verify/i)
  expect(screen.queryByText(/nothing needs you|all verified|measured result improved/i)).toBeNull()
})

it('includes risk and the request expiry in the first instruction', async () => {
  inbox.data.items = [{ ...attention, attention: undefined, kind: 'agent_request',
    title: 'Read inventory for 15 minutes', due_at: through, id: '8', risk: 'high',
    href: '#/agents?request=8&database=orders%20%26%20lines' }]
  inbox.data.total = 1
  render(page())
  await tick(0)
  expect(lead()).toHaveTextContent(/high risk/i)
  expect(lead()).toHaveTextContent('agent_request:8')
  expect(lead()).toHaveTextContent(/expires/i)
  expect(lead().querySelector('time')).toHaveAttribute('datetime', through)
})
