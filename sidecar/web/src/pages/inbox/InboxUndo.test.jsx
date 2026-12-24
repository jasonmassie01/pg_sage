import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { SinceLastVisit } from './SinceLastVisit'

const toast = vi.hoisted(() => ({ success: vi.fn() }))
vi.mock('../../components/Toast', () => ({ useToast: () => toast }))

const id = '9007199254740993'
const when = '2026-12-20T05:20:00.123456Z'
const action = `/api/v1/actions/${id}`
const sql = 'DROP INDEX CONCURRENTLY idx_c'
const reason = 'Latency regressed after the change'
const row = {
  database: 'orders', action_id: id, action_id_text: id, action_type: 'create_index',
  finding_id: '42', finding_id_text: '42', executed_at: when,
  rollback_state: 'available', rollback_candidate: true, what: 'Index created',
  outstanding: true, verdict: 'regressed', reason: 'Recovery needs review.',
}
const detail = {
  rollback_review: 'b'.repeat(64),
  id, database_name: 'orders', action_type: row.action_type, record_kind: 'executed',
  ledger_key: `log:${id}`, executed_at: when, executed_at_utc: when, finding_id: '42',
  outcome: 'success', rollback_sql: sql, action_risk: 'moderate',
}
const receipt = { ok: true, status: 'rolled_back', action_id: id, database: 'orders' }
const refetch = vi.fn()
const query = { refetch, loading: false, stale: false, error: null }
const component = (props = {}) => <SinceLastVisit database="orders" changes={[row]}
  outstanding={[row]} query={query} canUndo {...props} />
const undo = () => screen.queryByRole('button', { name: 'Undo' })
const dialog = () => screen.queryByRole('dialog')
const json = (body, status = 200) => ({
  status, ok: status === 200, json: async () => body, text: async () => JSON.stringify(body),
})
const request = vi.fn()
const posts = () => request.mock.calls.filter(([, init]) => init?.method === 'POST')
const enter = (id, value) => fireEvent.change(screen.getByTestId(`confirm-dialog-${id}`),
  { target: { value } })

beforeEach(() => {
  vi.clearAllMocks()
  request.mockReset().mockResolvedValue(json(detail))
  vi.stubGlobal('fetch', request)
})

afterEach(() => vi.unstubAllGlobals())

it('cancels a real pending signal without an error or a reversal', async () => {
  request.mockImplementationOnce((_, { signal }) => new Promise((resolve, reject) => {
    signal.addEventListener('abort', () => reject(new DOMException('Cancelled', 'AbortError')))
  }))
  render(component())
  fireEvent.click(undo())
  const cancel = screen.getByRole('button', { name: 'Cancel' })
  await act(async () => { fireEvent.click(cancel) })
  expect(screen.queryByRole('alert')).toBeNull()
  expect(request.mock.calls[0][1].signal.aborted).toBe(true)
  expect(undo()).toBeEnabled()
  expect(posts()).toHaveLength(0)
})

it('loads only on request and confirms the original action once', async () => {
  request.mockResolvedValueOnce(json(detail))
    .mockResolvedValueOnce(json({ ...receipt }))
  const view = render(component())
  expect(request).not.toHaveBeenCalled()
  fireEvent.click(undo())
  const modal = await screen.findByRole('dialog', { name: `Roll back action ${id}` })
  expect(request.mock.calls.map(([url]) => url)).toEqual([action + '?database=orders'])
  expect(within(modal).getByTestId('confirm-dialog-sql')).toHaveTextContent(sql)
  expect(within(modal).getByTestId('confirm-dialog-database')).toHaveTextContent('orders')
  const confirm = within(modal).getByTestId('confirm-dialog-confirm')
  enter('reason', 'x ')
  expect(confirm).toBeDisabled()
  enter('reason', `  ${reason}  `)
  expect(posts()).toHaveLength(0)
  await act(async () => { fireEvent.click(confirm) })
  expect(posts()).toHaveLength(1)
  const [url, init] = posts()[0]
  expect(url).toBe(action + '/rollback?database=orders')
  expect(init.headers['If-Match']).toBe('"' + 'b'.repeat(64) + '"')
  expect(init.headers['X-Sage-Surface']).toBe('inbox')
  expect(JSON.parse(init.body)).toEqual({ record_kind: 'executed', reason })
  expect(refetch).toHaveBeenCalledTimes(1)
  expect(dialog()).toBeNull()
  expect(undo()).toBeNull()
  const reversed = { ...row, outstanding: false, rollback_state: 'rolled_back' }
  view.rerender(component({ outstanding: [], changes: [reversed] }))
  expect(screen.getByTestId(`inbox-change-orders-${id}`))
    .toHaveTextContent(`Rolled back: ${reason}`)
  const replacement = { ...reversed, executed_at: '2026-12-20T05:20:00.123457Z' }
  view.rerender(component({ outstanding: [], changes: [replacement] }))
  expect(screen.queryByText(reason, { exact: false })).toBeNull()
})

