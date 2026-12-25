import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { RollbackButton, RollbackDialog } from './RollbackControl'
import { ExecutedList } from './ExecutedList'

vi.mock('../../components/Toast', () => ({ useToast: () => ({ success: vi.fn() }) }))

const tag = 'b'.repeat(64)
const id = '9007199254740993'
const row = { id, database_name: 'orders', record_kind: 'executed', ledger_key: 'log:' + id,
  rollback_sql: 'DROP INDEX CONCURRENTLY orders_customer_id', rollback_review: tag,
  action_type: 'create_index', outcome: 'success', risk_tier: 'moderate',
  executed_at: '2026-12-21T01:00:00.123456Z' }
const receipt = { ok: true, status: 'rolled_back', action_id: id, database: 'orders' }

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function prompt(mock) {
  vi.stubGlobal('fetch', mock)
  const done = vi.fn()
  render(<RollbackDialog row={row} database="orders" riskTier="moderate"
    onClose={vi.fn()} onDone={done} />)
  fireEvent.change(screen.getByTestId('confirm-dialog-reason'), {
    target: { value: 'writes slowed' },
  })
  return { done, confirm: screen.getByTestId('confirm-dialog-confirm') }
}

it.each([
  { rollback_review: '' }, { rollback_review: null }, { rollback_review: 'a'.repeat(63) },
  { rollback_review: 'a'.repeat(65) }, { rollback_review: 'q'.repeat(64) },
  { ledger_key: 'log:1' }, { id: Number(id) }, { id: '0', ledger_key: 'log:0' },
  { database_name: 'all' }, { database_name: '' }, { database_name: 'x&database=b' },
  { rollback_sql: '  ' },
])('withholds a rollback with incomplete execution identity %j', patch => {
  const open = vi.fn()
  render(<RollbackButton row={{ ...row, ...patch }} onOpen={open} />)
  const button = screen.getByTestId('rollback-action-button')
  expect(button).toBeDisabled()
  expect(button).toHaveAccessibleDescription(/Refresh/)
  fireEvent.click(button)
  expect(open).not.toHaveBeenCalled()
})

it('confirms once for an exact bigint under the reviewed precondition', async () => {
  let finish
  const post = vi.fn(() => new Promise(resolve => { finish = resolve }))
  const { confirm, done } = prompt(post)
  fireEvent.click(confirm)
  fireEvent.click(confirm)
  expect(post.mock.calls).toHaveLength(1)
  const [url, init] = post.mock.calls[0]
  expect(url).toBe('/api/v1/actions/' + id + '/rollback?database=orders')
  expect(init.headers).toEqual({
    'Content-Type': 'application/json', 'X-Sage-Surface': 'history', 'If-Match': '"' + tag + '"',
  })
  expect(JSON.parse(init.body)).toEqual({ reason: 'writes slowed', record_kind: 'executed' })
  await act(async () => finish({ ok: true, status: 200, json: async () => receipt }))
  expect(done).toHaveBeenCalledExactlyOnceWith(row, 'writes slowed')
})

it.each([
  ['stale', 412, { error: 'Execution changed' }],
  ['lost request', 0, null], ['partial', 200, { ok: true }],
  ['wrong target', 200, { ...receipt, database: 'billing' }],
  ['wrong record', 200, { ...receipt, action_id: '9007199254740992' }],
  ['rounded', 200, { ...receipt, action_id: Number(id) }],
  ['pending', 202, receipt], ['unconfirmed', 200, { ...receipt, status: 'queued' }],
  ['ambiguous', 200, { ...receipt, ok: 'true' }], ['empty', 200, null],
])('retains the reason and prevents a blind retry for %s', async (_, status, body) => {
  const post = vi.fn(async () => {
    if (!status) throw new TypeError('Connection lost')
    return { ok: status < 400, status, json: async () => body }
  })
  const { done, confirm } = prompt(post)
  await act(async () => { fireEvent.click(confirm) })
  expect(screen.getByTestId('confirm-dialog-error')).toHaveTextContent(/ledger|refresh/i)
  expect(screen.getByTestId('confirm-dialog-reason')).toHaveValue('writes slowed')
  expect(confirm).toBeDisabled()
  expect(screen.getByTestId('confirm-dialog-cancel')).toBeEnabled()
  fireEvent.click(confirm)
  expect(post).toHaveBeenCalledTimes(1)
  expect(done).not.toHaveBeenCalled()
})

function list({ user = 5, role = 'admin', rows = [row], stale = false } = {}) {
  const paging = { rows, hasMore: false, total: rows.length }
  return <ExecutedList data={{ total: rows.length }} paging={paging}
    user={{ id: user, role }} database="orders" stale={stale} view="history"
    cases={[]} refetch={vi.fn()} />
}

