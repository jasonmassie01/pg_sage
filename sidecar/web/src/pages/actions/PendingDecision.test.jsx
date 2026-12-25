import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { PendingList } from './PendingList'

const h = vi.hoisted(() => ({
  read: vi.fn(), refresh: vi.fn(), count: vi.fn(), success: vi.fn(), error: vi.fn(),
}))
vi.mock('../../hooks/useAPI', () => ({ useAPI: h.read }))
vi.mock('../../components/Toast', () => ({ useToast: () => h }))
vi.mock('../../components/Layout', () => ({ usePendingActionsRefetch: () => h.count }))

const fingerprint = 'f'.repeat(64)
const action = {
  database_name: 'orders', id: 7, status: 'pending', action_type: 'create_index',
  action_risk: 'safe', proposed_sql: 'CREATE INDEX i ON orders (id)',
  rollback_sql: 'DROP INDEX i', eligible: true,
}
const card = {
  database: 'orders', queue_id: 7, status: 'pending', action_type: 'create_index',
  risk: { tier: 'safe', post_checks: ['Check index use'] }, title: 'Speed up lookups',
  sql: action.proposed_sql, rollback: { sql: action.rollback_sql }, card_hash: fingerprint,
  why_approval: [{ code: 'policy', text: 'A person must review this change.' }],
}
const page = (patch = {}, props = {}) => <PendingList database="orders"
  data={{ pending: [{ ...action, ...patch }] }} refetch={h.refresh}
  modeForDatabase={() => 'advisory'} {...props} />
const trigger = () => screen.getByTestId('approve-button')
const reject = () => screen.getByTestId('reject-button')
const modal = () => screen.queryByRole('dialog')
const confirm = () => within(screen.getByRole('dialog')).getByRole('button', {
  name: /^Approve (and run|for the next window)$/,
})
const expand = () => fireEvent.click(screen.getByLabelText('Expand row'))
const read = (patch = {}, metadata = { eligible: true }, query = {}) => {
  const detail = { data: { card: { ...card, ...patch }, ...metadata }, ...query }
  h.read.mockImplementation(url => url?.startsWith('/api/v1/approvals/')
    ? detail : { data: {}, refetch: h.refresh })
}
const answer = data => new Response(JSON.stringify(data))
const success = { database: 'orders', queue_id: 7, ok: true, executed: true }
const posts = () => fetch.mock.calls.filter(([, init]) => init?.method === 'POST')
const click = async el => { await act(async () => fireEvent.click(el)) }

beforeEach(() => {
  vi.clearAllMocks()
  read()
  vi.stubGlobal('fetch', vi.fn(async () => answer(success)))
})
afterEach(() => vi.unstubAllGlobals())

it('reviews exact SQL and rollback before a single scoped, bound write', async () => {
  render(page())
  await click(trigger())
  expect(posts()).toHaveLength(0)
  expect(h.read.mock.calls.map(([url]) => url)).toContain('/api/v1/approvals/7?database=orders')
  expect(screen.queryByLabelText('Collapse row')).toBeNull()
  expect(modal()).toHaveTextContent('orders')
  expect(modal()).toHaveTextContent(action.proposed_sql)
  expect(modal()).toHaveTextContent(action.rollback_sql)
  expect(modal()).toHaveTextContent(/low/i)
  await click(confirm())
  expect(posts()).toHaveLength(1)
  const [url, init] = posts()[0]
  expect(url).toBe('/api/v1/approvals/7/approve?database=orders')
  expect(init.credentials).toBe('include')
  expect(JSON.parse(init.body)).toEqual({ card_hash: fingerprint })
  expect(h.refresh).toHaveBeenCalledTimes(1)
  expect(h.count).toHaveBeenCalledTimes(1)
  expect(h.success).toHaveBeenCalledWith(expect.stringMatching(/executed.*pending/i))
})

it('cancel returns focus without disclosing another action or writing', async () => {
  render(page())
  trigger().focus()
  await click(trigger())
  await click(within(modal()).getByRole('button', { name: 'Cancel' }))
  expect(modal()).toBeNull()
  expect(trigger()).toHaveFocus()
  expect(posts()).toHaveLength(0)
})

