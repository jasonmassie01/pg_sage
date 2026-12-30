import { expect, it } from 'vitest'
import { consistentSettings } from './UpgradeSettingsCheck'

const action = 'Reset the escape_string_warning default on the source database, even if it is on.'
const title = 'Stored settings to fix before restore'
const reason = 'Stored settings can stop pg_upgrade during restore even if its check succeeds.'
const count = 'U6 ' + title + ' (1)'
const first = 'Resolve the blockers'
const gap = 'Verify U2 Extensions available on the target before upgrading.'
const practice = 'Upgrade a copy. Compare pg_column_compression on stored, non-NULL column values.'
const lock = 'The old max_locks_per_transaction value can leave less lock space than ' +
  'the PostgreSQL 19 default, so rehearse your peak workload on a copy.'
const warning = {
  name: 'escape_string_warning', source: 'database', object: 'storefront', setting: 'on',
  change: 'removed in PostgreSQL 19. Reset the setting even when its value is on.',
}
const file = {
  name: 'max_locks_per_transaction', source: 'configuration file', object: 'server', setting: '',
  change: 'Verify lock space with the planned server settings on a copy.',
}

function steps(detail, withLock) {
  return [
    ['resolve_blockers', first, detail],
    ['extension_path', 'Prepare extensions', 'No extensions beyond plpgsql.'],
    ['reindex_plan', 'Review sorting changes', 'No indexes to reindex.'],
    ['slot_plan', 'Review replication', 'No logical slots or subscriptions.'],
    ['rehearsal', 'Try the upgrade on a copy first', practice + (withLock ? ' ' + lock : '')],
    ['cutover', 'Cut over', 'Run pg_upgrade to PostgreSQL 19 in a window.'],
    ['post_upgrade', 'After the upgrade', 'Check optimizer statistics and ANALYZE each database.'],
  ].map(([step, title, detail], i) => ({
    order: i + 1, step, title, detail, owner: [2, 6].includes(i) ? 'pg_sage' : 'operator',
  }))
}

function plan({ major = 18, db = 'storefront', row, unknown = false, withLock = true } = {}) {
  const rows = [{ ...warning, ...row }]
  if (withLock) rows.push({ ...file })
  const blockers = {
    state: 'known', summary: '1 blocker', items: [{ check: 'U6', reason, title, total: 1 }],
  }
  if (unknown) {
    Object.assign(blockers, {
      state: 'unknown', reason: gap, unknown_checks: ['U2'],
      summary: 'Checks incomplete with 1 confirmed blocker',
    })
  }
  const detail = (unknown ? gap + ' Resolve ' : '') + count + '. ' + action
  return {
    requested_database: 'shop', database: db, method: 'pg_upgrade', source: { major },
    target: { major: 19 }, newest_major: 19, blockers, checklist: steps(detail, withLock),
    settings: { id: 'U6', status: 'block', title, reason, total: rows.length, rows },
  }
}

// No shared state. Actual rendering and reopening are checked in the native browser trial.
for (const major of [14, 15, 16, 17, 18]) {
  it('R0' + (major - 13) + ' accepts a database reset and lock practice on PG' + major, () => {
    expect(consistentSettings(plan({ major }))).toBe(true)
    expect(consistentSettings(plan({ major, unknown: true }))).toBe(true)
  })
}

it('R06 allows a quoted database and no lock row', () => {
  const row = { object: '"Shop ""East"""', setting: 'off' }
  expect(consistentSettings(plan({ db: 'Shop "East"', row, withLock: false }))).toBe(true)
})

it('R07 tells a quoted database from an inherited session observation', () => {
  const row = { object: '"current connection"', setting: 'yes' }
  expect(consistentSettings(plan({ db: 'current connection', row }))).toBe(true)
})

it('R08 still accepts the unannotated known and incomplete plans', () => {
  for (const unknown of [false, true]) {
    const result = plan({ unknown })
    result.checklist[0].detail = unknown ? gap + ' Resolve ' + count + '.' : count
    expect(consistentSettings(result)).toBe(true)
  }
})