it('requires the high-risk phrase and lets a human cancel without executing', async () => {
  request.mockResolvedValue(json({ ...detail, action_risk: 'high' }))
  render(component())
  fireEvent.click(undo())
  const modal = await screen.findByRole('dialog')
  enter('reason', reason)
  const confirm = within(modal).getByTestId('confirm-dialog-confirm')
  enter('phrase', 'other')
  expect(confirm).toBeDisabled()
  enter('phrase', 'orders')
  expect(confirm).toBeEnabled()
  fireEvent.click(screen.getByTestId('confirm-dialog-cancel'))
  expect(dialog()).toBeNull()
  expect(posts()).toHaveLength(0)
  expect(refetch).not.toHaveBeenCalled()
})

it('does not invent a low risk when the action has no recorded risk', async () => {
  request.mockResolvedValue(json({ ...detail, action_risk: undefined }))
  render(component())
  fireEvent.click(undo())
  await screen.findByRole('dialog')
  enter('reason', reason)
  expect(screen.getByTestId('confirm-dialog-confirm')).toBeDisabled()
  expect(screen.getByTestId('confirm-dialog-phrase')).toBeVisible()
  expect(posts()).toHaveLength(0)
})

it.each([
  ['viewer', { canUndo: false }],
  ['stale', { query: { ...query, stale: true } }],
  ['loading', { query: { ...query, loading: true } }],
  ['failed', { query: { ...query, error: 'offline' } }],
  ['partial', { gaps: { partial: true, failed: [], cut: true } }],
  ['different database', { database: 'other' }],
])('hides Undo on %s', (_, props) => {
  render(component(props))
  expect(undo()).toBeNull()
  expect(request).not.toHaveBeenCalled()
})

it.each([
  ['flag absent', { rollback_candidate: undefined }],
  ['candidate declined', { rollback_candidate: false }],
  ['candidate string', { rollback_candidate: 'true' }],
  ['rolling back', { rollback_state: 'rolling_back' }],
  ['withheld', { rollback_state: 'rollback_withheld' }],
  ['failed recovery', { rollback_state: 'rollback_failed' }],
  ['already recovered', { recovered_at: when }],
  ['ambiguous action', { action_id_text: '17' }],
  ['missing exact ID', { action_id_text: undefined }],
  ['unsafe JavaScript number', { action_id: Number(id) }],
  ['out of range', { action_id: '9223372036854775808', action_id_text: '9223372036854775808' }],
  ['mixed finding', { finding_id_text: '43' }],
  ['no timestamp', { executed_at: '' }],
  ['invalid timestamp', { executed_at: 'n/a' }],
  ['missing action type', { action_type: undefined }],
  ['aggregate identity', { database: 'all' }],
  ['missing database', { database: undefined }],
])('does not trust a row with %s', (_, patch) => {
  render(component({ database: 'all', changes: [{ ...row, ...patch }], outstanding: [] }))
  expect(undo()).toBeNull()
  expect(request).not.toHaveBeenCalled()
})

it.each([
  ['wrong database', { database_name: 'other' }],
  ['no database', { database_name: undefined }],
  ['another database alias', { database: 'other' }],
  ['wrong action ID', { id: '8' }],
  ['no ID', { id: undefined }],
  ['rounded ID', { id: Number(id) }],
  ['queue collision', { record_kind: 'queued' }],
  ['no record kind', { record_kind: undefined }],
  ['wrong ledger', { ledger_key: 'log:8' }],
  ['different action type', { action_type: 'drop_index' }],
  ['different finding', { finding_id: '2' }],
  ['microsecond difference', { executed_at_utc: '2026-12-20T05:20:00.123457Z' }],
  ['different original timestamp', { executed_at: '2026-12-20T05:20:00.123457Z' }],
  ['missing timestamp', { executed_at_utc: undefined, executed_at: undefined }],
  ['empty reversal preview', { rollback_preview_sql: ' ' }],
  ['malformed reversal preview', { rollback_preview_sql: 4 }],
  ['no server review', { rollback_review: null }],
  ['malformed server review', { rollback_review: 'x' }],
  ['no reversal', { rollback_sql: undefined }],
  ['empty reversal', { rollback_sql: '  ' }],
  ['not text', { rollback_sql: ['unsafe'] }],
  ['no outcome', { outcome: undefined }],
  ['already reversed', { outcome: 'rolled_back' }],
  ['interrupted', { outcome: 'interrupted' }],
  ['reversal failed elsewhere', { outcome: 'rollback_failed' }],
])('refuses detail with %s instead of rewriting its identity', async (_, patch) => {
  request.mockResolvedValue(json({ ...detail, ...patch }))
  render(component())
  await act(async () => { fireEvent.click(undo()) })
  expect(dialog()).toBeNull()
  expect(screen.getByRole('alert')).toHaveTextContent(/refresh|reload/i)
  expect(screen.queryByText(sql, { exact: false })).toBeNull()
  expect(posts()).toHaveLength(0)
})

