import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import { verified19 } from './upgradeEvidence.fixture'

const inPlace = 'pg_upgrade'
const title = 'Settings the target removed or renamed'
const mode = 'standard_conforming_strings'
const warning = 'escape_string_warning'
const changes = {
  [mode]: 'PostgreSQL 19 requires this setting to be on. Test string literals with it ' +
    'enabled, then reset the override.',
  [warning]: 'removed in PostgreSQL 19. Reset the setting even when its value is on.',
  io_workers: 'removed in PostgreSQL 19. Remove it before startup and review ' +
    'io_min_workers and io_max_workers on the target.',
  force_parallel_mode: 'renamed to debug_parallel_query in PostgreSQL 16',
}
const hidden = 'This connection can hide a server override. Check the startup options ' +
  'for standard_conforming_strings=off before transferring them.'
const inherited = 'This connection inherited escape_string_warning, ' +
  'standard_conforming_strings. Check the server startup options and repeat on a fresh connection.'
const restore = 'Stored settings can stop pg_upgrade during restore even if its check succeeds.'
const launch = 'Copying the old configuration can prevent startup.'
const known = { state: 'known', items: [] }
const clear = /nothing found that blocks it|no (?:confirmed )?blockers|rehearse the upgrade/i
const reviewOnly = 'No confirmed blockers. Review the settings before copying them.'
const passText = /no incompatible settings|settings.{0,12}\b(?:pass|compatible|all clear)/i
const old = /Clean Stage|standard_conforming_strings|reset the override|during restore/i

function row(name, setting, source, object) {
  return { name, setting, source, object, change: changes[name] }
}

const db = row(mode, '0', 'database', '"Parcel Lot"')
const fn = row(mode, 'off', 'routine', 'audit."Clean Stage"(integer)')
const file = row('io_workers', '', 'configuration file', 'server')
const command = row(warning, 'off', 'command line', 'server')
const session = row(warning, 'on', 'session', 'server')

// A brief carries the same Check as readiness. Every evidence value is text.
function check(status, reason, rows = [], extra = {}) {
  return { id: 'U6', title, status, reason, rows, total: rows.length, ...extra }
}

const pass = check('pass', 'No incompatible settings found for this database or its global roles.')

function risk(status, rows, { startup, gap, major = 19, total = rows.length } = {}) {
  const names = [...new Set(rows.map(r => r.name))].sort().join(', ')
  const review = 'Review incompatible settings before transferring them to PostgreSQL ' +
    major + '.'
  const why = [status === 'block' ? restore : review, startup && launch,
    'Remove or replace ' + names + ' at the listed sources, then rehearse on a copy.', gap]
  return check(status, why.filter(Boolean).join(' '), rows, {
    total, ...(gap ? { incomplete: true } : {}),
  })
}

// Synthetic projection of the flat HTTP response. The alias differs from current_database().
function brief(settings, options = {}) {
  const { method = inPlace, alias = 'shop', major = 19, source = 18, peer } = options
  const blocked = settings?.status === 'block'
  const missing = settings?.status === 'unknown' || settings?.incomplete
  const items = blocked ? [{
    check: 'U6', title, reason: settings.reason, total: settings.total,
  }] : []
  const verify = 'Verify U6 ' + title + ' before upgrading.'
  const detail = blocked ? 'U6 ' + title + ' (' + settings.total + ')' : 'no blockers found'
  const partial = blocked ? 'Checks incomplete with 1 confirmed blocker' : 'Checks incomplete'
  const blockers = missing ? {
    state: 'unknown', items, unknown_checks: ['U6'], reason: verify, summary: partial,
  } : { ...known, items, summary: blocked ? '1 blocker' : 'no blockers found' }
  return {
    requested_database: alias, database: 'Parcel Lot', method, target_database: peer,
    source: { major: source, version_num: source * 10000 + 3 },
    newest_major: 19, target: { major }, blockers, settings,
    extension_path: known, slot_plan: known, collation_reindex: known, query_time_share: known,
    checklist: [{
      order: 1, step: 'resolve_blockers', title: 'Resolve the blockers', owner: 'operator',
      detail: missing ? verify + (blocked ? ' Resolve ' + detail + '.' : '') : detail,
    }],
  }
}

