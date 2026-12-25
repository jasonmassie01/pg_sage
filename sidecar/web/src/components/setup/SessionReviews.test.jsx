import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { HomePriorities } from './HomePriorities'
import { IssueReader } from '../../pages/cases/IssueReader'

const idle = {
  operation: 'terminate', pid: 45, app_name: 'shop_web', role: 'writer', waiting: 4,
  state: 'idle in transaction', database: 'shop', finding_id: 70, waiter_pid: 78,
  sql: 'SELECT pg_terminate_backend(45);', signal_generation: 'review-1', relation: 'orders',
  backend_start: '2026-12-22T10:00:00Z', query_start: '2026-12-22T10:58:00Z',
}
const migration = {
  ...idle, operation: 'cancel', app_name: 'upgrade', state: 'active', pid: 50,
  finding_id: 71, sql: 'SELECT pg_cancel_backend(50);', signal_generation: 'review-2',
}
const receipt = { ok: true, database: 'shop', action_log_id: 95 }
const admin = { role: 'admin' }
const operator = { role: 'operator' }

afterEach(() => vi.unstubAllGlobals())

function page(session_reviews) {
  return { state: 'act_now', total_issues: 0, cards: [], session_reviews }
}

function home(rows, refetch = vi.fn(), user = operator, stale = false) {
  return <HomePriorities query={{ data: page(rows), refetch, stale }}
    database="shop" databases={[{ name: 'shop' }]} user={user} />
}

function open(label = 'End that session') {
  fireEvent.click(screen.getByRole('button', { name: label }))
  const dialog = within(screen.getByRole('dialog'))
  const confirm = dialog.getByRole('button', { name: label })
  expect(confirm).toBeDisabled()
  const phrase = dialog.getByRole('textbox', { name: /Type shop to confirm/ })
  fireEvent.change(phrase, { target: { value: 'other' } })
  expect(confirm).toBeDisabled()
  fireEvent.change(phrase, { target: { value: 'shop' } })
  expect(confirm).toBeEnabled()
  return confirm
}

it.each([
  [idle, operator, 'End that session', /unsaved work/i],
  [migration, admin, 'Stop waiting change', /leaves the session open/i],
])('reviews the exact %j and sends one approved operation', async (target, user, label, risk) => {
  let resolve
  const send = vi.fn(() => new Promise(done => { resolve = done }))
  const refetch = vi.fn()
  vi.stubGlobal('fetch', send)
  render(home([target], refetch, user))
  expect(screen.getByText(/4 sessions are blocked/)).toBeVisible()
  const article = screen.getByRole('article')
  expect(article).toHaveTextContent('Session ' + target.pid)
  expect(article).not.toHaveTextContent('Session ' + target.waiter_pid)
  expect(article).toHaveTextContent(target.app_name)
  expect(article).toHaveTextContent(target.role)
  expect(article).toHaveTextContent(risk)
  const warning = target.operation === 'terminate' ? /open transaction/i : /retry the migration/i
  expect(article).toHaveTextContent(warning)
  expect(article).not.toHaveTextContent(target.sql)
  const confirm = open(label)
  const dialog = screen.getByRole('dialog')
  expect(dialog).toHaveTextContent(target.app_name)
  expect(dialog).toHaveTextContent(target.role)
  expect(dialog).toHaveTextContent(target.sql)
  expect(dialog).toHaveTextContent(risk)
  expect(dialog).toHaveTextContent(/cannot undo/i)
  expect(send).not.toHaveBeenCalled()
  fireEvent.click(confirm)
  fireEvent.click(confirm)
  expect(send).toHaveBeenCalledTimes(1)
  const [url, params] = send.mock.calls[0]
  expect(url).toBe('/api/v1/actions/execute')
  expect(params.method).toBe('POST')
  const { database, finding_id, signal_generation, sql } = target
  expect(JSON.parse(params.body)).toEqual({ database, finding_id, signal_generation, sql })
  resolve(Response.json(receipt))
  expect(await screen.findByRole('status')).toHaveTextContent(/check.*waiting/i)
  expect(refetch).toHaveBeenCalledTimes(1)
  expect(screen.queryByRole('button', { name: label })).toBeNull()
})

it('dismisses the high-risk dialog if the identified work changes during a refresh', () => {
  const send = vi.fn()
  vi.stubGlobal('fetch', send)
  const { rerender } = render(home([idle]))
  open()
  rerender(home([{ ...idle, signal_generation: 'changed' }]))
  expect(screen.queryByRole('dialog')).toBeNull()
  open()
  rerender(home([idle], vi.fn(), operator, true))
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(screen.queryByRole('button', { name: /End that session/ })).toBeNull()
  expect(send).not.toHaveBeenCalled()
})

it.each([null, {}, [], ...[
  { database: 'other' }, { database: 'all' }, { waiting: 0 }, { waiter_pid: idle.pid },
  { backend_start: '' }, { query_start: 'bad' }, { signal_generation: '' },
  { operation: 'cancel' }, { finding_id: -1 }, { pid: 1.2 }, { state: 'active' },
  { sql: idle.sql + ' SELECT 1;' }, { sql: migration.sql }, { app_name: {} },
].map(row => [{ ...idle, ...row }])].map(rows => ({ rows })))(
  'withholds an incomplete or mismatched review %j', ({ rows }) => {
  render(home(rows))
  expect(screen.queryByRole('button')).toBeNull()
  expect(screen.queryByText(/shop_web/)).toBeNull()
})

it('keeps signal evidence out of the viewer UI', () => {
  render(home([idle], vi.fn(), { role: 'viewer' }))
  expect(screen.queryByRole('button')).toBeNull()
  expect(screen.queryByText(/shop_web/)).toBeNull()
})

it.each([
  [409, { error: 'Session changed' }, /Session changed/],
  [200, { ...receipt, database: 'other' }, /could not confirm/i],
  [200, { ok: true }, /could not confirm/i],
])('blocks replay after stale or unconfirmed execution %s', async (status, body, text) => {
  const send = vi.fn(async () => Response.json(body, { status }))
  vi.stubGlobal('fetch', send)
  render(home([idle]))
  fireEvent.click(open())
  expect(await screen.findByRole('alert')).toHaveTextContent(text)
  expect(screen.queryByRole('button', { name: 'End that session' })).toBeNull()
  expect(send).toHaveBeenCalledTimes(1)
})

it('matches only the named issue and session, never a different database task', async () => {
  const id = 'finding:shop:lock_chain:lock:pid:45'
  const row = { ...idle, finding_id: 71 }
  const evidence = [{ detail: { signal_target: idle } }]
  const issue = {
    card: { database: 'shop', id, title: 'Work is waiting' },
    details: { database_name: 'shop', id, state: 'open', evidence, source_ids: ['70'] },
  }
  const mismatched = { ...idle, app_name: 'reused', query_start: '2026-12-22T10:55:00Z' }
  const send = vi.fn(async url => Response.json(url.startsWith('/api/v1/issue?')
    ? issue : page([row, migration, mismatched, idle])))
  vi.stubGlobal('fetch', send)
  render(<IssueReader user={admin} database="shop" id={id} />)
  expect(await screen.findByRole('button', { name: 'End that session' })).toBeVisible()
  expect(screen.queryByRole('button', { name: 'Stop waiting change' })).toBeNull()
  expect(screen.queryByText(/reused/)).toBeNull()
  expect(send.mock.calls[1][0]).toBe('/api/v1/home?database=shop')
})