it.each([
  { role: 'viewer' }, { user: 6 }, { rows: [] }, { stale: true },
  { rows: [{ ...row, rollback_review: 'c'.repeat(64) }] },
  { rows: [{ ...row, outcome: 'rolling_back' }] },
  { rows: [{ ...row, rollback_sql: 'DROP INDEX other' }] },
  { rows: [{ ...row, database_name: 'billing' }] },
])('revokes a pending History confirmation on a changed read %j', change => {
  const post = vi.fn()
  vi.stubGlobal('fetch', post)
  const view = render(list())
  fireEvent.click(screen.getAllByLabelText('Expand row')[0])
  fireEvent.click(screen.getByTestId('rollback-action-button'))
  expect(screen.getByRole('dialog')).toBeVisible()
  view.rerender(list(change))
  expect(screen.queryByRole('dialog')).toBeNull()
  view.rerender(list())
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(post).not.toHaveBeenCalled()
})

const scoped = { ...row, undo_available: true, run_state: 'done',
  label: 'Done', result_text: 'Measuring the effect.', index_target: '"public"."order_items"' }

it('offers one scoped Undo next to the table without expanding or executing on first click', () => {
  const post = vi.fn()
  vi.stubGlobal('fetch', post)
  const page = render(list({ rows: [scoped] }))
  const undo = screen.getByRole('button', { name: /^Undo:.*order_items/ })
  expect(undo.closest('tr')).toHaveTextContent(scoped.index_target)
  fireEvent.click(undo)
  expect(screen.getByRole('dialog')).toBeVisible()
  expect(screen.getByTestId('confirm-dialog-confirm')).toBeDisabled()
  expect(screen.getByTestId('confirm-dialog-sql')).toHaveTextContent(row.rollback_sql)
  expect(screen.queryByLabelText('Collapse row')).toBeNull()
  page.rerender(list({ rows: [{ ...scoped, index_target: '"public"."other"' }] }))
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(post).not.toHaveBeenCalled()
})

it.each([
  { rows: [scoped], role: 'viewer' }, { rows: [scoped], stale: true },
  { rows: [{ ...scoped, undo_available: false }] },
  { rows: [{ ...scoped, database_name: 'other' }] },
  { rows: [{ ...scoped, rollback_review: '' }] },
  { rows: [{ ...scoped, record_kind: 'queued' }] },
  { rows: [{ ...scoped, run_state: 'unknown' }] },
])('withholds the collapsed shortcut without a current review %j', state => {
  render(list(state))
  expect(screen.queryByRole('button', { name: /^Undo/ })).toBeNull()
})

it('shows the actual reversal statement and requires typing for elevated rollback risk', () => {
  const action = {
    ...row, rollback_sql: 'DROP INDEX orders_customer_id',
    rollback_risk: 'high', rollback_preview_sql: row.rollback_sql,
  }
  const view = render(list({ rows: [action] }))
  fireEvent.click(screen.getAllByLabelText('Expand row')[0])
  fireEvent.click(screen.getByTestId('rollback-action-button'))
  expect(screen.getByTestId('confirm-dialog-sql')).toHaveTextContent(row.rollback_sql)
  expect(screen.getByTestId('confirm-dialog-risk')).toHaveTextContent('High')
  const confirm = screen.getByTestId('confirm-dialog-confirm')
  fireEvent.change(screen.getByTestId('confirm-dialog-reason'), { target: { value: 'cost rose' } })
  expect(confirm).toBeDisabled()
  fireEvent.change(screen.getByTestId('confirm-dialog-phrase'), { target: { value: 'orders' } })
  expect(confirm).toBeEnabled()
  view.rerender(list({ rows: [{ ...action, rollback_preview_sql: 'DROP INDEX other' }] }))
  expect(screen.queryByRole('dialog')).toBeNull()
})

it.each(['failed', 'rejected', 'expired', 'unknown'])(
  'does not claim a %s attempt created an index or proved an effect', outcome => {
    const action = { ...row, outcome, measured_at: row.executed_at }
    render(list({ rows: [action] }))
    fireEvent.click(screen.getAllByLabelText('Expand row')[0])
    const table = screen.getByTestId('executed-actions-table')
    expect(table).not.toHaveTextContent(/Created index|Verified:/)
    expect(table).toHaveTextContent('Create index')
    expect(table).toHaveTextContent('Updated')
    expect(screen.queryByTestId('rollback-action-button')).toBeNull()
  })

it('keeps a long failure readable and distinguishes success from a measurement timestamp', () => {
  const action = { ...row, outcome: 'failed', measured_at: row.executed_at,
    rollback_reason: 'target missing ' + 'x'.repeat(95) }
  render(list({ rows: [action] }))
  expect(screen.getByTestId('executed-actions-table')).toHaveTextContent('target missing')
  fireEvent.click(screen.getAllByLabelText('Expand row')[0])
  expect(screen.getByText(action.rollback_reason)).toBeVisible()
  expect(screen.getByTestId('executed-actions-table')).not.toHaveTextContent('Verified:')
})

it('keeps an unfamiliar successful action identifiable without inventing a measurement', () => {
  render(list({ rows: [{ ...row, action_type: 'refresh_view' }] }))
  const table = screen.getByTestId('executed-actions-table')
  expect(table).toHaveTextContent('Refresh view')
  expect(table).toHaveTextContent('Success')
  expect(table).not.toHaveTextContent('Verified')
})
