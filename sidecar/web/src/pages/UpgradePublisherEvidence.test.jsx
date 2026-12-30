import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import { verified19 } from './upgradeEvidence.fixture'

const known = { state: 'known', items: [], total: 0 }
const clear = 'no blockers found'
const assurance = /no blockers|nothing found that blocks it|no specific objects were listed/i
const publisher = /publisher|published|publication|replica identity|replicated writes/i
const oldTitle = 'Tables without a primary key or replica identity'
const pass = {
  id: 'U1', title: oldTitle, status: 'pass', total: 0, rows: [],
  reason: 'No replica identity issue found on the tables checked.',
}
const update = {
  table: 'sales."Late  Orders"', replica_identity: 'full',
  cause: 'UPDATE can fail with an explicit publication column list.',
}
const removal = {
  table: 'sales."Late Orders"', replica_identity: 'full',
  cause: 'DELETE can fail with an unpublished stored generated column.',
}
const both = {
  table: 'archive."Late Orders"', replica_identity: 'full',
  cause: 'UPDATE and DELETE can fail with a virtual generated column.',
}
const ordinary = { table: 'sales.invoices', replica_identity: 'default' }
const disabled = { table: 'archive.invoices', replica_identity: 'nothing' }
const gaps = {
  base: 'Could not check table identities. Verify them on a copy.',
  full: 'Could not check FULL against publication columns. Review them on a copy.',
}
const settings = {
  id: 'U6', title: 'Settings the target removed or renamed', status: 'block', total: 1,
  reason: 'Stored settings can stop pg_upgrade during restore.',
  rows: [{ source: 'routine', name: 'escape_string_warning', setting: 'on',
    object: 'public.stamp()', change: 'Reset this routine default.' }],
}

// Keep the server's generic UPDATE and DELETE advice separate from each row's actual cause.
function warning(rows, total = rows.length) {
  const listed = rows.filter(row => row.replica_identity === 'full').length
  const missing = total - listed
  const count = n => n + (n === 1 ? ' table.' : ' tables.')
  const reason = [
    missing && 'No usable replica identity on ' + count(missing),
    missing && 'Check for REPLICA IDENTITY NOTHING or a missing identity index.',
    missing && 'DEFAULT requires a valid nondeferrable primary key. Alternatives include',
    missing && 'USING INDEX with an immediate, unique non-null key or FULL.',
    listed && 'Publication columns conflict with FULL on ' + count(listed),
    listed && 'Review the listed operations and which columns the receiver needs.',
    'pg_upgrade can copy the data as is.',
    'If a publication includes UPDATE or DELETE, those writes can fail on the publisher',
    'even when INSERT succeeds. Test the intended publication and row identity on a copy.',
  ].filter(Boolean).join(' ')
  return {
    ...pass, title: listed ? 'Publisher writes at risk' : oldTitle,
    status: 'warn', rows, total, reason,
  }
}

function gap(check, why) {
  return {
    ...check, incomplete: true, sqlstate: '57014',
    reason: check.status === 'unknown' ? why : check.reason + ' ' + why,
  }
}

// The private Go checklist predates the warning display. A warning by itself has a clean
// blocker summary and a clean first step. Keep the six later steps as independent controls.
function plan(detail) {
  return [
    ['resolve_blockers', 'Resolve the blockers', detail],
    ['extension_path', "Prepare each extension's path", 'no extensions beyond plpgsql'],
    ['reindex_plan', 'Check stored search data and plan index rebuilds',
      'No index rebuilds identified'],
    ['slot_plan', 'Plan each logical slot and subscription', 'no logical slots or subscriptions'],
    ['rehearsal', 'Try the upgrade on a copy first', 'Compare your ten most used queries.'],
    ['cutover', 'Cut over', 'Run pg_upgrade to PostgreSQL 19 in a window.'],
    ['post_upgrade', 'After the upgrade', 'Refresh statistics in every upgraded database.'],
  ].map(([step, title, text], i) => ({
    step, title, detail: text, order: i + 1, owner: i === 2 ? 'pg_sage' : 'operator',
  }))
}

