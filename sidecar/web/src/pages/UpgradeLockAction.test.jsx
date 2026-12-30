import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import { verified19 } from './upgradeEvidence.fixture'

const lock = 'max_locks_per_transaction'
const storedTitle = 'Stored settings to fix before restore'
const mixedTitle = 'Incompatible settings to review before upgrade'
const warningTitle = 'Settings and lock space on PostgreSQL 19'
const routineGap = 'Could not check routine defaults.'
const defaultsGap = 'Could not check role and database defaults.'
const fileGap = 'The active lock setting has no confirmed file entry. ' +
  'Check the settings planned for the next start.'
const practice = 'Upgrade a copy. Compare pg_column_compression on stored, non-NULL column values.'
const advice = 'The old ' + lock + ' value can leave less lock space than ' +
  'the PostgreSQL 19 default, so rehearse your peak workload on a copy.'
const alternative = 'With ' + lock + ' in place, verify lock space on a copy at peak load.'
const reset = 'Reset ' + lock + '.'
const clear = 'no blockers found'
const clean = /no (?:confirmed )?blockers|nothing found that blocks it/i
const rehearse = 'Rehearse the upgrade on a full copy.'

const file = {
  name: lock, setting: '', source: 'configuration file', object: 'server',
  change: 'Verify lock space with the planned server settings on a copy.',
}
const command = { ...file, setting: '64', source: 'command line' }
const role = {
  name: 'escape_string_warning', setting: 'on', source: 'role', object: 'worker',
  change: 'Remove this default before restore.',
}
const routine = { ...role, source: 'routine', object: 'public.submit()' }
const database = { ...role, source: 'database', object: 'storefront' }
const stale = {
  ...database, object: 'current connection', change: 'Repeat on a fresh connection.',
}
const session = {
  ...role, object: 'server', source: 'session', change: 'Verify the startup options.',
}
const startup = {
  name: 'io_workers', setting: '', source: 'configuration file', object: 'server',
  change: 'Review this setting before copying the configuration.',
}
const other = {
  check: 'U4', title: 'Data checksums', reason: 'Source checksum settings differ.', total: 1,
}

function settings(rows, confirmed, gap, title) {
  const status = confirmed ? 'block' : rows.length ? 'warn' : gap ? 'unknown' : 'pass'
  const notes = []
  if (confirmed) notes.push('Stored settings can stop pg_upgrade during restore.')
  if (rows.includes(startup)) notes.push('Copying the old configuration can prevent startup.')
  if (gap) notes.push(gap)
  if (!confirmed && rows.some(row => row.name === lock)) notes.push(advice)
  if (!notes.length) notes.push('No incompatible settings found.')
  return {
    id: 'U6', title, status, reason: notes.join(' '), total: rows.length, rows,
    ...(gap ? { incomplete: true } : {}),
    ...(gap === routineGap || gap === defaultsGap ? { sqlstate: '57014' } : {}),
  }
}

function section(check, confirmed, checksum, supportGap) {
  const items = checksum ? [{ ...other }] : []
  if (confirmed) {
    items.push({ check: 'U6', title: check.title, reason: check.reason, total: confirmed })
  }
  const missing = []
  if (check.incomplete) missing.push(['U6', check.title])
  if (supportGap) missing.push(['U7', 'Version support'])
  const count = items.length
  const plural = count === 1 ? 'blocker' : 'blockers'
  if (!missing.length) {
    return { state: 'known', items, summary: count ? count + ' ' + plural : clear }
  }
  return {
    state: 'unknown', items, unknown_checks: missing.map(([id]) => id),
    reason: 'Verify ' + missing.map(pair => pair.join(' ')).join(', ') + ' before upgrading.',
    summary: 'Checks incomplete' + (count ? ' with ' + count + ' confirmed ' + plural : ''),
  }
}

function firstStep(blockers) {
  const parts = blockers.items.map(item => item.check + ' ' + item.title + ' (' + item.total + ')')
  if (blockers.state === 'known') return parts.join('; ') || clear
  return blockers.reason + (parts.length ? ' Resolve ' + parts.join(', ') + '.' : '')
}

