import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { AgentActivity } from './AgentActivity'
import { activity, coder, frozenBot, response, stubAPI } from './testStub'

const path = `GET /api/v1/agents/${coder.id}/activity`
const otherPath = `GET /api/v1/agents/${frozenBot.id}/activity`
const from = '2026-12-17T14:00:00.000007Z'
const to = '2026-12-18T14:00:00.000007Z'
const at = '2026-12-18T13:12:30.030005Z'
const base = activity.items[0]
const entry = { ...base.queries[0], id_text: '9', at, task_id: 'ship-017' }
const db = { ...base, database_id: '12f311af-61d6-41c2-a34e-666676dc82ec', queries: [entry] }
const snapshot = { items: [db], principal_id: coder.id, from, to, gaps: [] }
const quiet = { ...db, sessions: [], queries: [], statements: [] }

const panel = () => screen.findByTestId('agent-activity-summary')
const retry = () => screen.getByRole('button', { name: 'Refresh activity' })
const error = () => screen.findByTestId('agent-activity-error')
const show = (data, names = ['orders']) => {
  const fetch = stubAPI({ [path]: () => response(200, data) })
  render(<AgentActivity agent={coder} databases={names} />)
  return fetch
}
const open = async () => {
  const link = await screen.findByText(/inspect .*evidence/i, { selector: 'summary' })
  fireEvent.click(link)
}

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('Read the agent’s evidence before deciding', () => {
  it('names the latest observed task across databases at microsecond precision', async () => {
    const billing = { ...quiet, database: 'billing', database_id: 'second',
      queries: [{ ...entry, at: '2026-12-18T13:12:30.030004Z', task_id: 'older' }] }
    const fetch = show({ ...snapshot, items: [billing, db] }, ['billing', 'orders'])
    const head = await panel()
    for (const value of [/orders/, /ship-017/, /blocked/i, /1 live session/, /sponsor/i]) {
      expect(head).toHaveTextContent(value)
    }
    expect(head).not.toHaveTextContent('older')
    await open()
    const item = screen.getByTestId('agent-activity-orders')
    expect(item).toHaveTextContent('4242')
    expect(item).toHaveTextContent(/cumulative/i)
    expect(item).toHaveTextContent(/cause/i)
    expect(item).toHaveTextContent('SELECT id FROM orders')
    expect(fetch).toHaveBeenCalledExactlyOnceWith(path.slice(4) + '?partial=1',
      expect.objectContaining({ cache: 'no-store', signal: expect.any(AbortSignal) }))
  })

  it('distinguishes failures from zero-row success', async () => {
    const executed = { ...entry, reason: '', verdict: 'execute', row_count: 0 }
    const failed = { ...executed, id: 10, id_text: '10', at: '2026-12-18T13:12:31Z',
      reason: 'sqlstate_57014', task_id: 'timed-out' }
    show({ ...snapshot, items: [{ ...db, queries: [failed, executed] }] })
    expect(await panel()).toHaveTextContent(/failed/i)
    expect(await panel()).not.toHaveTextContent(/succeeded|completed/i)
    await open()
    const list = screen.getByTestId('agent-activity-orders')
    expect(list).toHaveTextContent('sqlstate_57014')
    expect(list).toHaveTextContent(/0 rows/)
    expect(list).toHaveTextContent(/completed/i)
  })

  it('separates missing reads, sessions and evictions', async () => {
    const item = { ...db, queries: [], attribution: {
      complete: false, dropped: true, reason: 'dealloc_advanced' } }
    show({ ...snapshot, items: [item] })
    expect(await panel()).toHaveTextContent(/no audited/i)
    expect(await panel()).toHaveTextContent(/1 live session/i)
    expect(await panel()).toHaveTextContent(/incomplete/i)
    expect(await panel()).not.toHaveTextContent(/no activity|idle/i)
  })

  it('qualifies zero observations without declaring a whole fleet quiet', async () => {
    show({ ...snapshot, items: [quiet] })
    expect(await panel()).toHaveTextContent(/no audited/i)
    expect(await panel()).toHaveTextContent(/0 live sessions/)
    expect(await panel()).toHaveTextContent(/orders/)
    expect(await panel()).not.toHaveTextContent(/safe|no activity|incident resolved/i)
  })

  it('keeps unreadable, unbound and omitted databases beside a decision', async () => {
    const gaps = [{ database: 'fresh', reason: 'unbound' },
      { database: 'sales', reason: 'unavailable' }]
    show({ ...snapshot, gaps }, ['orders', 'fresh', 'sales', 'other'])
    const head = await panel()
    for (const part of [/ship-017/, /fresh/, /unbound/i, /sales/, /unavailable/i, /other/]) {
      expect(head).toHaveTextContent(part)
    }
    expect(head).toHaveTextContent(/partial/i)
  })
})