function report(check) {
  const blockers = { state: 'known', items: [], summary: clear }
  let detail = clear
  if (check?.incomplete || check?.status === 'unknown') {
    Object.assign(blockers, {
      state: 'unknown', reason: 'Unverified checks include U1.',
      summary: 'Checks incomplete', unknown_checks: ['U1'],
    })
    detail = 'Checks incomplete. Verify U1'
  }
  return {
    database: 'shop', requested_database: 'shop', method: 'pg_upgrade',
    source: { major: 18, version_num: 180007 }, target: { major: 19 },
    newest_major: 19, community_major: 19, blockers, checklist: plan(detail),
    settings: { id: 'U6', status: 'pass', rows: [], total: 0 },
    extension_path: known, slot_plan: known, collation_reindex: known, query_time_share: known,
    ...(check !== undefined && { replica_identity: check }),
  }
}

function observed(check) {
  return { ...verified19, ...report(check) }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

// Use the actual page, request hook and API client. Delay only the HTTP replies, including
// the reply for a superseded database, which a transport may deliver despite cancellation.
function openPage() {
  const pending = []
  vi.stubGlobal('fetch', (url, init) => new Promise(resolve => {
    pending.push({ url, init, resolve })
  }))
  const page = database => <UpgradePage database={database} databases={[{ name: database }]} />
  const view = render(page('shop'))
  function take(database = 'shop') {
    expect(pending).toHaveLength(1)
    const { url, init, resolve } = pending.shift()
    expect(url).toBe('/api/v1/databases/' + database + '/upgrade-brief?method=pg_upgrade')
    expect(init?.method ?? 'GET').toBe('GET')
    return async body => {
      await act(async () => { resolve(Response.json(body)) })
      expect(pending).toHaveLength(0)
    }
  }
  return { take, switchTo: name => view.rerender(page(name)) }
}

async function show(body) {
  await openPage().take()(body)
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.getByRole('combobox', { name: 'Target version' })).toHaveValue('19')
}

const section = name => screen.getByRole('heading', { name }).parentElement
const care = () => section('What needs care')
const blockers = () => section('What blocks it')
const steps = () => within(section('Steps')).getAllByRole('listitem')

function rowFor(row) {
  const scope = within(care())
  const entries = [...scope.queryAllByRole('listitem'), ...scope.queryAllByRole('row')]
  const matches = entries.filter(node => node.textContent.includes(row.table))
  expect(matches, row.table).toHaveLength(1)
  const [entry] = matches
  expect(entry).toBeVisible()
  for (const child of entry.querySelectorAll('*')) {
    if (child.textContent.trim()) expect(child).toBeVisible()
  }
  expect(entry.textContent.toLowerCase()).toContain(row.replica_identity)
  if (row.cause) {
    expect(entry).toHaveTextContent(row.cause)
    expect(entry.textContent.replace(row.cause, '')).not.toMatch(/UPDATE|DELETE/i)
  }
  return entry
}

function publisherReview(check, setting, rehearsal = 'Compare your ten most used queries.') {
  expect(care()).toHaveTextContent(check.reason)
  expect(care()).toHaveTextContent(/pg_upgrade/i)
  expect(blockers()).not.toHaveTextContent(check.reason)
  expect(document.body).not.toHaveTextContent(assurance)
  const list = steps()
  expect(list).toHaveLength(7)
  expect(list[0]).toHaveTextContent(publisher)
  expect(list[0]).toHaveTextContent(/review|verify|rehearse|test|check/i)
  expect(list[0]).toHaveTextContent(/You/)
  expect(list[4]).toHaveTextContent(rehearsal)
  expect(list[6]).toHaveTextContent('Refresh statistics in every upgraded database.')
  if (check.incomplete) {
    expect(list[0]).toHaveTextContent('Verify the publisher checks on a copy before proceeding.')
    return
  }
  expect(list[0]).toHaveTextContent('Test the affected publisher writes on a copy before cutover.')
  if (setting === 'block') return
  const review = setting === 'warn' ? 'publisher writes and settings' : 'publisher writes'
  const summary = 'No confirmed blockers. Review ' + review + ' before copying.'
  expect(blockers()).toHaveTextContent(summary)
}

it('shows a sole FULL risk even when the saved blocker summary and first step are clean',
  async () => {
    const check = warning([update])
    await show(observed(check))
    publisherReview(check)
    expect(blockers()).toHaveTextContent(/review|warn|care|check.*writ/i)
    expect(blockers()).not.toHaveTextContent(/incomplete|unverified|blocks this upgrade/i)
    expect(care()).not.toHaveTextContent(/blocks (this upgrade|pg_upgrade)|primary key/i)
    expect(rowFor(update)).not.toHaveTextContent(/stored generated|virtual generated/i)
  })

