import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen, within } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import { verified19 } from './upgradeEvidence.fixture'
import { consistentSettings } from './UpgradeSettingsCheck'

const setting = 'max_locks_per_transaction'
const title = 'Stored settings to fix before restore'
const roleGap = 'Could not check role and database defaults.'
const practice = 'Upgrade a copy. Compare pg_column_compression on stored, non-NULL column values.'
const reminder = 'The old ' + setting + ' value can leave less lock space than ' +
  'the PostgreSQL 19 default, so rehearse your peak workload on a copy.'
const reason = 'Stored settings can stop pg_upgrade during restore.'
const routine = {
  name: 'escape_string_warning', source: 'routine', object: 'public.example()', setting: 'off',
  change: 'Remove this default before restore.',
}
const transient = {
  ...routine, source: 'session', object: 'server', setting: 'on', change: 'Check this session.',
}
const old = {
  ...transient, source: 'database', object: 'current connection',
  change: 'Repeat on a fresh connection before changing any stored default.',
}
const lock = {
  name: setting, source: 'command line', setting: '64', object: 'server',
  change: 'Verify lock space with the planned server settings on a copy.',
}

function steps(first, advice) {
  return [
    ['resolve_blockers', 'Resolve the blockers', first],
    ['extension_path', 'Prepare extensions', 'No extensions beyond plpgsql.'],
    ['reindex_plan', 'Review sorting changes', 'No indexes to reindex.'],
    ['slot_plan', 'Review replication', 'No logical slots or subscriptions.'],
    ['rehearsal', 'Try the upgrade on a copy first', practice + (advice ? ' ' + reminder : '')],
    ['cutover', 'Cut over', 'Run pg_upgrade to PostgreSQL 19 in a window.'],
    ['post_upgrade', 'After the upgrade', 'Check statistics after the upgrade.'],
  ].map(([step, heading, detail], i) => ({
    step, title: heading, detail, order: i + 1, owner: [2, 6].includes(i) ? 'pg_sage' : 'operator',
  }))
}

function plan({ sample = transient, total = 1, advice = false, partial = false } = {}) {
  const rows = [routine, sample, ...(advice ? [lock] : [])]
  const detail = reason + (partial ? ' ' + roleGap : '')
  const items = [{ check: 'U6', title, reason: detail, total }]
  const known = { state: 'known', items: [] }
  const verify = 'Verify U6 ' + title + ' before upgrading.'
  const blockers = partial ? {
    state: 'unknown', items, unknown_checks: ['U6'], reason: verify,
    summary: 'Checks incomplete with 1 confirmed blocker',
  } : { state: 'known', items, summary: '1 blocker' }
  const action = 'U6 ' + title + ' (' + total + ')'
  const first = partial ? verify + ' Resolve ' + action + '.' : action
  return {
    requested_database: 'shop', database: 'storefront', method: 'pg_upgrade', newest_major: 19,
    source: { major: 18, version_num: 180007 }, target: { major: 19 },
    extension_path: known, slot_plan: known, collation_reindex: known, query_time_share: known,
    settings: {
      id: 'U6', title, status: 'block', total: rows.length, reason: detail, rows,
      ...(partial ? { incomplete: true, sqlstate: '57014' } : {}),
    },
    blockers, checklist: steps(first, advice),
  }
}

const partial = () => plan({ sample: old, partial: true })
const mixed = () => plan({ advice: true })
const slotName = 'archive_' + setting
const carry = 'carried by pg_upgrade from PostgreSQL 18 once it has consumed all WAL ' +
  '(the new cluster needs wal_level=logical): check the consumer resumes'

