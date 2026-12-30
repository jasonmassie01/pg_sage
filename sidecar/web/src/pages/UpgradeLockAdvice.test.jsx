import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import { verified19 } from './upgradeEvidence.fixture'

const lock = 'max_locks_per_transaction'
const file = { source: 'configuration file', setting: '' }
const command = { source: 'command line', setting: '96' }
const physical = 'pg_upgrade'
const clear = 'no blockers found'
const rehearse = 'Rehearse the upgrade on a full copy.'
const title = 'Stored settings to fix before restore'
const restore = 'Remove or replace escape_string_warning before pg_upgrade restores the defaults.'
const warning = 'The old ' + lock + ' may leave less lock space on PostgreSQL 19.'
const gapText = 'Could not check routine defaults.'
const practice = 'Upgrade a copy and compare pg_column_compression on stored values.'
const capacity = ' If retaining ' + lock + ', test lock capacity under peak workload on the copy.'
const alternative = ' With ' + lock + ' in place, verify lock space on a copy at peak load.'

function lockRow(origin) {
  return {
    name: lock, object: 'server', change: 'Verify lock capacity on a copy.', ...origin,
  }
}

function stored(index) {
  return {
    name: 'escape_string_warning', setting: 'on', source: 'role', object: 'worker_' + index,
    change: 'Reset this stored default before upgrading.',
  }
}

function settings(locks, risks, gap) {
  const total = risks + locks.length
  const rows = Array.from({ length: Math.min(50, total) - locks.length }, (_, i) => stored(i))
  rows.splice(risks ? 1 : 0, 0, ...locks.map(lockRow))
  return {
    id: 'U6', title: risks ? title : 'Review server lock space', total, rows,
    status: risks ? 'block' : 'warn',
    reason: (risks ? restore : warning) + (gap ? ' ' + gapText : ''),
    ...(gap ? { incomplete: true, sqlstate: '57014' } : {}),
  }
}

function blockers(check, risks, gap) {
  const items = risks ? [{ check: 'U6', title, total: risks, reason: check.reason }] : []
  if (!gap) return { state: 'known', summary: risks ? '1 blocker' : clear, items }
  return {
    state: 'unknown', reason: 'Verify U6 before upgrading.', items, unknown_checks: ['U6'],
    summary: 'Checks incomplete' + (risks ? ' with 1 confirmed blocker' : ''),
  }
}

function steps(section, rehearsal, method, target) {
  const item = section.items[0]
  const issue = item ? 'U6 ' + item.title + ' (' + item.total + ')' : clear
  const first = section.state === 'known' ? issue :
    section.reason + (item ? ' Resolve ' + issue + '.' : '')
  return [
    ['resolve_blockers', 'Resolve the blockers', first],
    ['extension_path', 'Prepare extensions', 'No extensions beyond plpgsql.'],
    ['reindex_plan', 'Review sorting changes', 'No indexes to reindex.'],
    ['slot_plan', 'Review replication', 'No logical slots or subscriptions.'],
    ['rehearsal', 'Try the upgrade on a copy first', practice + rehearsal],
    ['cutover', 'Cut over', 'Run ' + method + ' to PostgreSQL ' + target + ' in a window.'],
    ['post_upgrade', 'After the upgrade', 'Check optimizer statistics and ANALYZE each database.'],
  ].map(([step, label, detail], i) => ({
    order: i + 1, step, title: label, detail, owner: [2, 6].includes(i) ? 'pg_sage' : 'operator',
  }))
}

