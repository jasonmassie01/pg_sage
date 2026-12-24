import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { PendingList } from './PendingList'

const h = vi.hoisted(() => ({
  read: vi.fn(), refresh: vi.fn(), count: vi.fn(), success: vi.fn(), error: vi.fn(),
}))
vi.mock('../../hooks/useAPI', () => ({ useAPI: h.read }))
vi.mock('../../components/Toast', () => ({ useToast: () => h }))
vi.mock('../../components/Layout', () => ({ usePendingActionsRefetch: () => h.count }))

const row = {
  database_name: 'orders', id: 71, status: 'pending', action_type: 'analyze_table',
  action_risk: 'safe', proposed_sql: 'ANALYZE orders', eligible: true,
}
const card = {
  database: 'orders', queue_id: 71, status: 'pending', action_type: 'analyze_table',
  risk: { tier: 'safe' }, title: 'Update statistics', targets: ['orders'],
  sql: row.proposed_sql, rollback: {}, card_hash: 'a'.repeat(64),
}
const page = (risk = 'safe', props = {}, patch = {}) => <PendingList database="orders"
  data={{ pending: [{ ...row, action_risk: risk }] }} refetch={h.refresh}
  cards={{ data: { cards: [{ ...card, risk: { tier: risk }, ...patch }] } }} {...props} />
const answer = body => new Response(JSON.stringify(body))
const reply = { ok: true, database: 'orders', queue_id: 71, status: 'approved', executed: true }
const click = async el => { await act(async () => fireEvent.click(el)) }
const approve = () => screen.getByTestId('approval-approve')
const posts = () => fetch.mock.calls.filter(([, init]) => init?.method === 'POST')
const table = () => screen.getByTestId('pending-view-table')

beforeEach(() => {
  vi.clearAllMocks()
  h.read.mockReturnValue({ data: { card, eligible: true } })
  vi.stubGlobal('fetch', vi.fn(async () => answer(reply)))
})
afterEach(() => vi.unstubAllGlobals())

it.each(['high', 'high_risk'])('requires the same phrase on click for %s', async risk => {
  render(page(risk))
  await click(approve())
  expect(posts()).toHaveLength(0)
  const dialog = within(screen.getByRole('dialog'))
  const button = dialog.getByRole('button', { name: 'Approve and run' })
  const statement = dialog.getByTestId('approval-key-confirm-sql')
  expect(statement).toBeVisible()
  expect(statement.querySelector('pre').textContent).toBe(row.proposed_sql)
  fireEvent.change(dialog.getByRole('textbox'), { target: { value: 'finance' } })
  expect(button).toBeDisabled()
  fireEvent.change(dialog.getByRole('textbox'), { target: { value: 'orders' } })
  await click(button)
  expect(posts()).toHaveLength(1)
  expect(posts()[0][0]).toBe('/api/v1/approvals/71/approve?database=orders')
  expect(JSON.parse(posts()[0][1].body)).toEqual({ card_hash: card.card_hash })
  expect(h.success).toHaveBeenCalledWith(expect.stringMatching(/executed/i))
})

it('drops an old phrase if the card changes while another operator is deciding', async () => {
  const ui = render(page('high'))
  await click(approve())
  const dialog = within(screen.getByRole('dialog'))
  const button = dialog.getByRole('button', { name: 'Approve and run' })
  fireEvent.change(dialog.getByRole('textbox'), { target: { value: 'orders' } })
  ui.rerender(page('high', {}, { card_hash: 'b'.repeat(64) }))
  await click(button)
  expect(posts()).toHaveLength(0)
  expect(screen.queryByRole('dialog')).toBeNull()
})

it.each([
  ['foreign database', { ...reply, database: 'billing' }],
  ['foreign queue item', { ...reply, queue_id: 72 }],
  ['contradiction', { ...reply, ok: false }],
  ['missing state', {}],
  ['explicit refusal to schedule', { ok: false, executed: false, status: 'scheduled' }],
  ['partial scheduling reply', { status: 'scheduled' }],
  ['started scheduling reply', { status: 'scheduled', executed: false, execution_started: true }],
])('keeps %s results unconfirmed even on an individual card', async (_, body) => {
  fetch.mockResolvedValue(answer(body))
  render(page())
  await click(approve())
  expect(h.success).not.toHaveBeenCalled()
  expect(h.error).toHaveBeenCalledWith(expect.stringMatching(/unconfirmed.*check/i))
  expect(posts()).toHaveLength(1)
})