function withSlot(advice) {
  const data = plan({ advice, sample: { ...routine, object: 'public.second()' }, total: 2 })
  const row = { kind: 'slot', name: slotName, consumer: 'copy', step: carry }
  data.slot_plan = { state: 'known', items: [row], total: 1 }
  data.checklist[3].detail = 'slot ' + slotName + ' (copy): ' + carry
  return data
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

async function show(data, first = data.checklist[0].detail) {
  const reply = vi.fn().mockResolvedValue(Response.json(data))
  vi.stubGlobal('fetch', reply)
  await act(async () => {
    render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
  })
  expect(reply).toHaveBeenCalledTimes(1)
  const [url, options] = reply.mock.calls[0]
  expect(url).toBe('/api/v1/databases/shop/upgrade-brief?method=pg_upgrade')
  expect(options.method || 'GET').toBe('GET')
  expect(screen.queryByRole('alert')).toBeNull()
  const box = screen.getByRole('heading', { name: 'Steps' }).parentElement
  const list = within(box).getAllByRole('listitem')
  expect(list).toHaveLength(7)
  expect(list[0]).toHaveTextContent(first)
  expect(list[4]).toHaveTextContent(data.checklist[4].detail)
  return list
}

it('S01 counts one routine alongside a session setting', () => {
  expect(consistentSettings(plan())).toBe(true)
})

it('S02 refuses counting the same session as a stored setting', () => {
  expect(consistentSettings(plan({ total: 2 }))).toBe(false)
})

it('S03 counts a routine during a timeout alongside a client setting', () => {
  const data = plan({ partial: true, sample: { ...transient, source: 'client' } })
  expect(consistentSettings(data)).toBe(true)
})

it('S04 refuses counting a client setting as persistent during a timeout', () => {
  const sample = { ...transient, source: 'client' }
  expect(consistentSettings(plan({ sample, total: 2, partial: true }))).toBe(false)
})

it('S05 keeps a stored risk and an inherited observation without lock advice', () => {
  expect(consistentSettings(partial())).toBe(true)
})

it('S06 rejects a delegated rehearsal even without a lock override', () => {
  const data = partial()
  data.checklist[4].owner = 'pg_sage'
  expect(consistentSettings(data)).toBe(false)
})

it('S07 rejects a changed action count without a lock override', () => {
  const data = partial()
  data.checklist[0].detail = data.checklist[0].detail.replace('(1)', '(26)')
  expect(consistentSettings(data)).toBe(false)
})

it('S08 refuses a null step before rendering it', () => {
  const data = partial()
  data.checklist[4] = null
  expect(consistentSettings(data)).toBe(false)
})

it('S09 accepts a complete rehearsal instruction', () => {
  expect(consistentSettings(mixed())).toBe(true)
})

it('S10 rejects a contradictory instruction followed by the approved rehearsal', () => {
  const data = mixed()
  data.checklist[4].detail = 'Skip rehearsal. ' + data.checklist[4].detail
  expect(consistentSettings(data)).toBe(false)
})

it('S11 rejects a contradiction inserted inside the rehearsal', () => {
  const data = mixed()
  data.checklist[4].detail = practice + ' Skip rehearsal. ' + reminder
  expect(consistentSettings(data)).toBe(false)
})

it('S12 refuses a reset in the lock evidence itself', () => {
  const data = mixed()
  data.settings.rows[2] = { ...lock, change: 'Remove this default before restore.' }
  expect(consistentSettings(data)).toBe(false)
})

it('S13 shows the real slot name even with the setting in its name', async () => {
  const list = await show(withSlot(false))
  expect(list[3]).toHaveTextContent(slotName)
  expect(list[4]).not.toHaveTextContent(setting)
})

it('S14 shows the slot independently of lock advice', async () => {
  const list = await show(withSlot(true))
  expect(list[3]).toHaveTextContent(slotName)
  expect(list[4]).toHaveTextContent(reminder)
})

it('S15 refuses an extra reset after the slot name', () => {
  const data = withSlot(true)
  data.checklist[3].detail += ' Reset ' + setting + '.'
  expect(consistentSettings(data)).toBe(false)
})

it('S16 refuses to treat a different recorded slot as evidence for this name', () => {
  const data = withSlot(false)
  data.slot_plan.items[0].name = 'other'
  expect(consistentSettings(data)).toBe(false)
})

it('S17 recognizes the setting as a full slot name in the right position', () => {
  const data = withSlot(true)
  data.slot_plan.items[0].name = setting
  data.checklist[3].detail = 'slot ' + setting + ' (copy): ' + carry
  expect(consistentSettings(data)).toBe(true)
})

it('S18 recognizes an extension name without misreading it as lock advice', () => {
  const data = mixed()
  const item = { extension: slotName, installed_version: '1', path: 'Check version 2' }
  data.extension_path = { state: 'known', items: [item] }
  data.checklist[1].detail = slotName + ' 1: Check version 2'
  expect(consistentSettings(data)).toBe(true)
})

it('S19 rejects a reset when the checklist title itself mentions the setting', () => {
  const data = withSlot(false)
  data.checklist[3].title = 'Reset ' + setting
  expect(consistentSettings(data)).toBe(false)
})

it('S20 labels partial evidence without erasing the confirmed finding', async () => {
  await show(partial())
  const panel = screen.getByRole('heading', { name: 'What blocks it' }).parentElement
  expect(within(panel).getByText(title)).toBeVisible()
  expect(panel).toHaveTextContent('Incomplete: U6')
  expect(panel).not.toHaveTextContent('Not checked: U6')
})

function aliasGap(advice) {
  const data = plan({ advice })
  data.target_database = slotName
  const reason = 'target_database ' + slotName + ' runs PostgreSQL 17, not the target 19'
  const items = [{ extension: 'hstore', installed_version: '1.8', path: 'unknown' }]
  data.extension_path = { state: 'unknown', reason, items }
  data.checklist[1].detail = 'unknown: ' + reason + ' (hstore 1.8: unknown)'
  data.blockers.state = 'unknown'
  data.blockers.unknown_checks = ['U2']
  data.blockers.summary = 'Checks incomplete with 1 confirmed blocker'
  data.blockers.reason = 'Verify U2 Extension availability before upgrading.'
  data.checklist[0].detail = data.blockers.reason + ' Resolve ' + data.checklist[0].detail + '.'
  return data
}

it('T01 keeps a failed extension comparison with a setting in the alias', () => {
  expect(consistentSettings(aliasGap(false))).toBe(true)
})

it('T02 displays a matching alias beside the real lock warning', () => {
  expect(consistentSettings(aliasGap(true))).toBe(true)
})

it('T03 refuses an instruction after a comparison failure', () => {
  const data = aliasGap(true)
  data.checklist[1].detail += ' Reset ' + setting + ' immediately.'
  expect(consistentSettings(data)).toBe(false)
})

it('T04 refuses an unrecorded comparison name', () => {
  const data = aliasGap(true)
  data.target_database = 'other'
  expect(consistentSettings(data)).toBe(false)
})

it('T05 accepts the default method with one persistent setting', () => {
  const data = plan()
  delete data.method
  expect(consistentSettings(data)).toBe(true)
})

it('T06 refuses a session counted under the implicit default method', () => {
  const data = plan({ total: 2 })
  delete data.method
  expect(consistentSettings(data)).toBe(false)
})

it('T07 checks the full first step for an extra reset', () => {
  const data = mixed()
  data.checklist[0].detail += '; Reset max_connections before restoring'
  expect(consistentSettings(data)).toBe(false)
})

it('T08 refuses a second unsupported check', () => {
  const data = plan()
  data.checklist[0].detail += '; U4 Data checksums (1)'
  expect(consistentSettings(data)).toBe(false)
})

it('T09 refuses to convert the verification into a reset', () => {
  const data = partial()
  const bad = 'Verify U6 by clearing all defaults.'
  data.checklist[0].detail = data.checklist[0].detail.replace(data.blockers.reason, bad)
  data.blockers.reason = bad
  expect(consistentSettings(data)).toBe(false)
})

it('T10 refuses an extra action in a partial plan', () => {
  const data = partial()
  data.checklist[0].detail = data.checklist[0].detail.replace('Resolve ', 'Resolve Reset x, ')
  expect(consistentSettings(data)).toBe(false)
})

it('T11 refuses a null check before rendering', () => {
  const data = mixed()
  data.blockers.items.push(null)
  expect(consistentSettings(data)).toBe(false)
})

it('T12 refuses a null missing check before rendering', () => {
  const data = partial()
  data.blockers.unknown_checks.push(null)
  expect(consistentSettings(data)).toBe(false)
})

it('T13 refuses a duplicate missing check', () => {
  const data = partial()
  data.blockers.unknown_checks.push('U6')
  expect(consistentSettings(data)).toBe(false)
})

it('T14 refuses a legacy all-clear in conflict with the action list', () => {
  const data = plan()
  delete data.settings
  data.checklist[0].detail = 'no blockers found'
  expect(consistentSettings(data)).toBe(false)
})

it('T15 preserves a matching legacy plan without a settings section', () => {
  const data = plan()
  delete data.settings
  expect(consistentSettings(data)).toBe(true)
})

it('T16 refuses a skipped rehearsal without lock advice', () => {
  const data = plan()
  data.checklist[4].detail = 'Skip rehearsal.'
  expect(consistentSettings(data)).toBe(false)
})

it('T17 refuses a contradictory title above a complete instruction', () => {
  const data = mixed()
  data.checklist[4].title = 'Skip this rehearsal'
  expect(consistentSettings(data)).toBe(false)
})

it('T18 refuses a null inventory object on a rendered page', () => {
  const data = partial()
  data.slot_plan = { state: 'known', items: [null] }
  expect(consistentSettings(data)).toBe(false)
})

function splitExtensions() {
  const data = mixed()
  const title = 'Extensions'
  data.blockers.items.unshift({ check: 'U2', total: 2, title, reason: 'Check both.' })
  data.blockers.summary = '2 blockers'
  data.extension_path = {
    state: 'known', items: [
      { extension: 'one', installed_version: '1', path: 'Not available', blocker: true },
      { extension: 'two', installed_version: '2', path: 'unknown' },
    ],
  }
  data.checklist[0].detail = 'U2 Extensions (1 blocked, 1 more to review); ' +
    data.checklist[0].detail
  data.checklist[1].detail = 'one 1: Not available; two 2: unknown'
  return data
}

it('T19 preserves a two-part count for another blocker', () => {
  expect(consistentSettings(splitExtensions())).toBe(true)
})

it('T20 refuses a false count in a two-part extension summary', () => {
  const data = splitExtensions()
  data.checklist[0].detail = data.checklist[0].detail.replace('1 blocked', '2 blocked')
  expect(consistentSettings(data)).toBe(false)
})

it('T21 refuses to relabel a session-only value as a reset of stored defaults', () => {
  const data = mixed()
  data.settings.rows[1] = { ...transient, change: 'Reset all stored defaults.' }
  expect(consistentSettings(data)).toBe(false)
})

it('T22 refuses a missing source on a counted item', () => {
  const data = mixed()
  data.settings.rows[0] = { ...routine, source: '' }
  expect(consistentSettings(data)).toBe(false)
})

it('T23 refuses an unsupported setting source on a current brief', () => {
  const data = mixed()
  data.settings.rows[1] = { ...transient, source: 'unknown provider' }
  expect(consistentSettings(data)).toBe(false)
})

it('T24 refuses an uppercase lock reset after the restore action', () => {
  const data = plan()
  data.checklist[0].detail += '; Reset ' + setting.toUpperCase()
  expect(consistentSettings(data)).toBe(false)
})

// The name is public. The value does not belong in the saved report.
const transferNote = 'Cluster-wide defaults can disappear during pg_upgrade. ' +
  'Compare them on the copy before cutover.'
const cluster = {
  source: 'global', object: 'all roles and databases', name: 'work_mem', setting: '',
  change: 'Compare this default on the copy. Reapply it only if needed and supported.',
}

function withCluster(sample = cluster, advice = false) {
  const data = plan({ sample, advice })
  data.checklist[4].detail += ' ' + transferNote
  return data
}

it('G01 shows a lost cluster default without a restore action', async () => {
  const data = { ...verified19, ...withCluster() }
  data.settings = {
    ...data.settings, status: 'warn', reason: transferNote, rows: [cluster], total: 1,
  }
  data.blockers = { state: 'known', items: [], summary: 'no blockers found' }
  data.checklist[0].detail = 'no blockers found'
  const list = await show(data, 'Rehearse the upgrade on a full copy.')
  expect(screen.getByText(/The checks for shop found no blockers\./)).toBeVisible()
  expect(list[0]).not.toHaveTextContent('U6')
  expect(screen.getByText('all roles and databases')).toBeVisible()
  expect(screen.getByText('work_mem')).toBeVisible()
  expect(screen.getByText(cluster.change)).toBeVisible()
  expect(list[4]).toHaveTextContent(transferNote)
})

it('G02 keeps both rehearsals and one real blocker', async () => {
  const list = await show(withCluster(cluster, true))
  expect(list[0]).toHaveTextContent('U6 ' + title + ' (1)')
  expect(list[4]).toHaveTextContent(reminder + ' ' + transferNote)
})

it('G03 keeps a bounded group of other cluster defaults', () => {
  expect(consistentSettings(withCluster({ ...cluster, name: 'other cluster defaults' }))).toBe(true)
})

it('G04 accepts a removed cluster setting without reapplying it', () => {
  const sample = {
    ...cluster, name: 'escape_string_warning', setting: 'on',
    change: 'PostgreSQL 19 removed this setting. Do not reapply it on the copy.',
  }
  expect(consistentSettings(withCluster(sample))).toBe(true)
})

it('G05 refuses a global row without a subject', () => {
  expect(consistentSettings(withCluster({ ...cluster, object: '' }))).toBe(false)
})

it('G06 refuses a cluster default masquerading as a specific database', () => {
  expect(consistentSettings(withCluster({ ...cluster, object: 'storefront' }))).toBe(false)
})

it('G07 refuses to echo an arbitrary setting value', () => {
  expect(consistentSettings(withCluster({ ...cluster, setting: '7777kB' }))).toBe(false)
})

it('G08 refuses unexpected configuration names', () => {
  expect(consistentSettings(withCluster({ ...cluster, name: 'custom.option' }))).toBe(false)
})

it('G09 refuses removal instructions for a supported default', () => {
  expect(consistentSettings(withCluster({ ...cluster, change: routine.change }))).toBe(false)
})

it('G10 refuses to omit the transfer warning beside a real blocker', () => {
  expect(consistentSettings(plan({ sample: cluster }))).toBe(false)
})

it('G11 refuses a second finding for the same cluster default', () => {
  const data = withCluster()
  data.settings.rows.push({ ...cluster })
  data.settings.total++
  expect(consistentSettings(data)).toBe(false)
})

it('G12 refuses counting the lost global default as a second blocker', () => {
  const data = withCluster()
  data.blockers.items[0].total++
  data.checklist[0].detail = 'U6 ' + title + ' (2)'
  expect(consistentSettings(data)).toBe(false)
})

// The historical effective row and the newer catalog row have different shapes.
const removed = 'PostgreSQL 19 removed this setting. Do not reapply it on the copy.'
const required = 'PostgreSQL 19 requires this setting to be on. Test string literals on the copy.'
const legacy = { ...transient, source: 'global' }
for (const [id, name, setting, change] of [
  ['G13', 'escape_string_warning', '37 kB', removed],
  ['G14', 'io_workers', '4', removed],
  ['G15', 'standard_conforming_strings', 'on', required],
]) {
  it(id + ' refuses a contradictory global value for ' + name, () => {
    expect(consistentSettings(withCluster({ ...cluster, name, setting, change }))).toBe(false)
  })
}
it('G16 refuses an unknown name in an older global row', () => {
  expect(consistentSettings(plan({ sample: { ...legacy, name: 'extra.option' } }))).toBe(false)
})
it('G17 accepts the original effective flag on a server', () => {
  expect(consistentSettings(plan({ sample: legacy }))).toBe(true)
})
