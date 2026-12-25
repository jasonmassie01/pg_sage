import { act, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ApprovalCardDetail, PendingCardsView } from './ApprovalCards'
import { bulkItems, postBulkApprove } from './bulkApprove'

// Simulate polling, interrupted reads and late HTTP results. API and real SQL scheduling
// tests live in internal/api/approval_card_binding_test.go.
const hooks = vi.hoisted(() => ({
  read: vi.fn(), toast: { success: vi.fn(), error: vi.fn() },
}))
vi.mock('../../hooks/useAPI', () => ({ useAPI: hooks.read }))
vi.mock('../../components/Toast', () => ({ useToast: () => hooks.toast }))

const item = { id: 1, database: 'orders', card_hash: 'hash-1' }
const card = (id, patch = {}) => ({
  queue_id: id, database: 'orders', title: 'Analyze table ' + id,
  card_hash: 'hash-' + id, risk: { tier: 'safe' }, sql: 'ANALYZE public.t' + id,
  action_type: 'analyze_table', status: 'pending', expires_at: '2099-01-01T00:00:00Z', ...patch,
})
const view = (cards = [card(1)], props = {}) =>
  <PendingCardsView cards={cards} errors={[]} database="orders" {...props} />
const box = id => screen.getByTestId('bulk-select-orders-' + id)
const action = () => screen.getByTestId('bulk-approve-button')
const visible = () => screen.queryByRole('dialog')
const approve = () => screen.getByTestId('bulk-approve-dialog-confirm')
const posts = () => fetch.mock.calls.filter(([, init]) => init?.method === 'POST')
const result = (status, patch = {}) => ({ id: 1, database: 'orders', status, ...patch })
const reply = data => new Response(JSON.stringify(data), { status: 200 })

async function open(ids = [1]) {
  for (const id of ids) fireEvent.click(box(id))
  await act(async () => fireEvent.click(action()))
}

beforeEach(() => {
  hooks.read.mockReset().mockReturnValue({ data: null })
  hooks.toast.success.mockClear()
  hooks.toast.error.mockClear()
  vi.stubGlobal('fetch', vi.fn(async () => reply({})))
})
afterEach(() => vi.unstubAllGlobals())

it.each([
  ['null', null], ['empty', {}], ['zero', { ...item, id: 0 }],
  ['negative', { ...item, id: -1 }], ['rounded', { ...item, id: Number.MAX_SAFE_INTEGER + 1 }],
  ['float', { ...item, id: 2.5 }], ['blank', { ...item, database: '  ' }],
  ['unbound', { ...item, database: 'all' }], ['trimmed', { ...item, database: ' orders' }],
  ['digest absent', { ...item, card_hash: '' }], ['typed hash', { ...item, card_hash: 1 }],
])('refuses %s bulk input before a POST', async (_, bad) => {
  await expect(postBulkApprove([bad], 'inbox')).rejects.toThrow(/invalid|select|missing/i)
  expect(posts()).toHaveLength(0)
})

it('rejects duplicate requests and does not round a large ID during encoding', async () => {
  expect(() => bulkItems([card('9007199254740993')])).toThrow(/invalid|exact/i)
  expect(() => bulkItems([card('01')])).toThrow(/invalid|exact/i)
  await expect(postBulkApprove([item, item], 'inbox')).rejects.toThrow(/duplicate/i)
  expect(posts()).toHaveLength(0)
})

it('accepts the exact upper bound and identical IDs across scoped databases', async () => {
  const items = Array.from({ length: 50 }, (_, i) => ({ ...item, database: 'shard-' + i }))
  await postBulkApprove(items, 'page')
  expect(posts()).toHaveLength(1)
  expect(JSON.parse(posts()[0][1].body)).toEqual({ items })
})

it.each([
  ['hash changed', { card_hash: 'new' }], ['risk raised', { risk: { tier: 'high' } }],
  ['no longer pending', { status: 'scheduled' }], ['hash missing', { card_hash: '' }],
  ['unknown risk', { risk: {} }], ['SQL changed', { sql: 'ANALYZE public.other' }],
])('withdraws reviewed selections when %s', async (_, patch) => {
  const ui = render(view())
  await open()
  expect(visible()).toHaveTextContent('ANALYZE public.t1')
  ui.rerender(view([card(1, patch)]))
  expect(visible()).toBeNull()
  expect(box(1)).not.toBeChecked()
  expect(action()).toBeDisabled()
  expect(posts()).toHaveLength(0)
})