function steps(blockers, reminder) {
  return [
    ['resolve_blockers', 'Resolve the blockers', firstStep(blockers)],
    ['extension_path', 'Prepare extensions', 'No extensions beyond plpgsql.'],
    ['reindex_plan', 'Review sorting changes', 'No indexes to reindex.'],
    ['slot_plan', 'Review replication', 'No logical slots or subscriptions.'],
    ['rehearsal', 'Try the upgrade on a copy first', practice + (reminder ? ' ' + reminder : '')],
    ['cutover', 'Cut over', 'Run pg_upgrade to PostgreSQL 19 in a window.'],
    ['post_upgrade', 'After the upgrade', 'Check optimizer statistics and ANALYZE each database.'],
  ].map(([step, title, detail], i) => ({
    order: i + 1, step, title, detail, owner: [2, 6].includes(i) ? 'pg_sage' : 'operator',
  }))
}

// Explicit counts are independent of row classification. Capped samples use cappedPlan.
function plan({
  rows = [role, file, command], confirmed = 1, gap = routineGap,
  title = confirmed ? storedTitle : rows.some(row => row.name === lock) ? warningTitle : 'Settings',
  checksum = false, supportGap = false,
  reminder = rows.some(row => row.name === lock) ? advice : '',
} = {}) {
  const check = settings(rows, confirmed, gap, title)
  const blockers = section(check, confirmed, checksum, supportGap)
  const known = { state: 'known', items: [] }
  return {
    requested_database: 'shop', database: 'storefront', method: 'pg_upgrade',
    source: { major: 18, version_num: 180002 }, target: { major: 19 }, newest_major: 19,
    extension_path: known, slot_plan: known, collation_reindex: known, query_time_share: known,
    blockers, settings: check, checklist: steps(blockers, reminder),
  }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

function open() {
  const queue = []
  vi.stubGlobal('fetch', (url, init) => new Promise(resolve => {
    queue.push({ url, init, resolve })
  }))
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
  return async data => {
    expect(queue).toHaveLength(1)
    const { url, init, resolve } = queue.shift()
    expect(url).toBe('/api/v1/databases/shop/upgrade-brief?method=pg_upgrade')
    expect(init.method ?? 'GET').toBe('GET')
    expect(init.signal.aborted).toBe(false)
    await act(async () => { resolve(Response.json(data)) })
    expect(queue).toHaveLength(0)
  }
}

const group = name => screen.getByRole('heading', { name }).parentElement

function verifyEvidence(check) {
  if (check.status === 'pass') {
    expect(screen.getByText(check.reason)).toBeVisible()
    expect(screen.queryByRole('heading', { name: 'Settings to review' })).toBeNull()
    return
  }
  const panel = group('Settings to review')
  const rows = within(panel).queryAllByRole('listitem')
  expect(rows).toHaveLength(Math.min(50, check.total))
  if (check.total > 50) expect(panel).toHaveTextContent('50 of ' + check.total)
  check.rows.forEach((row, i) => {
    expect(rows[i]).toBeVisible()
    expect(within(rows[i]).getByText(row.object)).toBeVisible()
    expect(within(rows[i]).getByText(row.name)).toBeVisible()
    expect(rows[i]).toHaveTextContent(row.source)
    expect(rows[i]).toHaveTextContent(row.change)
    if (row.setting) expect(within(rows[i]).getByText(row.setting)).toBeVisible()
    else expect(rows[i]).not.toHaveTextContent('=')
  })
  if (check.incomplete) expect(panel).toHaveTextContent(/settings check is incomplete/i)
  if (check.status !== 'block') expect(panel).toHaveTextContent(check.reason)
}

function verifySteps(data, count) {
  const list = within(group('Steps')).getAllByRole('listitem')
  expect(list).toHaveLength(7)
  expect(list[0]).toHaveTextContent('Resolve the blockers · You')
  const first = data.checklist[0].detail
  expect(list[0]).toHaveTextContent(first === clear ? rehearse : first)
  const confirmed = data.blockers.items.find(item => item.check === 'U6')
  if (confirmed) {
    const token = 'U6 ' + confirmed.title + ' (' + confirmed.total + ')'
    expect(list[0].textContent.split(token)).toHaveLength(2)
  } else {
    expect(list[0]).not.toHaveTextContent(/U6 [^,.()]+\(\d+\)/)
  }
  if (data.blockers.items.some(item => item.check === 'U4')) {
    expect(list[0]).toHaveTextContent('U4 Data checksums (1)')
  }
  expect(list[4]).toHaveTextContent('Try the upgrade on a copy first · You')
  expect(list[4]).toHaveTextContent(practice)
  expect(list[4]).toHaveTextContent(data.checklist[4].detail)
  if (count) {
    expect(list[4]).toHaveTextContent(/peak workload on a copy|on a copy at peak load/)
    expect(list[4]).toHaveTextContent(/lock space/)
  }
  list.forEach((item, i) => {
    expect(item).toBeVisible()
    expect(item.textContent.split(lock)).toHaveLength(i === 4 ? count + 1 : 1)
  })
}

function visible(data, count) {
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.getByRole('combobox', { name: 'Target version' })).toHaveValue('19')
  const panel = group('What blocks it')
  const { items, unknown_checks: missing = [] } = data.blockers
  for (const item of items) {
    expect(within(panel).getByText(item.title)).toBeVisible()
    expect(panel).toHaveTextContent(item.reason)
  }
  for (const check of missing) {
    // A partial settings result can already have confirmed evidence.
    const partial = check === 'U6' && data.settings.incomplete && data.settings.total > 0
    const prefix = partial ? 'Incomplete: ' : 'Not checked: '
    expect(within(panel).getByText(prefix + check)).toBeVisible()
    if (partial) expect(panel).not.toHaveTextContent('Not checked: U6')
  }
  if (!items.some(item => item.check === 'U6')) {
    expect(within(panel).queryByText(storedTitle)).toBeNull()
    expect(within(panel).queryByText(mixedTitle)).toBeNull()
  }
  if (items.length || missing.length) {
    expect(document.body).not.toHaveTextContent(clean)
    expect(document.body).not.toHaveTextContent(rehearse)
  } else {
    expect(panel).toHaveTextContent('The checks for shop found no blockers.')
    expect(panel).not.toHaveTextContent(/incomplete|could not verify/i)
  }
  expect(panel).not.toHaveTextContent(lock)
  verifyEvidence(data.settings)
  verifySteps(data, count)
}