const members = ['shop', 'dispatch', 'peer19'].map(name => ({ name }))
const page = alias => <UpgradePage database={alias} databases={members} />
const pick = (name, value) => fireEvent.change(screen.getByRole('combobox', { name }), {
  target: { value },
})
const choose = value => pick('Upgrade method', value)
const section = name => screen.getByRole('heading', { name }).parentElement
const blockers = () => section('What blocks it')
const steps = () => section('Steps')

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

// Only the HTTP transport is synthetic. Aborted requests can still deliver their payloads.
function openPlan() {
  const queue = []
  vi.stubGlobal('fetch', (url, init) => new Promise(resolve => {
    queue.push({
      url, init,
      async reply(body, status = 200) {
        await act(async () => { resolve(Response.json(body, { status })) })
      },
    })
  }))
  const { rerender } = render(page('shop'))
  function take({ method = inPlace, alias = 'shop', major, peer } = {}) {
    expect(queue).toHaveLength(1)
    const call = queue.shift()
    const [path, query, ...extra] = call.url.split('?')
    expect(path).toBe('/api/v1/databases/' + alias + '/upgrade-brief')
    expect(extra).toEqual([])
    const pairs = [['method', method]]
    if (major) pairs.push(['target_major', String(major)])
    if (peer) pairs.push(['target_database', peer])
    expect([...new URLSearchParams(query)].sort()).toEqual(pairs.sort())
    expect(call.init.method ?? 'GET').toBe('GET')
    expect(call.init.signal.aborted).toBe(false)
    return call
  }
  return { take, queue, switchTo: alias => rerender(page(alias)) }
}

async function show(body) {
  const view = openPlan()
  await view.take().reply(body)
  expect(steps()).toBeVisible()
  expect(view.queue).toHaveLength(0)
  expect(screen.queryByRole('alert')).toBeNull()
  return view
}

// Collect visible text from the smallest groups first. No new heading, tag or order required.
function readings() {
  const groups = []
  function read(node) {
    if (node.nodeType === Node.TEXT_NODE) return node.textContent
    if (node.nodeType !== Node.ELEMENT_NODE) return ''
    const style = getComputedStyle(node)
    if (node.hidden || style.display === 'none' || style.visibility === 'hidden' ||
        style.opacity === '0' || node.matches('details:not([open]) > :not(summary)')) return ''
    const text = Array.from(node.childNodes, read).join(' ').replace(/\s+/g, ' ').trim()
    if (text) groups.push(text)
    return text
  }
  const all = read(document.body)
  return { groups, all }
}

function evidence(view, item, separate = []) {
  const { name, source, object, setting, change } = item
  const group = view.groups.find(text => text.includes(name) && text.includes(object) &&
    text.toLowerCase().includes(source) && text.includes(change) &&
    !separate.some(other => text.includes(other.object)))
  expect(group, name + ' from ' + source + ' on ' + object).toBeDefined()
  // The change for escape_string_warning contains "on" even when the observed value is off.
  const fields = group.replace(change, '')
  if (setting) expect(fields).toMatch(new RegExp('\\b' + setting + '\\b'))
  else {
    expect(fields).not.toMatch(/\b(?:undefined|null|off)\b|io_workers\s*[=:]\s*(?:on|\d+)/i)
    expect(group).not.toMatch(/\b(?:blocked|blocker|restore)\b|blocks this upgrade/i)
  }
}

function unresolved() {
  expect(blockers()).toHaveTextContent(/\bU6\b/)
  expect(steps()).toHaveTextContent(/verify U6/i)
  expect(document.body).not.toHaveTextContent(clear)
  expect(document.body).not.toHaveTextContent(passText)
}