describe('Keep partial, missing and stale reads distinct', () => {
  it.each([
    ['no body', null],
    ['wrong principal', { ...snapshot, principal_id: frozenBot.id }],
    ['unreadable entries', { ...snapshot, items: {} }],
    ['duplicate database', { ...snapshot, items: [db, db] }],
    ['contradictory scope', { ...snapshot, gaps: [{ database: 'orders', reason: 'unbound' }] }],
    ['reversed interval', { ...snapshot, to: from }],
    ['broken time', { ...snapshot, from: '2026-11-31T09:12:00Z' }],
    ['broken coverage', { ...snapshot, gaps: [null] }],
  ])('refuses %s without showing another identity', async (_, value) => {
    show(value)
    expect(await error()).toHaveTextContent(/confirm|unavailable/i)
    expect(screen.queryByTestId('agent-activity-orders')).toBeNull()
    expect(screen.queryByText(/ship-017/)).toBeNull()
    expect(retry()).toBeEnabled()
  })

  it.each([
    ['missing session data', { sessions: null }],
    ['malformed query', { queries: [{ ...entry, reason: {} }] }],
    ['unrelated role', { sessions: [{ ...db.sessions[0], role: 'foreign' }] }],
    ['invalid elapsed time', { statements: [{ ...db.statements[0], calls: -1 }] }],
    ['unrecognized verdict', { queries: [{ ...entry, verdict: 'yes' }] }],
    ['id rounded without the exact text', { queries: [{ ...entry,
      id: 9007199254740992, id_text: undefined }] }],
    ['out of bounds', { queries: [{ ...entry, at: to }] }],
    ['duplicate id', { queries: [entry, entry] }],
    ['statement attribution', { attribution: { dropped: 'false' } }],
  ])('does not render malformed %s', async (_, patch) => {
    show({ ...snapshot, items: [{ ...db, ...patch }] })
    expect(await error()).toHaveTextContent(/confirm|unavailable/i)
    expect(screen.queryByTestId('agent-activity-orders')).toBeNull()
  })

  it('retains single-page evidence from a legacy server with a coverage warning', async () => {
    show(activity)
    expect(await panel()).toHaveTextContent(/unconfirmed/i)
    expect(await panel()).toHaveTextContent(/blocked/i)
    expect(screen.queryByText(/last 24 hours/i)).toBeNull()
  })

  it('names a missing binding without reporting complete coverage', async () => {
    show({ ...snapshot, items: [], gaps: [{ database: 'orders', reason: 'unbound' }] })
    expect(await screen.findByTestId('agent-activity-empty')).toHaveTextContent(/binding/i)
    expect(await panel()).toHaveTextContent(/orders/i)
    expect(await panel()).not.toHaveTextContent(/0 live|no activity/i)
  })

  it('hides old data on failure and can retry with a fresh snapshot', async () => {
    let calls = 0
    const read = () => ++calls === 2 ? response(503, { error: 'internal details' })
      : response(200, snapshot)
    stubAPI({ [path]: read })
    render(<AgentActivity agent={coder} />)
    expect(await panel()).toHaveTextContent('orders')
    fireEvent.click(retry())
    expect(await error()).not.toHaveTextContent(/internal details/)
    expect(screen.queryByText(/ship-017/)).toBeNull()
    fireEvent.click(retry())
    expect(await panel()).toHaveTextContent('orders')
    expect(calls).toBe(3)
  })

  it('ignores a late result for a previous identity', async () => {
    let accept
    const pending = new Promise(resolve => { accept = resolve })
    const fetch = stubAPI({ [path]: () => pending, [otherPath]: () => response(200,
      { ...snapshot, principal_id: frozenBot.id, items: [quiet] }) })
    const { rerender } = render(<AgentActivity agent={coder} />)
    rerender(<AgentActivity agent={frozenBot} />)
    expect(await panel()).toHaveTextContent(/no audited/i)
    await act(async () => accept(response(200, snapshot)))
    expect(screen.queryByText(/ship-017/)).toBeNull()
    expect(fetch.mock.calls[0][1].signal.aborted).toBe(true)
  })
})