async function accepted({ evidence, ...options }, count = 1) {
  const data = { ...evidence, ...plan(options) }
  await open()(data)
  visible(data, count)
}

function refused() {
  expect(screen.getByRole('alert')).toHaveTextContent(/settings check does not match/i)
  expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled()
  for (const name of ['What blocks it', 'Settings to review', 'What needs care', 'Steps']) {
    expect(screen.queryByRole('heading', { name })).toBeNull()
  }
  expect(document.body).not.toHaveTextContent(clean)
  expect(document.body).not.toHaveTextContent(lock)
  expect(document.body).not.toHaveTextContent(/escape_string_warning|io_workers/)
  expect(document.body).not.toHaveTextContent('pg_column_compression')
}

async function rejected(data) {
  await open()(data)
  refused()
}

it('A00 shows both lock origins and one confirmed restore action despite the gap', async () => {
  await accepted({})
})

// Each mutation below changes exactly one field of A00. Keep the other evidence identical.
it.each([
  ['A01 assigns rehearsal to pg_sage', 4, 'owner', 'pg_sage'],
  ['A02 orders a reset instead of a rehearsal', 4, 'detail', reset],
  ['A03 counts both lock rows in the first step', 0, 'detail', firstStep(plan().blockers)
    .replace('(1)', '(3)')],
  ['A04 assigns blocker resolution to pg_sage', 0, 'owner', 'pg_sage'],
  ['A05 adds a second lock instruction to step one', 0, 'detail',
    firstStep(plan().blockers) + ' ' + reset],
])('%s', async (_name, index, key, value) => {
  const data = plan()
  expect(data.checklist[index][key]).not.toBe(value)
  data.checklist[index][key] = value
  await rejected(data)
})

it('A06 accepts another explicit peak load check with two confirmed actions', async () => {
  await accepted({ rows: [role, database, file, command], confirmed: 2, reminder: alternative })
})

it.each([
  ['A07 mere mention', 'Review ' + lock + '.'],
  ['A08 missing peak workload', 'Verify lock space on a copy with ' + lock + '.'],
  ['A09 negation', 'Do not verify lock space on a copy at peak load with ' + lock + '.'],
  ['A10 named reset followed by an unrelated check', reset + ' Check peak load on a copy.'],
  ['A11 null reminder', null],
  ['A12 empty reminder', ''],
])('%s', async (_name, detail) => {
  const data = plan()
  data.checklist[4].detail = detail === null ? null : practice + ' ' + detail
  await rejected(data)
})