it('keeps quoted names and distinct FULL operations together under the right schema', async () => {
  const overlap = {
    ...update, table: 'billing.invoices', cause: update.cause + ' ' + removal.cause,
  }
  const check = warning([update, removal, both, overlap])
  await show(observed(check))
  publisherReview(check)
  for (const row of check.rows) {
    const item = rowFor(row)
    for (const other of check.rows) {
      if (row !== other) expect(item.textContent).not.toContain(other.table)
    }
  }
  // jsdom does not run the production Tailwind build. Check the literal name and the
  // whitespace instruction here. A real browser must still confirm layout and clipping.
  const item = rowFor(update)
  const literal = [item, ...item.querySelectorAll('*')]
    .filter(node => node.textContent.includes(update.table)).at(-1)
  const style = /^(pre|pre-wrap|break-spaces)$/
  const utility = /\bwhitespace-(?:pre-wrap|pre|break-spaces)\b(?!-)/
  const parents = []
  for (let node = literal; node; node = node.parentElement) parents.push(node)
  const preserved = parents.some(node =>
    style.test(getComputedStyle(node).whiteSpace) || utility.test(node.className))
  expect(literal).toBeVisible()
  expect(preserved).toBe(true)
})

it('keeps an ordinary table warning on a source without publication column lists', async () => {
  const check = warning([disabled])
  await show({ ...observed(check), source: { major: 14, version_num: 140025 } })
  publisherReview(check)
  expect(rowFor(disabled)).not.toHaveTextContent(/primary key/i)
  expect(care()).not.toHaveTextContent(/explicit publication column list|generated column/i)
  expect(blockers()).not.toHaveTextContent(/incomplete|unverified/i)
})

it('distinguishes every ordinary identity mode without borrowing a FULL cause', async () => {
  const missing = { table: 'warehouse.orders', replica_identity: 'missing index' }
  const deferred = { table: 'billing.orders', replica_identity: 'deferrable primary key' }
  const check = warning([ordinary, update, disabled, missing, deferred])
  await show(observed(check))
  publisherReview(check)
  expect(rowFor(ordinary)).toHaveTextContent(/default.*no usable primary key/i)
  expect(rowFor(disabled)).toHaveTextContent(/nothing.*row identity disabled/i)
  expect(rowFor(disabled)).not.toHaveTextContent(/primary key/i)
  for (const row of [ordinary, disabled, missing, deferred]) {
    expect(rowFor(row)).not.toHaveTextContent(update.cause)
  }
  expect(rowFor(update)).not.toHaveTextContent(/primary key/i)
})

it('reports the bounded sample, including a FULL risk among 49 ordinary rows', async () => {
  const rows = Array.from({ length: 49 }, (_, n) => ({
    ...ordinary, table: 'sales.batch_' + String(n).padStart(2, '0'),
  }))
  const check = warning([rows[0], update, ...rows.slice(1)], 51)
  await show(observed(check))
  publisherReview(check)
  expect(care()).toHaveTextContent(/\b50 of 51\b/i)
  const seen = care().textContent.match(/sales\.batch_\d+/g) ?? []
  expect(seen.sort()).toEqual(rows.map(row => row.table))
  rowFor(update)
})

it.each([
  ['table identity', update, gaps.base],
  ['publication column', disabled, gaps.full],
])('keeps the other warning after an incomplete %s read', async (_, row, why) => {
  const check = gap(warning([row]), why)
  await show(report(check))
  publisherReview(check)
  rowFor(row)
  expect(care()).toHaveTextContent(why)
  expect(blockers()).toHaveTextContent(/incomplete|unverified/i)
  expect(steps()[0]).toHaveTextContent(/verify|incomplete|recheck/i)
})

it('shows both unread sources without inventing a table or a successful check', async () => {
  const check = gap({ ...pass, status: 'unknown' }, gaps.base + ' ' + gaps.full)
  await show(report(check))
  expect(document.body).toHaveTextContent(check.reason)
  expect(blockers()).toHaveTextContent(/incomplete|unverified/i)
  expect(steps()[0]).toHaveTextContent(/verify|recheck/i)
  expect(document.body).not.toHaveTextContent(assurance)
  expect(document.body).not.toHaveTextContent(pass.reason)
  expect(care().textContent).not.toMatch(/Late\s+Orders/)
  expect(within(care()).queryAllByRole('listitem')).toHaveLength(0)
  expect(within(care()).queryAllByRole('row')).toHaveLength(0)
})