it('keeps one decision across the table and card while waiting for the server', async () => {
  const pending = Promise.withResolvers()
  fetch.mockReturnValueOnce(pending.promise)
  render(page())
  fireEvent.click(approve())
  expect(table()).toBeDisabled()
  expect(screen.getByTestId('bulk-select-orders-71')).toBeDisabled()
  fireEvent.click(table())
  expect(screen.queryByTestId('approve-button')).toBeNull()
  expect(posts()).toHaveLength(1)
  await act(async () => pending.resolve(answer(reply)))
  expect(table()).toBeEnabled()
  expect(h.refresh).toHaveBeenCalledTimes(1)
})

it('does not announce an individual card result after changing scope', async () => {
  const pending = Promise.withResolvers()
  fetch.mockReturnValueOnce(pending.promise)
  const ui = render(page())
  fireEvent.click(approve())
  ui.rerender(page('safe', { database: 'billing', data: { pending: [] } }))
  await act(async () => pending.resolve(answer(reply)))
  expect(h.success).not.toHaveBeenCalled()
  expect(h.refresh).not.toHaveBeenCalled()
  expect(h.count).not.toHaveBeenCalled()
})

it('keeps a failed rejection unconfirmed', async () => {
  fetch.mockResolvedValue(answer({ ...reply, status: 'rejected' }))
  render(page())
  fireEvent.click(screen.getByTestId('approval-reject'))
  fireEvent.change(screen.getByTestId('approval-reject-reason'), { target: { value: 'defer' } })
  await click(screen.getByTestId('approval-reject-confirm'))
  expect(h.success).not.toHaveBeenCalled()
  expect(h.error).toHaveBeenCalledWith(expect.stringMatching(/unconfirmed.*check/i))
})

it('does not reuse an old receipt after an expanded snooze and navigation', async () => {
  const pending = Promise.withResolvers()
  fetch.mockReturnValueOnce(pending.promise)
  const ui = render(page())
  fireEvent.click(table())
  fireEvent.click(screen.getByLabelText('Expand row'))
  fireEvent.click(screen.getByTestId('approval-snooze'))
  fireEvent.click(screen.getByTestId('approval-snooze-confirm'))
  expect(screen.getByTestId('approve-button')).toBeDisabled()
  ui.rerender(page('safe', { queueFocus: '82' }))
  await act(async () => pending.resolve(answer({ ok: true, status: 'snoozed' })))
  expect(posts()).toHaveLength(1)
  expect(h.success).not.toHaveBeenCalled()
  expect(h.refresh).not.toHaveBeenCalled()
})

it.each([
  ['duplicate cards', { cards: { data: { cards: [card, { ...card, card_hash: 'b' }] } } }],
  ['unattributed request', { data: { pending: [{ ...row, database_name: undefined }] } }],
  ['contradictory database', { data: { pending: [{ ...row, database: 'other' }] } }],
  ['invalid risk', { data: { pending: [{ ...row, action_risk: 'mystery' }] } }],
  ['withdrawn request', { data: { pending: [{ ...row, status: 'expired' }] } }],
])('keeps the decision unavailable on %s even if the list contains a safe card', (_, props) => {
  render(page('safe', props))
  const approve = screen.queryByTestId('approval-approve') || screen.queryByTestId('approve-button')
  if (approve) {
    fireEvent.click(approve)
    expect(approve).toBeDisabled()
  }
  const reject = screen.queryByTestId('approval-reject') || screen.queryByTestId('reject-button')
  if (reject) expect(reject).toBeDisabled()
  expect(screen.queryByTestId('bulk-select-orders-71')).toBeNull()
  expect(posts()).toHaveLength(0)
})

it('uses fresh detail when the list cannot refresh', async () => {
  render(page('safe', { cards: { stale: true, data: { cards: [card] } } }))
  expect(screen.queryByTestId('approval-approve')).toBeNull()
  await click(screen.getByTestId('approve-button'))
  expect(h.read.mock.calls.map(([url]) => url)).toContain('/api/v1/approvals/71?database=orders')
  expect(screen.getByRole('dialog')).toBeVisible()
  expect(posts()).toHaveLength(0)
})

it.each([
  ['hypopg', 'planner estimate', 'runtime improvement has not been measured'],
  [undefined, 'method unavailable', 'not measured'],
])('qualifies estimates from %s before the user decides', (method, source, status) => {
  const predicted = { improvement_pct: 9.81, affected_queries: ['select 1'], method }
  render(page('safe', {}, { predicted_effect: predicted }))
  const section = screen.getByTestId('approval-predicted')
  expect(section).toHaveTextContent('9.8% estimated improvement on 1 query')
  expect(section).toHaveTextContent(source)
  expect(section).toHaveTextContent(status)
  expect(posts()).toHaveLength(0)
})