it.each([
  ['A13 puts a second instruction in cutover', 5, 'detail', reset],
  ['A14 puts a second instruction in a step title', 1, 'title', reset],
  ['A15 loses the rehearsal owner', 4, 'owner', null],
  ['A16 loses the first step owner', 0, 'owner', ''],
  ['A17 misnumbers the rehearsal', 4, 'order', 6],
  ['A18 names a rehearsal twice', 5, 'step', 'rehearsal'],
  ['A19 clears the unresolved check', 0, 'detail', clear],
  ['A20 reports a count of zero', 0, 'detail', firstStep(plan().blockers).replace('(1)', '(0)')],
])('%s', async (_name, index, key, value) => {
  const data = plan()
  data.checklist[index][key] = value
  await rejected(data)
})

it('A21 rejects cutover before the rehearsal even with ascending step numbers', async () => {
  const data = plan()
  const [rehearse, cut] = data.checklist.slice(4, 6)
  data.checklist.splice(4, 2, { ...cut, order: 5 }, { ...rehearse, order: 6 })
  await rejected(data)
})

it('A22 accepts U4 and U6 together while U6 and U7 both need verification', async () => {
  await accepted({ checksum: true, supportGap: true })
})

it.each([
  ['A23 a matching U4 count cannot stand in for U6', 'U4 Data checksums (1)'],
  ['A24 two conflicting U6 counts', 'U4 Data checksums (1), U6 ' + storedTitle +
    ' (1), U6 ' + storedTitle + ' (3)'],
  ['A25 the unrelated count matches but the U6 count is wrong',
    'U4 Data checksums (1), U6 ' + storedTitle + ' (3)'],
  ['A26 the U6 count is right under the wrong title', 'U4 Data checksums (1), U6 Other (1)'],
])('%s', async (_name, action) => {
  const data = plan({ checksum: true, supportGap: true })
  data.checklist[0].detail = data.blockers.reason + ' Resolve ' + action + '.'
  await rejected(data)
})

it('A27 keeps U4 and a U7 gap when the lock check is complete', async () => {
  await accepted({ rows: [command], confirmed: 0, gap: '', checksum: true, supportGap: true })
})

it('A28 keeps U4 without adding a U6 action for stale evidence', async () => {
  await accepted({ rows: [stale, command], confirmed: 0, gap: defaultsGap, checksum: true })
})

it('A29 shows the missing file remedy with an active redacted lock observation', async () => {
  await accepted({ rows: [file], confirmed: 0, gap: fileGap })
})

it.each([
  ['M01 a pooled database default', stale],
  ['M02 a pooled role default', { ...stale, source: 'role' }],
  ['M03 a pooled per-database role default', { ...stale, source: 'role in database' }],
  ['M04 a session override', session],
])('%s remains visible without a restore action', async (_name, observation) => {
  await accepted({ rows: [observation, command], confirmed: 0, gap: defaultsGap })
})

it.each([
  ['M05 a pooled database default', stale],
  ['M06 a pooled role default', { ...stale, source: 'role' }],
  ['M07 a pooled per-database role default', { ...stale, source: 'role in database' }],
  ['M08 a session override', session],
])('%s cannot create a blocker even when both counts agree', async (_name, observation) => {
  await rejected(plan({ rows: [observation, command], confirmed: 1, gap: defaultsGap }))
})

it('M09 a routine can independently confirm a blocker during a defaults timeout', async () => {
  await accepted({ rows: [routine, file, stale, command], confirmed: 1, gap: defaultsGap })
})

it('M10 adding stale evidence to the routine count must fail', async () => {
  await rejected(plan({ rows: [routine, file, stale, command], confirmed: 2, gap: defaultsGap }))
})

it('M11 distinguishes a stored database default from the current session', async () => {
  await accepted({ rows: [database, file, session, command], confirmed: 1 })
})

it('M12 rejects adding a session override to the database count', async () => {
  await rejected(plan({ rows: [database, file, session, command], confirmed: 2 }))
})

it('M13 combines a stored risk and a startup risk under a neutral title', async () => {
  await accepted({ rows: [role, startup, command], confirmed: 2, gap: '', title: mixedTitle })
})