it('shows an unknown catalog check even without an incomplete flag or SQLSTATE', async () => {
  const reason = 'The table check could not finish. Repeat the inventory.'
  const body = report({ ...pass, status: 'unknown', reason })
  await show(body)
  expect(document.body).toHaveTextContent(reason)
  expect(blockers()).toHaveTextContent(/incomplete|unverified/i)
  expect(steps()[0]).toHaveTextContent(/verify|recheck/i)
  expect(document.body).not.toHaveTextContent(assurance)
})

function restore() {
  const body = report(warning([removal]))
  body.settings = { ...settings }
  body.blockers = { state: 'known', summary: '1 blockers', items: [{
    check: 'U6', title: settings.title, reason: settings.reason, total: 1,
  }] }
  body.checklist = plan('U6: ' + settings.title + ' (1). ' + settings.reason)
  return body
}

it('preserves a separate restore blocker and its named routine beside a warning', async () => {
  const body = { ...verified19, ...restore() }
  delete body.settings.title
  await show(body)
  publisherReview(body.replica_identity, 'block')
  rowFor(removal)
  expect(blockers()).toHaveTextContent(settings.reason)
  expect(care()).toHaveTextContent('public.stamp()')
  expect(care()).toHaveTextContent('Reset this routine default.')
  expect(steps()[0]).toHaveTextContent(settings.reason)
})

function startup() {
  const body = report(warning([both]))
  const reason = 'Copying this setting can prevent startup.'
  body.settings = { ...settings, status: 'warn', reason, rows: [{
    name: 'io_workers', setting: '3', object: 'server',
    source: 'configuration file', change: 'Remove it before copying.',
  }] }
  body.checklist = plan(clear + '. ' + reason)
  return body
}

it('keeps the setting review after removing a stale clean preface to the first step', async () => {
  const body = { ...verified19, ...startup() }
  delete body.settings.title
  await show(body)
  publisherReview(body.replica_identity, 'warn')
  rowFor(both)
  expect(care()).toHaveTextContent('io_workers')
  expect(care()).toHaveTextContent('Remove it before copying.')
  expect(steps()[0]).toHaveTextContent(body.settings.reason)
})

const settingsCases = [
  ['restore', restore, 'U6 ' + settings.title + ' (1)', removal],
  ['startup', startup, clear, both],
]

it.each(settingsCases)('rejects a titled %s check with stale advice', async (_, make) => {
  const body = make()
  await openPage().take()(body)
  expect(screen.getByRole('alert')).toHaveTextContent(/settings check/i)
  expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled()
  expect(document.body).not.toHaveTextContent(body.checklist[0].detail)
  expect(document.body).not.toHaveTextContent(assurance)
})

it.each(settingsCases)('keeps titled %s advice beside the publisher review',
  async (_, make, action, row) => {
    const body = { ...verified19, ...make() }
    body.checklist[0].detail = action
    const practice = 'Upgrade a copy. Compare pg_column_compression on stored, ' +
      'non-NULL column values.'
    body.checklist[4].detail = practice
    await show(body)
    publisherReview(body.replica_identity, body.settings.status, practice)
    rowFor(row)
    const blocked = body.settings.status === 'block'
    expect(blocked ? blockers() : care()).toHaveTextContent(body.settings.reason)
    expect(care()).toHaveTextContent(body.settings.rows[0].change)
    if (blocked) expect(steps()[0]).toHaveTextContent(action)
  })

function scopedPass() {
  expect(blockers()).toHaveTextContent('The checks for shop found no blockers.')
  expect(steps()[0]).toHaveTextContent('Rehearse the upgrade on a full copy.')
  expect(steps()[0]).not.toHaveTextContent(clear)
}

it('preserves a clean historical response with neither the new field nor a method', async () => {
  const body = observed()
  delete body.method
  await show(body)
  scopedPass()
  expect(care()).toHaveTextContent('pg_sage checks casts and btree_gist indexes in shop only.')
  expect(within(care()).queryAllByRole('listitem')).toHaveLength(0)
  expect(within(care()).queryAllByRole('row')).toHaveLength(0)
  expect(document.body).not.toHaveTextContent(pass.reason)
})

