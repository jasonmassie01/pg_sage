import { expect, it } from 'vitest'
import { activityView, exactTime, visitResponse } from './inboxActivity'

const from = '2026-12-20T09:00:00.000000400Z'
const through = '2026-12-20T10:00:00.000000010Z'
const win = { firstVisit: false, from: Date.parse(from) }
const now = Date.parse('2026-12-20T10:00:06Z')
const base = {
  rows: [], outstanding: [], errors: [], partial: false, truncated: false,
  outstanding_truncated: false, coverage: { from, through, requested: 3, read: 3, missed: false },
}
function row(db = 'shop', id = '42') {
  return {
    database: db, action_id: Number(id), action_id_text: id, action_type: 'create_index',
    what: 'Create an index', executed_at: '2026-12-20T09:12:01Z',
    activity_at: '2026-12-20T09:13:01Z', activity_kind: 'verdict',
    decided_at: '2026-12-20T09:13:01Z', rollback_candidate: true, outstanding: false,
    rollback_state: 'available', verdict: 'improved',
  }
}
const read = patch => activityView({ data: { ...base, ...patch } }, 'all', win, from, now)

// Pure parsing. Concurrent response races and real coverage from the database are
// exercised by InboxActivity.test.jsx and the outcomes activity package tests.
it('preserves the PostgreSQL timestamp beyond milliseconds and respects offsets', () => {
  expect(exactTime('2026-12-20T11:00:00.000000011+01:00') - exactTime(through)).toBe(1n)
  expect(exactTime('2024-02-29T02:03:04-02:00')).toBe(exactTime('2024-02-29T04:03:04Z'))
  for (const value of [null, {}, '2026-11-01', '2026-11-01T00:00:01', '2026-11-31T00:00:00Z',
    '2026-12-20T10:00:00.0000000101Z', '2026-12-20T24:00:00Z']) {
    expect(exactTime(value)).toBeNull()
  }
})

it('never marks incompatible, absent or foreign scoped metadata', () => {
  const scope_id = 'a'.repeat(64)
  expect(visitResponse({ seen_at: null }, 'all', now).canMark).toBe(true)
  expect(visitResponse({ seen_at: from }, 'pay', now).canMark).toBe(false)
  expect(visitResponse({ seen_at: from, scope_id, database: 'pay' }, 'pay', now).canMark)
    .toBe(true)
  for (const data of [null, {}, { seen_at: 0 }, { seen_at: '2027-01-01T00:00:00Z' },
    { seen_at: from, database: 'other', scope_id }]) {
    const bad = visitResponse(data, 'pay', now)
    expect(bad.failed).toBe(true)
    expect(bad.canMark).toBe(false)
  }
})

it('keeps equal numeric IDs distinct within or across databases using their exact text', () => {
  const rows = [row('shop', '9007199254740992'), row('shop', '9007199254740993'),
    row('sales', '9007199254740992')]
  const v = read({ rows })
  expect(v.changes.map(r => [r.database, r.action_id])).toEqual([
    ['shop', '9007199254740992'], ['shop', '9007199254740993'], ['sales', '9007199254740992'],
  ])
  expect(v.gaps.partial).toBe(false)
  expect(v.cursor).toBe(through)
  expect(rows[0].action_id).toBe(9007199254740992)
})

it.each([
  { action_id: 3 }, { action_id_text: '0042' }, { action_id_text: '9223372036854775808' },
  { plan_id: 1, plan_id_text: '2' }, { finding_id: 9007199254740992 },
  { database: '' }, { activity_kind: 'confirmed' }, { activity_at: 'bad' },
  { rollback_candidate: 'false' }, { outstanding: null }, { verdict: 'ok' },
])('refuses a broken action or identity %j', patch => {
  const v = read({ rows: [{ ...row(), ...patch }] })
  expect(v.gaps.partial).toBe(true)
  expect(v.cursor).toBeNull()
  expect(v.changes).toEqual([])
})