function advisory(view, summary) {
  expect(view.all).toMatch(/\b(?:warn(?:ing)?|review|needs attention)\b/i)
  if (summary) expect(blockers()).toHaveTextContent(summary)
  const rest = summary ? view.all.replace(summary, '') : view.all
  expect(rest).not.toMatch(/during restore|blocks (?:this upgrade|restore)/i)
  expect(rest).not.toMatch(/(?:confirmed|\d+) blocker/i)
  expect(blockers()).not.toHaveTextContent(title)
  expect(steps()).not.toHaveTextContent(/U6 .+\(\d+\)/)
}

function expectLoading() {
  expect(screen.getByRole('status')).toHaveTextContent(/checking/i)
  expect(document.body).not.toHaveTextContent(old)
  expect(document.body).not.toHaveTextContent(clear)
  expect(document.body).not.toHaveTextContent(passText)
}

it('S01 separates the same setting on a database and a routine during restore', async () => {
  await show(brief(risk('block', [db, fn])))
  const view = readings()
  evidence(view, db, [fn])
  evidence(view, fn, [db])
  expect(blockers()).toHaveTextContent(/pg_upgrade during restore/i)
  expect(steps()).toHaveTextContent('U6 ' + title)
  expect(view.all).not.toMatch(clear)
  expect(view.all).not.toMatch(/prevent startup/i)
})

it('S02 explains file startup risk without inventing a setting value', async () => {
  await show(brief(risk('warn', [file], { startup: true })))
  const view = readings()
  evidence(view, file)
  expect(view.all).toMatch(/prevent startup/i)
  advisory(view)
})

it('S03 identifies the command line and server for a launch warning', async () => {
  await show(brief(risk('warn', [command], { startup: true })))
  const view = readings()
  evidence(view, command)
  expect(view.all).toMatch(/prevent startup/i)
  advisory(view)
})

async function transfer(method, rows) {
  const view = await show(brief(pass))
  choose(method)
  await view.take({ method }).reply(brief(risk('warn', rows), { method }))
  expect(screen.getByRole('combobox', { name: 'Upgrade method' })).toHaveValue(method)
  const result = readings()
  for (const r of rows) evidence(result, r, rows.filter(other => other !== r))
  expect(result.all).not.toMatch(passText)
  advisory(result, reviewOnly)
}

it('S04 keeps database and routine warnings visible for logical replication', async () => {
  await transfer('logical', [db, fn])
})

it('S05 keeps a database role and a routine visible for blue green', async () => {
  const role = row(warning, 'off', 'role in database', 'batch_reader in "Parcel Lot"')
  const routine = row(warning, 'on', 'routine', 'audit.label(text)')
  await transfer('blue_green', [role, routine])
})

it('S06 separates restore and startup in a single check', async () => {
  await show(brief(risk('block', [fn, file], { startup: true })))
  const view = readings()
  evidence(view, fn, [file])
  evidence(view, file, [fn])
  expect(view.all).toMatch(/during restore/i)
  expect(view.all).toMatch(/prevent startup/i)
  expect(view.all).not.toMatch(/2 (?:confirmed )?(?:settings? )?block(?:ed|ers|\b)/i)
  expect(view.all).not.toMatch(clear)
})

it('S07 names both inherited settings and requests a fresh connection', async () => {
  await show(brief(check('unknown', inherited, [], { incomplete: true })))
  unresolved()
  const { all } = readings()
  expect(all).toContain(warning)
  expect(all).toContain(mode)
  expect(all).toMatch(/inherited/i)
  expect(all).toMatch(/startup options/i)
  expect(all).toMatch(/fresh connection/i)
  expect(all).not.toMatch(/during restore|prevent startup|reset the override/i)
})