// Only the HTTP fields used by the live page. No extra signal for the lock row count.
function plan({
  major = 18, target = 19, method = physical, locks = [file], risks = 0, gap = false,
  rehearsal = locks.length ? capacity : '',
} = {}) {
  const known = { state: 'known', items: [] }
  const check = settings(locks, risks, gap)
  const section = blockers(check, risks, gap)
  return {
    requested_database: 'shop', database: 'storefront', method, newest_major: target,
    source: { major, version_num: major * 10000 + 2 }, target: { major: target },
    extension_path: known, slot_plan: known, collation_reindex: known, query_time_share: known,
    blockers: section, settings: check, checklist: steps(section, rehearsal, method, target),
  }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

// Change the real picker for nonphysical plans. Complete the old request last.
async function show(data) {
  const queue = []
  vi.stubGlobal('fetch', (url, init) => new Promise(resolve => {
    queue.push({ url, init, resolve })
  }))
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
  const choice = data.method || physical
  const old = choice !== physical ? queue.shift() : null
  if (old) {
    fireEvent.change(screen.getByRole('combobox', { name: 'Upgrade method' }), {
      target: { value: choice },
    })
    expect(old.init.signal.aborted).toBe(true)
  }
  expect(queue).toHaveLength(1)
  const current = queue.shift()
  expect(current.url).toBe('/api/v1/databases/shop/upgrade-brief?method=' + choice)
  expect(current.init.method ?? 'GET').toBe('GET')
  expect(current.init.signal.aborted).toBe(false)
  await act(async () => { current.resolve(Response.json(data)) })
  if (old) await act(async () => { old.resolve(Response.json(plan())) })
  expect(queue).toHaveLength(0)
}

const group = name => screen.getByRole('heading', { name }).parentElement

function checkRows(check) {
  const panel = group('Settings to review')
  const items = within(panel).getAllByRole('listitem')
  expect(items).toHaveLength(Math.min(check.total, 50))
  check.rows.forEach((row, i) => {
    const item = items[i]
    expect(item).toBeVisible()
    expect(item).toHaveTextContent(row.source)
    expect(within(item).getByText(row.object)).toBeVisible()
    expect(within(item).getByText(row.name)).toBeVisible()
    if (row.setting) expect(within(item).getByText(row.setting)).toBeVisible()
    else expect(item).not.toHaveTextContent('=')
    expect(item).toHaveTextContent(row.change)
  })
  if (check.total > 50) expect(panel).toHaveTextContent('50 of ' + check.total)
  if (check.status === 'warn') expect(panel).toHaveTextContent(check.reason)
  if (check.incomplete) expect(panel).toHaveTextContent(/incomplete/i)
}

function checkSteps(data, count) {
  const panel = group('Steps')
  const items = within(panel).getAllByRole('listitem')
  expect(items).toHaveLength(7)
  data.checklist.forEach((step, i) => {
    expect(items[i]).toBeVisible()
    if (step.step !== 'post_upgrade') expect(items[i]).toHaveTextContent(step.title)
    expect(items[i]).toHaveTextContent(step.owner === 'operator' ? 'You' : step.owner)
    const cleared = step.step === 'resolve_blockers' && step.detail === clear
    expect(items[i]).toHaveTextContent(cleared ? rehearse : step.detail)
  })
  expect(panel.textContent.split(lock)).toHaveLength(count + 1)
  expect(items[4]).toHaveTextContent('pg_column_compression')
  if (count) {
    expect(items[4]).toHaveTextContent(lock)
    expect(items[4]).toHaveTextContent(/peak/i)
    expect(items[4]).toHaveTextContent(/lock (capacity|space)/i)
  }
}

async function accepted(data, count = 1) {
  await show(data)
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.getByRole('combobox', { name: 'Target version' })).toHaveValue('19')
  const panel = group('What blocks it')
  const item = data.blockers.items[0]
  if (item) {
    expect(panel).toHaveTextContent(item.title)
    expect(panel).toHaveTextContent(item.reason)
    expect(group('Steps')).toHaveTextContent('(' + item.total + ')')
  }
  if (data.settings.incomplete) {
    expect(data.settings.total).toBeGreaterThan(0)
    expect(panel).toHaveTextContent('Incomplete: U6')
    expect(panel).not.toHaveTextContent('Not checked: U6')
  }
  if (item || data.settings.incomplete) {
    expect(document.body).not.toHaveTextContent(/no (?:confirmed )?blockers/i)
    expect(document.body).not.toHaveTextContent(rehearse)
  } else {
    expect(panel).toHaveTextContent('The checks for shop found no blockers.')
    expect(panel).not.toHaveTextContent(/incomplete|could not verify/i)
  }
  expect(panel).not.toHaveTextContent(lock)
  checkRows(data.settings)
  checkSteps(data, count)
}

async function rejected(data) {
  await show(data)
  expect(screen.getByRole('alert')).toHaveTextContent(/\S/)
  expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled()
  for (const name of ['What blocks it', 'Settings to review', 'Steps']) {
    expect(screen.queryByRole('heading', { name })).toBeNull()
  }
  expect(document.body).not.toHaveTextContent(lock)
  expect(document.body).not.toHaveTextContent(/no blockers|nothing found that blocks it/i)
  expect(document.body).not.toHaveTextContent('escape_string_warning')
}