it('keeps a live selection across an equivalent poll then resets it on scope change', async () => {
  const ui = render(view())
  await open()
  ui.rerender(view())
  expect(visible()).toHaveTextContent('ANALYZE public.t1')
  expect(approve()).toBeEnabled()
  ui.rerender(view([card(1)], { database: 'all' }))
  expect(visible()).toBeNull()
  expect(box(1)).not.toBeChecked()
  expect(posts()).toHaveLength(0)
})

it('invalidates a keyboard approval when the reviewed statement changes', async () => {
  const ui = render(view())
  await userEvent.setup().keyboard('a')
  expect(visible()).toHaveTextContent('ANALYZE public.t1')
  ui.rerender(view([card(1, { sql: 'ANALYZE public.new', card_hash: 'another' })]))
  expect(visible()).toBeNull()
  expect(screen.getByTestId('approval-card')).toHaveTextContent('ANALYZE public.new')
  expect(posts()).toHaveLength(0)
})

it('invalidates only the affected mark if one selected approval disappears', async () => {
  const ui = render(view([card(1), card(2)]))
  await open([1, 2])
  expect(visible()).toHaveTextContent('ANALYZE public.t2')
  ui.rerender(view([card(2)]))
  expect(visible()).toBeNull()
  expect(box(2)).toBeChecked()
  ui.rerender(view([card(1), card(2)]))
  expect(box(1)).not.toBeChecked()
  expect(box(2)).toBeChecked()
  expect(posts()).toHaveLength(0)
})

it('withholds bulk approval for named blockers and observation mode', () => {
  const pending = [{ id: 1, database_name: 'orders', eligible: false,
    defer_reason: 'another change is in progress' }]
  const ui = render(view([card(1)], { pending }))
  expect(box(1)).toBeDisabled()
  ui.rerender(view([card(1)], { modeForDatabase: () => 'observation' }))
  expect(box(1)).toBeDisabled()
  expect(action()).toBeDisabled()
  expect(posts()).toHaveLength(0)
})

it('only opens a matching plan in action detail, never a foreign or stale card', () => {
  const detail = () => <ApprovalCardDetail action={{ id: 1, database_name: 'orders' }} />
  const data = { card: card(1), eligible: true }
  hooks.read.mockReturnValue({ data })
  const ui = render(detail())
  expect(screen.getByTestId('approval-approve')).toBeEnabled()
  for (const next of [{ data: { ...data, card: card(2) } },
    { data: { ...data, card: card(1, { database: 'billing' }) } },
    { data, stale: true }, { data: { card: card(1) } }]) {
    hooks.read.mockReturnValue(next)
    ui.rerender(detail())
    expect(screen.queryByTestId('approval-actions')).toBeNull()
    expect(screen.getByRole('alert')).toHaveTextContent(/refresh/i)
  }
  expect(posts()).toHaveLength(0)
})

it.each([
  ['no body', () => new Response('')], ['not JSON', () => new Response('not JSON')],
  ['timeout', () => { throw new Error('lost connection') }],
  ['unavailable', () => new Response('down', { status: 503 })],
  ['empty results', () => reply({ results: [], approved: 1 })],
  ['unrecognized state', () => reply({ results: [result('ok')] })],
  ['foreign receipt', () => reply({ results: [result('approved', { database: 'west' })] })],
  ['different id', () => reply({ results: [result('approved', { id: 2 })] })],
  ['inconsistent counts', () => reply({ results: [result('refused')], approved: 1 })],
])('a %s response cannot silently succeed or offer a bare retry', async (_, receive) => {
  fetch.mockImplementation(async () => receive())
  render(view())
  await open()
  await act(async () => fireEvent.click(approve()))
  expect(within(visible()).getByRole('alert')).toHaveTextContent(/unknown|unconfirmed/i)
  expect(visible()).toHaveTextContent(/inspect|check/i)
  expect(approve()).toBeDisabled()
  fireEvent.click(approve())
  expect(posts()).toHaveLength(1)
  expect(hooks.toast.success).not.toHaveBeenCalled()
})