it.each([
  ['foreign database', { database: 'other', sql: 'VACUUM secret' }],
  ['foreign id', { queue_id: 8, sql: 'VACUUM secret' }],
  ['unknown risk', { risk: { tier: 'experimental' } }],
  ['changed risk', { risk: { tier: 'high' } }],
  ['missing statement', { sql: '' }],
  ['changed operation', { sql: 'VACUUM secret' }],
  ['changed rollback', { rollback: { sql: 'VACUUM secret' } }],
  ['missing fingerprint', { card_hash: ' ' }],
  ['not pending', { status: 'approved' }],
  ['unknown eligibility', {}, {}],
  ['nonboolean eligibility', {}, { eligible: 'true' }],
  ['blocked', {}, { eligible: false, defer_reason: 'insufficient_privilege' }],
  ['window claim without a decision', {}, { policy_detail: { window_only: true } }],
  ['stale', {}, { eligible: true }, { stale: true }],
  ['failed refresh', {}, { eligible: true }, { error: 'cannot read' }],
])('cannot approve with %s', async (_, patch, meta, query) => {
  read(patch, meta, query)
  render(page())
  await click(trigger())
  expect(posts()).toHaveLength(0)
  expect(screen.getByRole('alert')).toBeVisible()
  expect(screen.queryByText(/VACUUM secret/)).toBeNull()
  expect(modal()).toBeNull()
})

it.each([
  ['zero id', { id: 0 }], ['lossy id', { id: '9007199254740993' }],
  ['foreign scope', { database_name: 'other' }],
  ['conflicting scope', { database: 'other' }],
  ['aggregate db', { database_name: 'all' }], ['stale status', { status: 'running' }],
  ['malformed row risk', { action_risk: 'other' }],
])('does not offer either write on a %s', (_, patch) => {
  render(page(patch))
  expect(trigger()).toBeDisabled()
  expect(reject()).toBeDisabled()
  fireEvent.click(trigger())
  fireEvent.click(reject())
  expect(posts()).toHaveLength(0)
})

it('supports a window-only decision confirmed by the detail and the operator', async () => {
  const window = { eligible: false, policy_detail: { window_only: true } }
  read({}, window)
  fetch.mockResolvedValue(answer({ ok: true, status: 'scheduled', run_after_label: 'Friday' }))
  render(page(window))
  await click(trigger())
  expect(posts()).toHaveLength(0)
  expect(confirm()).toHaveTextContent('Approve for the next window')
  await click(confirm())
  expect(JSON.parse(posts()[0][1].body)).toEqual({ card_hash: fingerprint })
  expect(h.success).toHaveBeenCalledWith(expect.stringMatching(/scheduled.*Friday/i))
})

it('requires the database phrase even via the expanded high-risk card', async () => {
  read({ risk: { tier: 'high_risk' } })
  render(page({ action_risk: 'high_risk' }))
  expand()
  await click(screen.getByTestId('approval-approve'))
  expect(posts()).toHaveLength(0)
  expect(confirm()).toBeDisabled()
  const phrase = within(modal()).getByRole('textbox')
  fireEvent.change(phrase, { target: { value: 'other' } })
  expect(confirm()).toBeDisabled()
  fireEvent.change(phrase, { target: { value: 'orders' } })
  await click(confirm())
  expect(posts()).toHaveLength(1)
  expect(JSON.parse(posts()[0][1].body)).toEqual({ card_hash: fingerprint })
})

it('rejects by hash with a trimmed reason even when execution is blocked', async () => {
  read({}, { eligible: false, defer_reason: 'maintenance' })
  fetch.mockResolvedValue(answer({ database: 'orders', queue_id: 7, ok: true, status: 'rejected' }))
  render(page({ eligible: false }))
  await click(reject())
  const reason = screen.getByRole('textbox', { name: 'Reason for rejection' })
  const button = screen.getByRole('button', { name: 'Confirm Reject' })
  fireEvent.change(reason, { target: { value: '    ' } })
  expect(button).toBeDisabled()
  expect(posts()).toHaveLength(0)
  fireEvent.change(reason, { target: { value: '  redundant  ' } })
  await click(button)
  expect(posts()).toHaveLength(1)
  expect(posts()[0][0]).toBe('/api/v1/approvals/7/reject?database=orders')
  expect(JSON.parse(posts()[0][1].body)).toEqual({ reason: 'redundant', card_hash: fingerprint })
  expect(h.success).toHaveBeenCalledWith('Action 7 rejected')
})

it('never rejects when the detail is mismatched', async () => {
  read({ database: 'finance', sql: 'VACUUM secret' })
  render(page())
  await click(reject())
  const reason = screen.queryByLabelText('Reason for rejection')
  if (reason) fireEvent.change(reason, { target: { value: 'not this one' } })
  const button = screen.queryByRole('button', { name: 'Confirm Reject' })
  if (button) await click(button)
  expect(posts()).toHaveLength(0)
  expect(screen.getByRole('alert')).toBeVisible()
  expect(screen.queryByText(/VACUUM secret/)).toBeNull()
})

it('refuses a changed fingerprint between the card list and table review', async () => {
  const cards = { data: { cards: [card] }, refetch: vi.fn() }
  render(page({}, { cards }))
  await click(screen.getByTestId('pending-view-table'))
  read({ card_hash: 'b'.repeat(64) })
  await click(trigger())
  expect(posts()).toHaveLength(0)
  expect(modal()).toBeNull()
  expect(screen.getByRole('alert')).toHaveTextContent(/changed|refresh/i)
  expand()
  expect(screen.queryByTestId('approval-approve')).toBeNull()
})