it('never consumes an older horizon or a different window', () => {
  const early = { ...base.coverage, through: '2026-12-20T09:00:00.000000399Z' }
  expect(read({ coverage: early }).cursor).toBeNull()
  const wrong = { ...base.coverage, from: '2026-12-20T09:00:00.000000401Z' }
  expect(read({ coverage: wrong }).gaps.partial).toBe(true)
  expect(read({ coverage: { ...base.coverage, through: '2027-12-01T11:00:00Z' } }).cursor)
    .toBeNull()
})

it('prevents conflicting copies of one execution from hiding recovery work', () => {
  const unresolved = { ...row(), outstanding: true, verdict: 'regressed' }
  const v = read({ rows: [row()], outstanding: [unresolved] })
  expect(v.gaps.partial).toBe(true)
  expect(v.outstanding[0]?.verdict).toBe('regressed')
  expect(v.changes).toEqual([])
  expect(v.cursor).toBeNull()
})

function legacy(overrides) {
  return {
    database: 'carts', action_id: 17, action_type: 'create_index', what: 'Add an index',
    executed_at: '2026-12-20T08:00:00Z', verdict: 'regressed', rollback_state: 'available',
    measured: { metric: 'time_per_call', change_pct: 31 }, ...overrides,
  }
}

it.each([
  { verdict: 'regressed' }, { verdict: 'pending', rollback_state: 'rollback_failed' },
  { verdict: 'improved', rollback_state: 'rolling_back' },
])('keeps older execution-ledger warnings without creating a new visit or rollback %j',
  patch => {
    const older = legacy(patch)
    const newer = legacy({ database: 'carts_demo', executed_at: '2026-12-20T09:20:00Z',
      verdict: 'improved' })
    const data = { rows: [newer, older, older], errors: [], truncated: false }
    const v = activityView({ data }, 'all', win, from, now)
    expect(v.changes.map(r => r.database)).toEqual(['carts_demo'])
    expect(v.outstanding).toHaveLength(1)
    expect(v.outstanding[0]).toMatchObject({ database: 'carts', action_id: '17',
      outstanding: true, rollback_candidate: false })
    expect(v.cursor).toBeNull()
    expect(older.outstanding).toBeUndefined()
  })

it('leaves old verified, reversed and pending changes out of the legacy recovery list', () => {
  const rows = [legacy({ verdict: 'improved' }), legacy({ action_id: 18, verdict: 'pending' }),
    legacy({ action_id: 19, rollback_state: 'rolled_back' })]
  const v = activityView({ data: { rows, errors: [], truncated: false } }, 'all', win, from, now)
  expect(v.changes).toEqual([])
  expect(v.outstanding).toEqual([])
  expect(v.cursor).toBeNull()
})

it('does not call a blanket fleet label or a blank alias an exact database', () => {
  for (const db of ['all', ' ']) {
    const v = read({ rows: [row(db)] })
    expect(v.cursor).toBeNull()
    expect(v.changes).toEqual([])
    expect(v.gaps.partial).toBe(true)
  }
})

it('rejects an omitted or repeated event at the exclusive cursor', () => {
  for (const time of ['2026-12-20T09:00:00Z', from]) {
    const v = read({ rows: [{ ...row(), executed_at: '2026-12-20T08:30:00Z',
      activity_at: time, decided_at: time }] })
    expect(v.cursor).toBeNull()
    expect(v.gaps.partial).toBe(true)
    expect(v.changes).toEqual([])
  }
})

it('retains a known warning even when a contradictory duplicate follows it', () => {
  const one = row()
  const harm = { ...one, outstanding: true, verdict: 'regressed' }
  for (const rows of [[one, harm], [harm, one]]) {
    const v = read({ rows })
    expect(v.cursor).toBeNull()
    expect(v.outstanding[0].verdict).toBe('regressed')
    expect(v.changes.every(item => item.verdict === 'regressed')).toBe(true)
  }
})