it('S08 calls for checking a possibly hidden startup override', async () => {
  await show(brief(check('unknown', hidden, [], { incomplete: true })))
  unresolved()
  const { all } = readings()
  expect(all).toMatch(/can hide a server override/i)
  expect(all).toMatch(/startup options/i)
  expect(all).toContain(mode + '=off')
  expect(all).not.toMatch(/during restore|prevent startup|reset the override/i)
})

it('S09 preserves a failed catalog read even without an incomplete flag', async () => {
  const reason = "pg_sage could not read this check's catalog data: statement timeout"
  await show(brief(check('unknown', reason, [], { sqlstate: '57014' })))
  unresolved()
  expect(readings().all).toMatch(/statement timeout/i)
  expect(document.body).not.toHaveTextContent(/during restore|prevent startup/i)
})

it('S10 retains a session warning beside a hidden server option', async () => {
  await show(brief(risk('warn', [session], { gap: hidden })))
  unresolved()
  const view = readings()
  evidence(view, session)
  expect(view.all).toContain(mode + '=off')
  expect(view.all).toMatch(/can hide a server override/i)
  expect(view.all).not.toMatch(/prevent startup/i)
  advisory(view)
})

it('S11 preserves the restore blocker when the file check is incomplete', async () => {
  const gap = 'The server files could not be fully checked. ' +
    'Review the startup configuration manually before copying it.'
  await show(brief(risk('block', [fn], { gap })))
  unresolved()
  const view = readings()
  evidence(view, fn)
  expect(blockers()).toHaveTextContent(/during restore/i)
  expect(view.all).toMatch(/startup configuration manually/i)
  expect(view.all).not.toMatch(/prevent startup/i)
})

it('S12 distinguishes an observed empty check from an unread one', async () => {
  await show({ ...verified19, ...brief(pass) })
  const { all } = readings()
  expect(all).toMatch(passText)
  expect(all).not.toMatch(/not checked|incomplete|during restore|prevent startup/i)
  expect(blockers()).toHaveTextContent('The checks for shop found no blockers.')
  expect(steps()).toHaveTextContent('Rehearse the upgrade on a full copy.')
})

function missingSettings() {
  expect(blockers()).toHaveTextContent('The settings check is incomplete.')
  expect(screen.getByRole('button', { name: 'Run a new check' })).toBeEnabled()
  expect(steps()).toHaveTextContent('Resolve the issues above and run the checks again.')
  expect(steps()).not.toHaveTextContent(/\bU6\b/)
  expect(document.body).not.toHaveTextContent(clear)
  expect(document.body).not.toHaveTextContent(passText)
}

it('S13 leaves an older brief without settings usable and makes no check claim', async () => {
  await show(brief())
  missingSettings()
  expect(blockers()).not.toHaveTextContent(title)
  expect(document.body).not.toHaveTextContent(/not checked|verify U6|during restore/i)
})

it('S14 retains the historical U6 blocker when detailed settings are absent', async () => {
  const body = brief(risk('block', [fn]))
  delete body.settings
  await show(body)
  missingSettings()
  expect(blockers()).toHaveTextContent(title)
  expect(blockers()).toHaveTextContent(body.blockers.items[0].reason)
  expect(blockers()).toHaveTextContent(restore)
  expect(document.body).not.toHaveTextContent(fn.object)
})

it('S15 keeps another blocker and an unrelated gap alongside a settings warning', async () => {
  const body = brief(risk('warn', [command], { startup: true }))
  const verify = 'Verify U7 Support dates of the source and target majors before upgrading.'
  const item = {
    check: 'U4', title: 'Data checksums', reason: 'Source checksums are off.', total: 1,
  }
  body.blockers = {
    state: 'unknown', reason: verify, items: [item], unknown_checks: ['U7'],
    summary: 'Checks incomplete with 1 confirmed blocker',
  }
  body.checklist[0].detail = verify + ' Resolve U4 Data checksums (1).'
  await show(body)
  const view = readings()
  evidence(view, command)
  expect(view.all).toMatch(/prevent startup/i)
  expect(blockers()).toHaveTextContent(item.reason)
  expect(blockers()).toHaveTextContent(/not checked: U7/i)
  expect(steps()).toHaveTextContent(body.checklist[0].detail)
  expect(view.all).not.toMatch(clear)
  expect(view.all).not.toMatch(/during restore|not checked: U6/i)
})