it('preserves an older unverified U1 and existing replication details', async () => {
  const body = report(gap({ ...pass, status: 'unknown' }, gaps.base))
  delete body.replica_identity
  body.source = { major: 16, version_num: 160011 }
  body.slot_plan = { ...known, total: 1, items: [{
    name: 'orders_feed', kind: 'subscription', enabled: false,
    consumer: 'shop', step: 'Preserve the subscription state.',
  }] }
  body.checklist[3].detail = 'orders_feed'
  await show(body)
  expect(blockers()).toHaveTextContent('Unverified checks include U1.')
  expect(steps()[0]).toHaveTextContent(/verify U1/i)
  expect(care()).toHaveTextContent(/orders_feed.*disabled subscription/i)
  expect(document.body).not.toHaveTextContent(assurance)
})

function recheck() {
  const alert = screen.getByRole('alert')
  expect(alert).toBeVisible()
  expect(alert).toHaveTextContent(/table|replica|publisher|publication|method/i)
  const retry = screen.getByRole('button', { name: 'Retry' })
  expect(retry).toBeEnabled()
  expect(document.body).not.toHaveTextContent(assurance)
  expect(document.body).not.toHaveTextContent(pass.reason)
  expect(document.body).not.toHaveTextContent(update.cause)
  return retry
}

const one = warning([update])
const corrupt = [
  ['a different check', { id: 'U6' }],
  ['an unsupported status', { status: 'ready' }],
  ['a logical blocker on pg_upgrade', { status: 'block' }],
  ['a pass with rows', { ...pass, rows: [update] }],
  ['a warning with no observations', { total: 0, rows: [] }],
  ['a negative total', { total: -1 }],
  ['a string total', { total: '1' }],
  ['a smaller total than the sample', { rows: [ordinary, update] }],
  ['a missing sample', { rows: null }],
  ['a null row', { rows: [null] }],
  ['a blank table', { rows: [{ ...update, table: '  ' }] }],
  ['a blank reason', { reason: '  ' }],
  ['an unread check with positive evidence', { status: 'unknown' }],
  ['a missing FULL cause', { rows: [{ ...update, cause: undefined }] }],
  ['a blank FULL cause', { rows: [{ ...update, cause: '   ' }] }],
  ['a list in place of the FULL cause', { rows: [{ ...update, cause: [update.cause] }] }],
  ['an unrecognized mode', { rows: [{ ...update, replica_identity: 'partial' }] }],
  ['a repeated table', { total: 2, rows: [update, { ...update }] }],
  ['opposing modes for one table', {
    total: 2, rows: [update, { ...disabled, table: update.table }],
  }],
]

it.each(corrupt)('asks for a fresh check for %s', async (_, changes) => {
  await openPage().take()(report({ ...one, ...changes }))
  recheck()
})

it.each([
  ['a complete warning marked unverified', {
    ...report(gap(one, gaps.base)), replica_identity: one,
  }],
  ['a missing gap in the summary', { ...report(one), replica_identity: gap(one, gaps.base) }],
  ['a logical plan on the default request', { ...report(one), method: 'logical' }],
  ['a clean check listed as a blocker', {
    ...report(pass), blockers: { state: 'known', summary: '1 blockers',
      items: [{ check: 'U1', total: 1, title: one.title, reason: one.reason }] },
  }],
])('prompts for recheck when the response has %s', async (_, body) => {
  await openPage().take()(body)
  recheck()
})

it('retries the original request and replaces contradictory evidence with a clean result',
  async () => {
    const page = openPage()
    await page.take()(report({ ...one, total: 0 }))
    fireEvent.click(recheck())
    await page.take()(observed(pass))
    expect(screen.queryByRole('alert')).toBeNull()
    scopedPass()
    expect(care()).toHaveTextContent(pass.reason)
    expect(document.body).not.toHaveTextContent(update.cause)
  })

it('keeps the new database warning after the prior database finishes late', async () => {
  const page = openPage()
  const late = page.take()
  page.switchTo('warehouse')
  expect(document.body).toHaveTextContent('The database changed.')
  expect(screen.queryByRole('status')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Check again' }))
  const next = warning([removal])
  await page.take('warehouse')({
    ...observed(next), requested_database: 'warehouse', database: 'warehouse',
  })
  rowFor(removal)
  await late(report(one))
  expect(screen.getByRole('heading', { level: 2 })).toHaveTextContent('warehouse')
  publisherReview(next)
  rowFor(removal)
  expect(document.body).not.toHaveTextContent(update.cause)
})