it.each([
  ['indeterminate', /unknown|may have run/i], ['executed_but_unrecorded', /unrecorded|record/i],
  ['executing', /in progress|started|running/i],
])('preserves %s alongside another approved request', async (status, warning) => {
  const body = { results: [result(status), result('approved', { id: 2 })], approved: 1 }
  fetch.mockResolvedValue(reply(body))
  render(view([card(1), card(2)]))
  await open([1, 2])
  await act(async () => fireEvent.click(approve()))
  expect(visible()).toBeNull()
  const row = screen.getByTestId('bulk-result-orders-1')
  expect(row).toHaveTextContent(warning)
  expect(row).toHaveTextContent(/inspect|check|reconcile/i)
  expect(row).not.toHaveTextContent(/nothing ran|not approved/i)
  expect(hooks.toast.success).not.toHaveBeenCalled()
  expect(hooks.toast.error).toHaveBeenCalledWith(expect.stringMatching(warning))
  expect(box(1)).not.toBeChecked()
  expect(posts()).toHaveLength(1)
})

it('shows a failed approved item as an attempt instead of claiming nothing ran', async () => {
  fetch.mockResolvedValue(reply({ results: [result('failed', { reason: 'lock timeout' })],
    failed: 1 }))
  render(view())
  await open()
  await act(async () => fireEvent.click(approve()))
  expect(screen.getByTestId('bulk-result-orders-1')).toHaveTextContent('lock timeout')
  expect(hooks.toast.error).toHaveBeenCalledWith(expect.stringMatching(/failed/i))
  expect(hooks.toast.error).not.toHaveBeenCalledWith(expect.stringMatching(/nothing ran/i))
  expect(posts()).toHaveLength(1)
})

it('submits once and cannot attach the old receipt to another database', async () => {
  const pending = Promise.withResolvers()
  fetch.mockReturnValue(pending.promise)
  const ui = render(view())
  await open()
  const button = approve()
  act(() => {
    button.click()
    button.click()
  })
  expect(posts()).toHaveLength(1)
  ui.rerender(view([card(1, { database: 'east' })], { database: 'east' }))
  expect(visible()).toBeNull()
  await act(async () => pending.resolve(reply({ results: [result('refused')], refused: 1 })))
  expect(screen.queryByTestId('bulk-result-orders-1')).toBeNull()
  expect(screen.getByTestId('bulk-select-east-1')).not.toBeChecked()
  expect(posts()).toHaveLength(1)
})

it('does not report completion when an approved request still has execution in progress',
  async () => {
    const pending = result('approved', { execution_started: true, executed: false })
    fetch.mockResolvedValue(reply({ approved: 1, results: [pending] }))
    render(view())
    await open()
    await act(async () => fireEvent.click(approve()))
    const row = screen.getByTestId('bulk-result-orders-1')
    expect(row).toHaveTextContent(/progress|started|running/i)
    expect(row).not.toHaveTextContent(/completed|nothing ran/i)
    expect(hooks.toast.success).not.toHaveBeenCalled()
  })

it('refuses a present but mismatched card on a database-specific Actions page', () => {
  render(view([card(1, { database: 'billing' })]))
  expect(screen.queryByTestId('approval-actions')).toBeNull()
  expect(screen.queryByTestId('bulk-select-billing-1')).toBeNull()
  expect(screen.queryByText('ANALYZE public.t1')).toBeNull()
  expect(screen.getByRole('alert')).toHaveTextContent(/refresh/i)
  expect(posts()).toHaveLength(0)
})

const summary = [{ id: 1, database_name: 'orders', status: 'pending', action_risk: 'safe' }]

it('accepts a keyboard mark with missing summary readiness only after a matching fresh read',
  async () => {
    fetch.mockResolvedValueOnce(reply({ card: card(1), eligible: true }))
    fetch.mockResolvedValueOnce(reply({ results: [result('approved')], approved: 1 }))
    render(view([card(1)], { pending: summary }))
    expect(screen.getByTestId('approval-approve')).toBeDisabled()
    await userEvent.setup().keyboard('x')
    expect(box(1)).toBeChecked()
    await act(async () => fireEvent.click(action()))
    expect(fetch.mock.calls[0][0]).toBe('/api/v1/approvals/1?database=orders')
    expect(visible()).toHaveTextContent('ANALYZE public.t1')
    expect(posts()).toHaveLength(0)
    await act(async () => fireEvent.click(approve()))
    expect(posts()).toHaveLength(1)
    expect(JSON.parse(posts()[0][1].body)).toEqual({ items: [item] })
  })