it.each([
  ['statement', { proposed_sql: 'ANALYZE changed' }, {}],
  ['readiness', { eligible: false }, {}],
  ['status', { status: 'expired' }, {}],
  ['mode', {}, { modeForDatabase: () => 'observation' }],
  ['linked request', {}, { queueFocus: '8' }],
  ['database', { database_name: 'other' }, { database: 'other' }],
])('closes a stale review after a change in %s without reopening it later',
  async (_, patch, props) => {
    const ui = render(page())
    await click(trigger())
    const old = confirm()
    ui.rerender(page(patch, props))
    expect(modal()).toBeNull()
    ui.rerender(page())
    expect(modal()).toBeNull()
    await click(old)
    expect(posts()).toHaveLength(0)
  })

it('allows one write per row across table, expanded and reject controls', async () => {
  const reply = Promise.withResolvers()
  fetch.mockReturnValueOnce(reply.promise)
  render(page())
  expand()
  await click(trigger())
  const commit = confirm()
  fireEvent.click(commit)
  fireEvent.click(commit)
  expect(trigger()).toBeDisabled()
  expect(reject()).toBeDisabled()
  expect(screen.getByTestId('approval-approve')).toBeDisabled()
  expect(screen.getByTestId('approval-reject')).toBeDisabled()
  fireEvent.click(screen.getByTestId('approval-approve'))
  fireEvent.click(reject())
  expect(posts()).toHaveLength(1)
  await act(async () => reply.resolve(answer(success)))
  expect(posts()).toHaveLength(1)
  expect(modal()).toBeNull()
})

it('prevents a competing table approval while an expanded rejection is outstanding', async () => {
  const reply = Promise.withResolvers()
  fetch.mockReturnValueOnce(reply.promise)
  render(page())
  expand()
  await click(screen.getByTestId('approval-reject'))
  fireEvent.change(screen.getByTestId('approval-reject-reason'), {
    target: { value: 'rejected by owner' },
  })
  fireEvent.click(screen.getByTestId('approval-reject-confirm'))
  expect(trigger()).toBeDisabled()
  await click(trigger())
  expect(posts()).toHaveLength(1)
  expect(posts()[0][0]).toBe('/api/v1/approvals/7/reject?database=orders')
  await act(async () => reply.resolve(answer({ ok: true, status: 'rejected' })))
  expect(posts()).toHaveLength(1)
})

it.each([
  ['malformed JSON', () => new Response('not JSON')],
  ['missing result', () => answer({})],
  ['unexpected execution flag', () => answer({ ...success, executed: 'no' })],
  ['wrong database', () => answer({ ...success, database: 'other' })],
  ['wrong ID', () => answer({ ...success, queue_id: 99 })],
  ['lost connection', () => { throw new Error('lost connection') }],
])('does not claim success or failure from a %s', async (_, response) => {
  fetch.mockImplementation(response)
  render(page())
  await click(trigger())
  await click(confirm())
  expect(h.success).not.toHaveBeenCalled()
  expect(h.error).toHaveBeenCalledWith(expect.stringMatching(/check|inspect/i))
  expect(h.error).not.toHaveBeenCalledWith(expect.stringMatching(/did not run/i))
  expect(posts()).toHaveLength(1)
})

it('does not announce a late post in a new database', async () => {
  const reply = Promise.withResolvers()
  fetch.mockReturnValueOnce(reply.promise)
  const ui = render(page())
  await click(trigger())
  fireEvent.click(confirm())
  expect(posts()).toHaveLength(1)
  ui.rerender(page({ database_name: 'other' }, { database: 'other' }))
  await act(async () => reply.resolve(answer(success)))
  expect(h.success).not.toHaveBeenCalled()
  expect(h.error).not.toHaveBeenCalled()
  expect(h.refresh).not.toHaveBeenCalled()
  expect(screen.queryByText(/approved and executed/i)).toBeNull()
})

it.each([
  ['declined with successful execution', { ok: false, executed: true, status: 'approved' }],
  ['scheduled execution completed', { ok: true, status: 'scheduled', executed: true }],
  ['approved failed', { ok: true, status: 'failed', executed: false }],
  ['approved rejected', { ok: true, status: 'rejected' }],
  ['executed with an error', { ok: true, status: 'approved', executed: true, error: 'failed' }],
  ['executed with an unrecognized state', { ok: true, status: 'bogus', executed: true }],
  ['refused with missing state', { ok: false }],
  ['malformed reason', { ok: false, status: 'failed', executed: false, error: {} }],
])('reports an unconfirmed decision for %s', async (_, body) => {
  fetch.mockResolvedValue(answer(body))
  render(page())
  await click(trigger())
  await click(confirm())
  expect(posts()).toHaveLength(1)
  expect(h.success).not.toHaveBeenCalled()
  expect(h.error).toHaveBeenCalledWith(expect.stringMatching(/unconfirmed.*check/i))
})