describe('Older audit entries', () => {
  const cursor = '9007199254740993'
  const first = { ...db, next_cursor: cursor,
    queries: [{ ...entry, id: Number(cursor), id_text: cursor }] }
  const earlier = { ...entry, task_id: 'prior-011', id_text: '9007199254740994',
    id: Number('9007199254740994'), at: from }
  const next = { ...snapshot, items: [{ ...db, queries: [earlier] }] }
  const older = () => screen.getByRole('button', { name: /older.*orders/i })
  const start = async data => {
    const mock = stubAPI({ [path]: ({ url }) => url.searchParams.has('cursor')
      ? response(200, data) : response(200, { ...snapshot, items: [first] }) })
    render(<AgentActivity agent={coder} databases={['orders']} />)
    await open()
    return mock
  }

  it('continues a single database with an exact string, binding and interval', async () => {
    const mock = await start(next)
    const block = screen.getByTestId('agent-activity-orders')
    expect(block).toHaveTextContent(cursor)
    fireEvent.click(older())
    await waitFor(() => expect(block).toHaveTextContent('prior-011'))
    const u = new URL(mock.mock.calls[1][0], 'http://sage.test')
    expect(Object.fromEntries(u.searchParams)).toEqual({ database: 'orders', from, to, cursor })
    expect(block).toHaveTextContent('9007199254740994')
    expect(block).toHaveTextContent('ship-017')
    expect(screen.queryByRole('button', { name: /older.*orders/i })).toBeNull()
    expect(mock.mock.calls).toHaveLength(2)
  })

  it.each([
    ['wrong identity', { ...next, principal_id: frozenBot.id }],
    ['wrong alias', { ...next, items: [{ ...next.items[0], database: 'other' }] }],
    ['replaced binding', { ...next, items: [{ ...next.items[0], database_id: 'replacement' }] }],
    ['different interval', { ...next, to: at }],
    ['newer record', { ...next, items: [{ ...db, queries: [{ ...earlier, at }] }] }],
    ['cursor cycle', { ...next, items: [{ ...next.items[0], next_cursor: cursor }] }],
    ['no read', { ...next, items: [] }],
  ])('keeps current proof separate on %s', async (_, damaged) => {
    await start(damaged)
    fireEvent.click(older())
    expect(await screen.findByRole('alert')).toHaveTextContent(/refresh activity/i)
    expect(screen.queryByText(/prior-011/)).toBeNull()
    expect(await panel()).toHaveTextContent('ship-017')
  })
})

describe('Evidence under limited visibility', () => {
  it('shows session scope and audit time for an unnamed completed request', async () => {
    const q = { ...entry, reason: '', verdict: 'execute', task_id: undefined }
    show({ ...snapshot, items: [{ ...db, queries: [q] }] })
    const head = await panel()
    expect(head).toHaveTextContent(/completed/i)
    expect(head).toHaveTextContent(/request #9/i)
    expect(head).toHaveTextContent(/sponsor/i)
    expect(head).toHaveTextContent(/1 live session.*orders/i)
    expect(head).toHaveTextContent(/session.*cause/i)
    expect(head).toHaveTextContent(/as of/i)
  })

  it('explains classification and retains every missing name', async () => {
    const gaps = ['a', 'b', 'c', 'd'].map(database => ({ database, reason: 'unbound' }))
    show({ ...snapshot, gaps })
    expect(await panel()).toHaveTextContent(/classification/i)
    expect(await panel()).toHaveTextContent('d (unbound)')
    expect(await panel()).toHaveTextContent(/1 more gap/i)
  })

  it('gives an actionable refusal when a role changes', async () => {
    stubAPI({ [path]: () => response(403, { error: 'denied' }) })
    render(<AgentActivity agent={coder} />)
    expect(await error()).toHaveTextContent(/operator access/i)
    expect(screen.queryByText(/no activity/i)).toBeNull()
  })

  it('does not fetch earlier requests without a confirmed binding', async () => {
    const item = { ...db, database_id: undefined, next_cursor: '9' }
    const fetch = show({ ...snapshot, items: [item] })
    await open()
    expect(screen.getByRole('alert')).toHaveTextContent(/refresh activity/i)
    expect(screen.queryByRole('button', { name: /older/i })).toBeNull()
    expect(fetch).toHaveBeenCalledTimes(1)
  })
})

it('checks policy without guessing a classification for unrelated refusals', async () => {
  const item = { ...db, queries: [{ ...entry, reason: 'agent_rate_limit' }] }
  show({ ...snapshot, items: [item] })
  expect(await panel()).toHaveTextContent(/policy/i)
  expect(await panel()).not.toHaveTextContent(/classification/i)
})
