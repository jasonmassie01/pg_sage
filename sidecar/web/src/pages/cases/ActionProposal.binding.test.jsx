import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ActionProposals } from './ActionProposal'

const h = vi.hoisted(() => ({
  read: vi.fn(), refresh: vi.fn(), success: vi.fn(), error: vi.fn(),
}))
vi.mock('../../hooks/useAPI', () => ({ useAPI: h.read }))
vi.mock('../../components/Toast', () => ({ useToast: () => h }))

const target = { pid: 217, database: 'actual_db', user: 'app', blocking: 4,
  backend_start: '2026-12-01T03:00:00.016829-05:00' }
const signal = 'backend pid 217 started 2026-12-01T08:00:00.016829Z'
const proposal = {
  id: 'proposal-1', investigation_id: 'inv-1', state: 'requested', database: 'orders',
  class: 'cancel_backend', sql: 'SELECT pg_cancel_backend(217)', target, queue_id: 82,
  finding_id: 44, policy: { decision: 'execute', risk_tier: 'moderate' },
  approval: { queue_id: 82, status: 'pending' }, version: 11,
}
const card = {
  queue_id: 82, database: 'orders', sql: proposal.sql, action_type: 'cancel_backend',
  finding: { id: 44 }, targets: [signal], risk: { tier: 'moderate' }, status: 'pending',
  title: 'Cancel a blocking query', card_hash: 'c'.repeat(64),
  rollback: { note: 'The query cannot be resumed.' },
}
const yes = { ok: true, executed: true, status: 'approved', queue_id: 82 }
const answer = data => new Response(JSON.stringify(data))
const page = (id = 1, role = 'operator', database = 'orders', investigationId = 'inv-1') =>
  <ActionProposals database={database} investigationId={investigationId} user={{ id, role }} />
const approve = () => screen.queryByTestId('action-approve')
const deny = () => screen.queryByTestId('action-deny')
const reason = value => fireEvent.change(screen.getByTestId('action-deny-reason'), {
  target: { value },
})
const modal = () => screen.queryByRole('dialog')
const confirm = () => within(modal()).getByRole('button', { name: /^Approve/ })
const click = async el => { await act(async () => fireEvent.click(el)) }
const detailURL = '/api/v1/approvals/82?database=orders'

function read({ item = {}, change = {}, metadata = { eligible: true }, stale, failure } = {}) {
  h.read.mockImplementation(url => {
    if (url === detailURL) return {
      data: { ...metadata, card: { ...card, ...change } }, ...failure,
    }
    if (!url) return { data: null }
    return { data: { items: [{ ...proposal, ...item }] }, stale, refetch: h.refresh }
  })
}

beforeEach(() => {
  vi.clearAllMocks()
  read()
  vi.stubGlobal('fetch', vi.fn(async () => answer(yes)))
})
afterEach(() => vi.unstubAllGlobals())

it('binds backend and queue with a different registration alias', async () => {
  render(page())
  await click(approve())
  expect(fetch).not.toHaveBeenCalled()
  expect(h.read.mock.calls.map(([url]) => url)).toContain(detailURL)
  expect(modal()).toHaveTextContent(signal)
  expect(modal()).toHaveTextContent(proposal.sql)
  expect(modal()).toHaveTextContent('The query cannot be resumed.')
  await click(confirm())
  expect(fetch).toHaveBeenCalledTimes(1)
  const [url, init] = fetch.mock.calls[0]
  expect(url).toBe('/api/v1/approvals/82/approve?database=orders')
  expect(init.method).toBe('POST')
  expect(JSON.parse(init.body)).toEqual({ card_hash: card.card_hash })
  expect(h.refresh).toHaveBeenCalledTimes(1)
  expect(h.success).toHaveBeenCalledWith(expect.stringMatching(/executed/i))
})

it.each([
  ['changed queue', { queue_id: 33 }],
  ['zero ID', { queue_id: 0, approval: { status: 'pending', queue_id: 0 } }],
  ['unsafe ID', { queue_id: '9007199254740993',
    approval: { queue_id: '9007199254740993', status: 'pending' } }],
  ['aggregate database', { database: 'all' }],
  ['another investigation', { investigation_id: 'inv-2' }],
  ['missing signal', { target: null }],
  ['bad timestamp', { target: { ...target, backend_start: 'unknown' } }],
  ['different PID', { target: { ...target, pid: 5151 } }],
  ['unknown risk', { policy: { decision: 'execute', risk_tier: 'speculative' } }],
  ['stale proposals', {}, {}, { stale: true }],
  ['stale detail', {}, {}, { failure: { stale: true } }],
  ['failed detail', {}, {}, { failure: { error: 'timeout' } }],
  ['missing eligibility', {}, {}, { metadata: {} }],
  ['foreign finding', {}, { finding: { id: 55 } }],
  ['foreign operation', {}, { action_type: 'terminate_backend' }],
  ['foreign database', {}, { database: 'other', sql: 'SELECT secret' }],
  ['foreign request', {}, { queue_id: 83 }],
  ['changed SQL', {}, { sql: 'SELECT secret' }],
  ['missing hash', {}, { card_hash: '' }],
  ['missing identity', {}, { targets: [] }],
  ['PID reused within one millisecond', {}, { targets: [signal.replace('829Z', '830Z')] }],
  ['extra target', {}, { targets: [signal, signal] }],
  ['changed risk', {}, { risk: { tier: 'safe' } }],
])('refuses both decisions on %s', async (_, item, change = {}, rest = {}) => {
  read({ item, change, ...rest })
  render(page())
  if (approve()) await click(approve())
  expect(modal()).toBeNull()
  if (deny()) {
    reason('irrelevant')
    await click(deny())
  }
  expect(fetch).not.toHaveBeenCalled()
  expect(screen.queryByText(/SELECT secret/)).toBeNull()
  expect(screen.getAllByRole('alert').length).toBeGreaterThan(0)
})