it.each([
  ['indeterminate', { ok: false, status: 'indeterminate' }, /unknown.*retry/i],
  ['unrecorded', { ok: false, status: 'executed_but_unrecorded', executed: true },
    /ran.*reconcile/i],
  ['execution started', { ok: true, status: 'executing' }, /started.*pending/i, true],
  ['scheduled', { ok: true, status: 'scheduled', executed: false }, /scheduled.*window/i, true],
])('preserves the %s status', async (_, body, message, ok = false) => {
  fetch.mockResolvedValue(answer(body))
  render(page())
  await click(trigger())
  await click(confirm())
  expect(posts()).toHaveLength(1)
  expect(ok ? h.success : h.error).toHaveBeenCalledWith(expect.stringMatching(message))
  expect(ok ? h.error : h.success).not.toHaveBeenCalled()
})

it.each([
  ['post checks', { risk: { tier: 'safe', post_checks: 'invalid' } }],
  ['malformed rationale', { why_approval: [null] }],
  ['title', { title: { invalid: true } }],
  ['false readiness', {}, { eligible: true, policy_detail: { window_only: true } }],
  ['window type', {}, { eligible: false, policy_detail: { window_only: 'yes' } }],
])('stops the decision for invalid %s', async (_, patch, metadata) => {
  read(patch, metadata)
  render(page())
  await click(trigger())
  expect(modal()).toBeNull()
  expect(screen.getByRole('alert')).toBeVisible()
  expect(posts()).toHaveLength(0)
})

it('blocks malformed SQL without throwing while the list is displayed', () => {
  render(page({ proposed_sql: 7 }))
  expect(trigger()).toBeDisabled()
  expect(reject()).toBeDisabled()
})

it('suppresses a competing card view while a rejection review is open', async () => {
  const cards = { data: { cards: [card] }, refetch: vi.fn() }
  render(page({}, { cards }))
  await click(screen.getByTestId('pending-view-table'))
  await click(reject())
  const input = screen.getByRole('textbox', { name: 'Reason for rejection' })
  fireEvent.change(input, { target: { value: 'private draft' } })
  expect(screen.getByTestId('pending-view-cards')).toBeDisabled()
  await click(reject())
  await click(screen.getByTestId('pending-view-cards'))
  await click(screen.getByTestId('pending-view-table'))
  expect(screen.queryByRole('textbox', { name: 'Reason for rejection' })).toBeNull()
  expect(posts()).toHaveLength(0)
})

it('requests another review when the operation changed to scheduled', async () => {
  read({}, { eligible: false, policy_detail: { window_only: true } })
  render(page({ eligible: true }))
  await click(trigger())
  expect(modal()).toBeNull()
  expect(screen.getByRole('alert')).toHaveTextContent(/changed|refresh/i)
  expect(posts()).toHaveLength(0)
})

it('does not claim rejection if the same reply signals execution', async () => {
  fetch.mockResolvedValue(answer({ ...success, status: 'rejected' }))
  render(page())
  await click(reject())
  fireEvent.change(screen.getByLabelText('Reason for rejection'), {
    target: { value: 'wrong date' },
  })
  await click(screen.getByRole('button', { name: 'Confirm Reject' }))
  expect(posts()).toHaveLength(1)
  expect(h.success).not.toHaveBeenCalled()
  expect(h.error).toHaveBeenCalledWith(expect.stringMatching(/unconfirmed.*check/i))
})

it('does not treat string eligibility as a current decision', () => {
  render(page({ eligible: 'false' }))
  expect(trigger()).toBeDisabled()
  expect(reject()).toBeDisabled()
  expect(screen.getByText(/Could not verify eligibility/)).toBeVisible()
  expect(posts()).toHaveLength(0)
})

it('an in-place revision of the detail invalidates an open confirmation', async () => {
  const ui = render(page())
  await click(trigger())
  const old = confirm()
  read({ card_hash: 'e'.repeat(64) })
  ui.rerender(page())
  expect(modal()).toBeNull()
  expect(screen.getByRole('alert')).toHaveTextContent(/changed/)
  await click(old)
  expect(posts()).toHaveLength(0)
})

it('a refusal status with a success body is unconfirmed', async () => {
  fetch.mockResolvedValue(new Response(JSON.stringify(success), { status: 409 }))
  render(page())
  await click(trigger())
  await click(confirm())
  expect(posts()).toHaveLength(1)
  expect(h.success).not.toHaveBeenCalled()
  expect(h.error).toHaveBeenCalledWith(expect.stringMatching(/unconfirmed.*check/i))
})