it('accepts an equivalent offset time and shows a failed confirmation', async () => {
  request.mockResolvedValueOnce(json({ ...detail,
    executed_at: '2026-12-20T11:05:00.123456+05:45', outcome: 'monitoring' }))
    .mockResolvedValueOnce(json({ error: 'Policy changed' }, 409))
  render(component())
  fireEvent.click(undo())
  const modal = await screen.findByRole('dialog')
  enter('reason', reason)
  await act(async () => { fireEvent.click(within(modal).getByTestId('confirm-dialog-confirm')) })
  expect(within(modal).getByRole('alert')).toHaveTextContent('Policy changed')
  expect(posts()).toHaveLength(1)
  expect(toast.success).not.toHaveBeenCalled()
  expect(refetch).not.toHaveBeenCalled()
})

it('keeps the action link on a failed read without leaking a server detail', async () => {
  request.mockResolvedValue(json({ error: 'PRIVATE' }, 404))
  render(component())
  fireEvent.click(undo())
  const err = await screen.findByRole('alert')
  expect(err).toHaveTextContent(id)
  expect(err).not.toHaveTextContent('PRIVATE')
  expect(screen.getByRole('link', { name: /Open action/ })).toBeVisible()
  expect(dialog()).toBeNull()
  expect(posts()).toHaveLength(0)
})

it.each([
  ['role downgraded', { canUndo: false }],
  ['database switched', { database: 'other' }],
  ['eligibility revoked', { changes: [{ ...row, rollback_candidate: false }], outstanding: [] }],
  ['row removed', { changes: [], outstanding: [] }],
  ['refresh failed', { query: { ...query, error: 'failed' } }],
  ['action replaced', { changes: [{ ...row, executed_at: '2026-12-21T11:00:00Z' }],
    outstanding: [] }],
])('discards and aborts a delayed response when %s, even after returning', async (_, patch) => {
  let finish
  request.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
  const view = render(component())
  fireEvent.click(undo())
  const signal = request.mock.calls[0][1]?.signal
  view.rerender(component(patch))
  view.rerender(component())
  await act(async () => { finish(json(detail)) })
  expect(signal?.aborted).toBe(true)
  expect(dialog()).toBeNull()
  expect(posts()).toHaveLength(0)
  expect(undo()).toBeEnabled()
})

it('prevents duplicate opens and never posts on a stale, previously valid dialog', async () => {
  let finish
  request.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
  const view = render(component())
  const button = undo()
  fireEvent.click(button)
  fireEvent.click(button)
  expect(request).toHaveBeenCalledTimes(1)
  await act(async () => { finish(json(detail)) })
  enter('reason', reason)
  expect(screen.getByTestId('confirm-dialog-confirm')).toBeEnabled()
  view.rerender(component({ query: { stale: true } }))
  expect(dialog()).toBeNull()
  view.rerender(component())
  expect(dialog()).toBeNull()
  expect(undo()).toBeEnabled()
  expect(posts()).toHaveLength(0)
})

it('keeps a late confirmed response in its original role and scope', async () => {
  let finish
  request.mockResolvedValueOnce(json(detail))
    .mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
  const view = render(component())
  fireEvent.click(undo())
  await screen.findByRole('dialog')
  enter('reason', reason)
  const confirm = screen.getByTestId('confirm-dialog-confirm')
  fireEvent.click(confirm)
  fireEvent.click(confirm)
  expect(posts()).toHaveLength(1)
  view.rerender(component({ canUndo: false }))
  await act(async () => { finish(json({ ...receipt })) })
  expect(toast.success).not.toHaveBeenCalled()
  expect(refetch).not.toHaveBeenCalled()
  expect(dialog()).toBeNull()
  expect(undo()).toBeNull()
})

it('keeps the higher risk of the rollback and the reviewed execution SQL', async () => {
  request.mockResolvedValue(json({ ...detail, action_risk: 'safe', rollback_risk: 'high',
    rollback_sql: 'DROP INDEX idx_c', rollback_preview_sql: sql }))
  render(component())
  fireEvent.click(undo())
  const modal = await screen.findByRole('dialog')
  expect(within(modal).getByTestId('confirm-dialog-sql')).toHaveTextContent(sql)
  expect(within(modal).getByTestId('confirm-dialog-risk')).toHaveTextContent('High')
  expect(within(modal).getByTestId('confirm-dialog-phrase')).toBeEnabled()
  expect(posts()).toHaveLength(0)
})

it('explains a withheld statement without exposing an unconfirmed reversal', async () => {
  request.mockResolvedValue(json({ ...detail, rollback_review: undefined,
    rollback_unavailable: 'This rollback requires a schema-qualified target.' }))
  render(component())
  fireEvent.click(undo())
  expect(await screen.findByRole('alert')).toHaveTextContent(/schema-qualified target/)
  expect(dialog()).toBeNull()
  expect(posts()).toHaveLength(0)
})