it.each([
  ['denial', { eligible: false, card: card(1) }],
  ['unknown readiness', { card: card(1) }],
  ['revised hash', { eligible: true, card: card(1, { card_hash: 'changed' }) }],
  ['different database', { eligible: true, card: card(1, { database: 'billing' }) }],
  ['changed statement', { eligible: true, card: card(1, { sql: 'ANALYZE private.t2' }) }],
])('rechecks missing summary readiness and leaves out a %s', async (_, data) => {
  fetch.mockResolvedValueOnce(reply(data))
  render(view([card(1)], { pending: summary }))
  await open()
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(visible()).not.toHaveTextContent('ANALYZE')
  expect(screen.getByTestId('bulk-approve-skipped')).toBeVisible()
  expect(approve()).toBeDisabled()
  fireEvent.click(approve())
  expect(posts()).toHaveLength(0)
})

it('withdraws the request on an observation-mode poll before a delayed read completes',
  async () => {
    const wait = Promise.withResolvers()
    fetch.mockReturnValueOnce(wait.promise)
    const ui = render(view([card(1)], { pending: summary }))
    await open()
    expect(approve()).toBeDisabled()
    ui.rerender(view([card(1)], { pending: summary, modeForDatabase: () => 'observation' }))
    await act(async () => wait.resolve(reply({ card: card(1), eligible: true })))
    expect(visible()).toBeNull()
    expect(box(1)).not.toBeChecked()
    expect(action()).toBeDisabled()
    expect(posts()).toHaveLength(0)
  })

it('cannot imply nothing ran when another decision is already executing', async () => {
  const refused = result('refused', { code: 'not_pending', executed: false,
    reason: 'the action is no longer awaiting approval (executing)' })
  fetch.mockResolvedValue(reply({ results: [refused], refused: 1 }))
  const ui = render(view())
  await open()
  await act(async () => fireEvent.click(approve()))
  const receipt = screen.getByTestId('bulk-result-orders-1')
  expect(receipt).toHaveTextContent(/executing/)
  expect(receipt).toHaveTextContent(/check|inspect/i)
  expect(receipt).not.toHaveTextContent(/not approved|nothing ran/i)
  expect(hooks.toast.error).toHaveBeenCalledWith(expect.stringMatching(/check|inspect/i))
  expect(hooks.toast.error).not.toHaveBeenCalledWith(expect.stringMatching(/nothing ran/i))
  expect(box(1)).not.toBeChecked()
  ui.rerender(view([card(1, { title: 'Unrelated work', card_hash: 'changed' })]))
  expect(receipt).toHaveTextContent('Analyze table 1')
  expect(receipt).not.toHaveTextContent('Unrelated work')
  expect(posts()).toHaveLength(1)
})

it('does not assume a completed operation when approved without execution', async () => {
  fetch.mockResolvedValue(reply({ results: [result('approved', { executed: false })] }))
  render(view())
  await open()
  await act(async () => fireEvent.click(approve()))
  expect(screen.getByTestId('bulk-result-orders-1')).toHaveTextContent(/unconfirmed/i)
  expect(hooks.toast.success).not.toHaveBeenCalled()
  expect(posts()).toHaveLength(1)
})

it.each([
  ['failure after success', result('failed', { executed: true })],
  ['malformed start flag', result('approved', { execution_started: 'true' })],
  ['invalid reason', result('refused', { reason: {} })],
])('treats %s as an unknown receipt', async (_, row) => {
  fetch.mockResolvedValue(reply({ results: [row] }))
  render(view())
  await open()
  await act(async () => fireEvent.click(approve()))
  expect(visible()).toHaveTextContent(/unknown|unconfirmed/i)
  expect(approve()).toBeDisabled()
  expect(hooks.toast.success).not.toHaveBeenCalled()
  expect(posts()).toHaveLength(1)
})