it('M14 rejects a restore-only label that counts a startup risk', async () => {
  await rejected(plan({ rows: [role, startup, command], confirmed: 2, gap: '' }))
})

it('M15 retains two confirmed issues and excludes the session and both lock origins', async () => {
  await accepted({ rows: [role, startup, file, session, command], confirmed: 2, title: mixedTitle })
})

it('M16 rejects omitting the confirmed startup issue from a mixed count', async () => {
  await rejected(plan({ rows: [role, startup, command], confirmed: 1, title: mixedTitle }))
})

it('M17 startup with a session observation stays advisory', async () => {
  await accepted({ rows: [startup, session, command], confirmed: 0 })
})

it('M18 rejects escalating startup and session observations to a blocker', async () => {
  await rejected(plan({ rows: [startup, session, command], confirmed: 1, title: mixedTitle }))
})

it('M19 keeps the stale observation and gap even without lock evidence', async () => {
  await accepted({ rows: [stale], confirmed: 0, gap: defaultsGap }, 0)
})

it('M20 rejects a stale-only blocker independently of lock evidence', async () => {
  await rejected(plan({ rows: [stale], confirmed: 1, gap: defaultsGap }))
})

it('M21 rejects losing U6 from the unknown checks while U7 remains', async () => {
  const data = plan({ supportGap: true })
  data.blockers.unknown_checks = ['U7']
  await rejected(data)
})

it('M22 rejects dropping a confirmed default from the action entirely', async () => {
  await rejected(plan({ rows: [role, command], confirmed: 0 }))
})

it('M23 rejects a stale observation without the required evidence gap', async () => {
  await rejected(plan({ rows: [stale, command], confirmed: 0, gap: '' }))
})

it('M24 rejects dropping verification from a partial first step', async () => {
  const data = plan()
  data.checklist[0].detail = 'U6 ' + storedTitle + ' (1)'
  await rejected(data)
})

it('C01 shows a complete warning with one rehearsal and no blockers', async () => {
  await accepted({ evidence: verified19, rows: [file, command], confirmed: 0, gap: '' })
})

it('C02 shows a clean check with no advisory', async () => {
  await accepted({ evidence: verified19, rows: [], confirmed: 0, gap: '' }, 0)
})

it('C03 keeps a complete restore action without lock advice', async () => {
  await accepted({ rows: [role], gap: '' }, 0)
})

it('C04 shows an empty partial result without an all-clear', async () => {
  await accepted({ rows: [], confirmed: 0 }, 0)
})

it('C05 rejects a lock action outside rehearsal with no lock evidence', async () => {
  const data = plan({ rows: [role], gap: '' })
  data.checklist[0].detail += ' ' + reset
  await rejected(data)
})

it('C06 retry discards the bad instruction and renders only the corrected briefing', async () => {
  const reply = open()
  const broken = plan()
  broken.checklist[4].detail = reset
  await reply(broken)
  refused()
  fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.queryByRole('heading', { name: 'Steps' })).toBeNull()
  const corrected = { ...verified19, ...plan({ rows: [file], confirmed: 0, gap: '' }) }
  await reply(corrected)
  visible(corrected, 1)
  expect(document.body).not.toHaveTextContent(reset)
  expect(document.body).not.toHaveTextContent('escape_string_warning')
})

// 47 visible routine defaults, two lock sources, one stale session and one unseen row.
function cappedPlan(confirmed) {
  const defaults = Array.from({ length: 47 }, (_, i) => ({
    ...routine, object: 'public.submit_' + i + '()',
  }))
  const rows = [defaults[0], file, command, stale, ...defaults.slice(1)]
  const data = plan({ rows, confirmed, gap: defaultsGap })
  data.settings.total = 51
  return data
}

it('B01 keeps the extra confirmed routine beyond the visible 50 rows', async () => {
  const data = cappedPlan(48)
  await open()(data)
  visible(data, 1)
  expect(group('Steps')).toHaveTextContent('U6 ' + storedTitle + ' (48)')
})

it.each([
  ['B02 silently dropping a visible routine', 46],
  ['B03 counting the stale session even with a full sample', 49],
])('%s is impossible even allowing for the unseen row', async (_name, confirmed) => {
  await rejected(cappedPlan(confirmed))
})