it.each([
  ['policy', { item: { policy: { decision: 'blocked', risk_tier: 'moderate' } } }],
  ['readiness', { metadata: { eligible: false, defer_reason: 'policy_hold' } }],
])('prevents approval under %s hold and still supports reasoned denial', async (_, data) => {
  read(data)
  fetch.mockResolvedValue(answer({ ok: true, queue_id: 82, status: 'rejected' }))
  render(page())
  await click(approve())
  expect(modal()).toBeNull()
  expect(fetch).not.toHaveBeenCalled()
  reason('    ')
  expect(deny()).toBeDisabled()
  reason('  keep the export running  ')
  await click(deny())
  expect(fetch).toHaveBeenCalledTimes(1)
  const [url, init] = fetch.mock.calls[0]
  expect(url).toBe('/api/v1/approvals/82/reject?database=orders')
  expect(JSON.parse(init.body)).toEqual({
    card_hash: card.card_hash, reason: 'keep the export running',
  })
  expect(h.success).toHaveBeenCalledWith(expect.stringMatching(/rejected/i))
})

it.each([
  ['another operator', {}, [2]], ['viewer', {}, [1, 'viewer']],
  ['new scope', {}, [1, 'operator', 'analytics']],
  ['new case', {}, [1, 'operator', 'orders', 'inv-2']],
  ['new target', { target: { ...target, backend_start: '2026-12-02T01:00:00Z' } }],
  ['safety change', { policy: { decision: 'blocked', risk_tier: 'moderate' } }],
  ['new risk', { policy: { decision: 'execute', risk_tier: 'high_risk' } }],
  ['proposal revision', { version: 12 }], ['new status', { state: 'executing' }],
])('drops a confirmation on %s', async (_, item, args = []) => {
  const ui = render(page())
  await click(approve())
  const old = confirm()
  read({ item })
  ui.rerender(page(...args))
  expect(modal()).toBeNull()
  read()
  ui.rerender(page())
  expect(modal()).toBeNull()
  await click(old)
  expect(fetch).not.toHaveBeenCalled()
})

it('requires a typed phrase at high risk and sends at most one decision', async () => {
  read({ item: { policy: { decision: 'execute', risk_tier: 'high' } },
    change: { risk: { tier: 'high' } } })
  const reply = Promise.withResolvers()
  fetch.mockReturnValueOnce(reply.promise)
  render(page())
  await click(approve())
  const final = confirm()
  expect(final).toBeDisabled()
  fireEvent.change(within(modal()).getByRole('textbox'), { target: { value: 'orders' } })
  fireEvent.click(final)
  fireEvent.click(final)
  expect(deny()).toBeDisabled()
  expect(approve()).toBeDisabled()
  expect(fetch).toHaveBeenCalledTimes(1)
  await act(async () => reply.resolve(answer(yes)))
  expect(h.refresh).toHaveBeenCalledTimes(1)
})

it('does not claim a successful mitigation on a failed execution', async () => {
  fetch.mockResolvedValue(answer({ ok: false, status: 'failed', executed: false,
    error: 'target identity changed' }))
  render(page())
  await click(approve())
  await click(confirm())
  expect(h.error).toHaveBeenCalledWith(expect.stringMatching(/target identity changed/))
  expect(h.success).not.toHaveBeenCalled()
})

it('does not tell a different operator about an old decision', async () => {
  const reply = Promise.withResolvers()
  fetch.mockReturnValueOnce(reply.promise)
  const ui = render(page())
  await click(approve())
  fireEvent.click(confirm())
  ui.rerender(page(2))
  await act(async () => reply.resolve(answer(yes)))
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(h.success).not.toHaveBeenCalled()
  expect(h.refresh).not.toHaveBeenCalled()
})

it('renders a withdrawn approval without any decision control', () => {
  read({ item: { approval: { queue_id: 82, status: 'expired' } } })
  render(page())
  expect(screen.getByText('Approval expired')).toBeVisible()
  expect(approve()).toBeNull()
  expect(deny()).toBeNull()
  expect(fetch).not.toHaveBeenCalled()
})

it('reports refusal of a request to queue a mitigation without claiming approval', async () => {
  read({ item: { state: 'proposed', approval: null, queue_id: undefined } })
  const body = JSON.stringify({ error: 'Target is no longer blocking work' })
  fetch.mockResolvedValue(new Response(body, { status: 409 }))
  render(page())
  await click(screen.getByTestId('action-request'))
  expect(h.error).toHaveBeenCalledWith('Target is no longer blocking work')
  expect(h.success).not.toHaveBeenCalled()
  expect(h.refresh).not.toHaveBeenCalled()
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(fetch.mock.calls[0][0]).toMatch(/\/proposal-1\/request$/)
})