it.each([
  ['L01 shows a redacted file warning on PG14', { major: 14, evidence: verified19 }],
  ['L02 shows the old command line default on PG15', {
    major: 15, evidence: verified19, locks: [{ ...command, setting: '64' }], rehearsal: alternative,
  }],
  ['L03 retains a higher PG16 command value through a check gap', {
    major: 16, locks: [{ ...command, setting: '512' }], gap: true,
  }],
  ['L04 separates two PG17 restore risks from both lock sources', {
    major: 17, risks: 2, locks: [file, command],
  }],
  ['L05 keeps 67 PG18 restore risks in the count for a partial 50 of 69 sample', {
    risks: 67, locks: [file, command], gap: true, rehearsal: alternative,
  }],
  ['L06 counts one PG18 blocker beside one lock observation', { risks: 1 }],
])('%s', async (_title, { evidence, ...options }) => {
  await accepted({ ...evidence, ...plan(options) })
})

it('L07 preserves an implicit older plan with 50 stored settings and no lock advice', async () => {
  const data = plan({ locks: [], risks: 50 })
  delete data.method
  await accepted(data, 0)
})

it.each([
  ['L08 rejects repeated configuration file evidence', [file, file]],
  ['L09 rejects two command line observations with different values', [
    command, { ...command, setting: '128' },
  ]],
  ['L10 rejects a file observation with an exposed value', [{ ...file, setting: '64' }]],
  ['L11 rejects command line evidence for a different object', [{ ...command, object: 'shop' }]],
  ['L12 rejects a routine as a server lock source', [{ ...file, source: 'routine' }]],
])('%s', async (_title, locks) => {
  await rejected(plan({ locks }))
})

it('L13 rejects lock evidence without an explicit physical method', async () => {
  const data = plan()
  delete data.method
  await rejected(data)
})

it.each([
  ['L14 rejects lock advice on a selected logical plan', { method: 'logical' }],
  ['L15 rejects lock advice on a selected blue-green plan', { method: 'blue_green' }],
  ['L16 rejects a PG13 source with lock advice', { major: 13 }],
  ['L17 rejects a PG19 source with lock advice', { major: 19 }],
  ['L18 rejects lock advice when the newest target is PG18', { major: 17, target: 18 }],
  ['L19 rejects lock advice when the newest target is PG20', { target: 20 }],
])('%s', async (_title, options) => {
  await rejected(plan(options))
})

// Match the first step to each bad count. Only the evidence contradicts the blocker.
function recount(data, total) {
  data.blockers.items[0].total = total
  data.checklist = steps(data.blockers, capacity, physical, 19)
  return data
}

it('L20 rejects an aggregate U6 count that includes both lock sources', async () => {
  const data = plan({ risks: 2, locks: [file, command] })
  await rejected(recount(data, 4))
})

it('L21 rejects a zero U6 blocker when the only finding is lock advice', async () => {
  const data = plan({ risks: 1 })
  data.settings.rows.shift()
  data.settings.total = 1
  await rejected(recount(data, 0))
})

it('L22 rejects a count that drops a blocker beyond the sample limit', async () => {
  const data = plan({ risks: 50 })
  await rejected(recount(data, 49))
})

it('L23 rejects a U6 reason that differs from the stored setting remedy', async () => {
  const data = plan({ risks: 1 })
  data.blockers.items[0].reason = 'Replace a different stored default before restore.'
  await rejected(data)
})

it('L24 rejects matching restore reasons that include the lock advisory', async () => {
  const data = plan({ risks: 1 })
  data.settings.reason += ' ' + warning
  data.blockers.items[0].reason = data.settings.reason
  await rejected(data)
})

it('L25 rejects a missing lock reminder even when the settings name it', async () => {
  await rejected(plan({ rehearsal: '' }))
})

it('L26 rejects two named reminders in one rehearsal with two sources', async () => {
  await rejected(plan({ locks: [file, command], rehearsal: capacity + alternative }))
})

it('L27 rejects a named rehearsal when the settings check is absent', async () => {
  const data = plan()
  delete data.settings
  await rejected(data)
})

it('L28 rejects a named rehearsal when all findings are stored risks', async () => {
  await rejected(plan({ locks: [], risks: 1, rehearsal: capacity }))
})