it('R09 checks names containing non-ASCII characters and SQL keywords', () => {
  for (const db of ['市場', 'select']) {
    const row = { object: '"' + db + '"', setting: '0' }
    expect(consistentSettings(plan({ db, row }))).toBe(true)
  }
})

const wrongRow = [
  ['R10 another database', { object: 'shop' }],
  ['R11 a role', { source: 'role' }],
  ['R12 a routine', { source: 'routine' }],
  ['R13 a role in this database', { source: 'role in database' }],
  ['R14 a session observation', { object: 'current connection' }],
  ['R15 an unconfirmed value', { setting: '' }],
  ['R16 an impossible flag', { setting: 'only' }],
  ['R17 another parameter', { name: 'standard_conforming_strings', setting: 'off' }],
  ['R18 an empty subject', { object: '' }],
  ['R19 conflicting advice', { change: 'Keep this database setting in place.' }],
]
for (const [name, row] of wrongRow) {
  it(name + ' cannot justify a database reset', () => {
    expect(consistentSettings(plan({ row }))).toBe(false)
  })
}

const faults = [
  ['R20 missing database', p => { delete p.database }],
  ['R21 a different quoted name', p => {
    p.database = '"Example"'
    p.settings.rows[0].object = '"Example"'
  }],
  ['R22 missing U6', p => { delete p.settings }],
  ['R23 logical transfer', p => { p.method = 'logical' }],
  ['R24 unknown method', p => { delete p.method }],
  ['R25 wrong target', p => { p.target.major = 18 }],
  ['R26 too old', p => { p.source.major = 13 }],
  ['R27 current', p => { p.source.major = 19 }],
  ['R28 duplicate reset', p => { p.checklist[0].detail += ' ' + action }],
  ['R29 wrong ordering', p => { p.checklist[0].detail = action + ' ' + count }],
  ['R30 duplicate on another step', p => { p.checklist[5].detail += ' ' + action }],
  ['R31 reset in the wrong step only', p => {
    p.checklist[0].detail = count
    p.checklist[1].detail = action
  }],
  ['R32 reset in a title only', p => {
    p.checklist[0].detail = count
    p.checklist[1].title = action
  }],
  ['R33 conflicting claim', p => { p.checklist[0].detail += ' Or leave it.' }],
  ['R34 inexact reset', p => { p.checklist[0].detail = count + '. Reset this setting.' }],
  ['R35 absent inventory and summary', p => {
    delete p.settings
    p.blockers.items = []
    p.blockers.summary = 'no blockers found'
  }],
  ['R36 missing row', p => { p.settings.rows = null }],
  ['R37 database appears twice', p => {
    p.settings.rows.push({ ...warning })
    p.settings.total = 2
    p.blockers.items[0].total = 2
    p.checklist[0].detail = count.replace('(1)', '(2)') + '. ' + action
  }],
  ['R38 wrong owner', p => { p.checklist[0].owner = 'pg_sage' }],
  ['R39 wrong step title', p => { p.checklist[0].title = 'Do not change any setting' }],
]

for (const [name, alter] of faults) {
  it(name + ' is refused by the live page', () => {
    const result = plan({ withLock: false })
    alter(result)
    expect(consistentSettings(result)).toBe(false)
  })
}

it('R40 reads a null list like an omitted list for confirmed blockers', () => {
  const result = plan()
  result.blockers.unknown_checks = null
  expect(consistentSettings(result)).toBe(true)
})

it('R41 refuses an incomplete plan with a null list of missing checks', () => {
  const result = plan({ unknown: true })
  result.blockers.unknown_checks = null
  expect(consistentSettings(result)).toBe(false)
})

it('R42 refuses a string in place of a list of missing checks', () => {
  for (const unknown of [false, true]) {
    const result = plan({ unknown })
    result.blockers.unknown_checks = 'U2'
    expect(consistentSettings(result)).toBe(false)
  }
})

it('R43 refuses an incomplete plan with an omitted or empty list', () => {
  const result = plan({ unknown: true })
  delete result.blockers.unknown_checks
  expect(consistentSettings(result)).toBe(false)
  result.blockers.unknown_checks = []
  expect(consistentSettings(result)).toBe(false)
})