it('S16 shows the bounded sample and full count of affected settings', async () => {
  const routines = Array.from({ length: 49 }, (_, i) =>
    row(warning, 'off', 'routine', 'batch.tag_' + String(i).padStart(2, '0') + '()'))
  await show(brief(risk('block', [db, ...routines], { total: 53 })))
  const view = readings()
  expect(view.all).toMatch(/\b50\b.{0,22}(?:of|\/|shown.{0,16})\s*53\b/i)
  const names = view.all.match(/batch\.tag_\d+\(\)/g) ?? []
  expect(names.sort()).toEqual(routines.map(r => r.object).sort())
  evidence(view, db, routines)
  evidence(view, routines.at(-1), [db, ...routines.slice(0, -1)])
  expect(view.all).not.toMatch(/not checked: U6|53 blockers/i)
})

it('S17 clears the old setting on a quick method change and ignores a late warning', async () => {
  const view = await show(brief(risk('block', [fn])))
  evidence(readings(), fn)
  choose('logical')
  const late = view.take({ method: 'logical' })
  expectLoading()
  choose(inPlace)
  const current = view.take()
  expect(late.init.signal.aborted).toBe(true)
  expectLoading()
  await current.reply(brief(pass))
  expect(readings().all).toMatch(passText)
  await late.reply(brief(risk('warn', [db]), { method: 'logical' }))
  expect(readings().all).toMatch(passText)
  expect(document.body).not.toHaveTextContent(old)
  expect(view.queue).toHaveLength(0)
})

it('S18 replaces a restore risk with an earlier target rename', async () => {
  const view = await show(brief(risk('block', [fn]), { source: 15 }))
  evidence(readings(), fn)
  pick('Target version', '18')
  const read = view.take({ major: 18 })
  expectLoading()
  const prior = row('force_parallel_mode', 'regress', 'routine', 'batch.format(text)')
  const settings = risk('warn', [prior], { major: 18 })
  await read.reply(brief(settings, { source: 15, major: 18 }))
  const result = readings()
  evidence(result, prior)
  expect(result.all).not.toMatch(old)
  advisory(result, reviewOnly)
})

it('S19 hides previous evidence on a failed source change and retries that source', async () => {
  const view = await show(brief(risk('block', [fn])))
  evidence(readings(), fn)
  view.switchTo('dispatch')
  const options = { alias: 'dispatch' }
  const read = view.take(options)
  expectLoading()
  await read.reply({ error: 'Brief unavailable' }, 503)
  expect(screen.getByRole('alert')).toHaveTextContent('Brief unavailable')
  expect(document.body).not.toHaveTextContent(old)
  fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
  const retry = view.take(options)
  expect(document.body).not.toHaveTextContent(old)
  await retry.reply(brief(risk('warn', [command], { startup: true }), options))
  evidence(readings(), command)
  expect(document.body).not.toHaveTextContent(old)
  expect(screen.queryByRole('alert')).toBeNull()
})

it('S20 replaces a stored value when a peer is selected', async () => {
  const before = row(warning, 'off', 'routine', 'batch.stamp(integer)')
  const after = { ...before, setting: 'on' }
  const view = await show(brief(risk('block', [before])))
  evidence(readings(), before)
  pick(/^Compare extensions/, 'peer19')
  const options = { peer: 'peer19' }
  const read = view.take(options)
  expectLoading()
  expect(document.body).not.toHaveTextContent(/batch\.stamp|escape_string_warning|\boff\b/)
  await read.reply(brief(risk('block', [after]), options))
  const result = readings()
  evidence(result, after)
  expect(result.all).not.toMatch(/\boff\b/)
  expect(view.queue).toHaveLength(0)
})
