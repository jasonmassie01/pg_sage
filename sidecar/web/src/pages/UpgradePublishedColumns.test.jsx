import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import { verified19 } from './upgradeEvidence.fixture'

const physical = 'pg_upgrade'
const logical = 'logical'
const blue = 'blue_green'
const method = 'Upgrade method'
const version = 'Target version'
const comparison = 'Compare extensions with a database at that version'
const known = { state: 'known', items: [] }
const clear = 'no blockers found'
const assurance = /nothing found that blocks it|no blockers found|found no blockers/i
const gap = 'The publication inventory is incomplete. Repeat the check on a fresh copy.'
const passed = 'No replica identity issue found on the tables checked.'
const noKey =
  /(no|without|missing|lacks?) (a )?(usable )?primary key|primary key (is )?(absent|missing)/i
const update = {
  table: 'public.parcels', replica_identity: 'full',
  cause: 'UPDATE publication column list omits the tracking number.',
}
const removal = { ...update, cause: 'DELETE publication column list omits the delivery date.' }
const generated = { ...update, cause: 'UPDATE cannot publish the generated column route_code.' }
const empty = { table: 'west.parcels', replica_identity: 'nothing' }
const plain = { table: 'east.parcels', replica_identity: 'default' }

// The server supplies both the check reason and the per-table explanation.
function report(mode, rows, incomplete = false) {
  const title = 'Published writes to check'
  const block = mode !== physical && rows.length > 0
  const status = rows.length ? (block ? 'block' : 'warn') : (incomplete ? 'unknown' : 'pass')
  const total = rows.length
  const risk = 'Published writes can fail even if inserts succeed. Test on a copy.'
  const reason = rows.length ? risk + (incomplete ? ' ' + gap : '') : (incomplete ? gap : passed)
  const item = { check: 'U1', title, reason, total }
  const blockers = { ...known, summary: block ? '1 blocker' : clear, items: block ? [item] : [] }
  let detail = block ? 'U1 ' + title + ' (' + total + ')' : clear
  if (incomplete) {
    blockers.state = 'unknown'
    blockers.unknown_checks = ['U1']
    blockers.reason = 'Verify U1 before upgrading.'
    blockers.summary = 'Checks incomplete' + (block ? ' with 1 confirmed blocker' : '')
    detail = blockers.reason + (block ? ' Resolve ' + detail + '.' : '')
  }
  return {
    requested_database: 'shop', database: 'shop', method: mode,
    source: { major: 17, version_num: 170004 }, target: { major: 19 }, newest_major: 19,
    stored: true, brief_id: 74, stored_at: '2026-11-28T14:00:00Z',
    blockers, extension_path: known, slot_plan: known, collation_reindex: known,
    replica_identity: { id: 'U1', title, reason, status, rows, total, incomplete },
    checklist: [{
      order: 1, step: 'resolve_blockers', owner: 'operator', title: 'Resolve the blockers', detail,
    }],
  }
}

function observed(rows) {
  return { ...verified19, ...report(physical, rows) }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const select = name => screen.getByRole('combobox', { name })
const choose = (name, value) => fireEvent.change(select(name), { target: { value } })
const section = name => screen.getByRole('heading', { name }).parentElement

// Use real page hooks and allow superseded reads to complete.
function openPlanner() {
  const queue = []
  vi.stubGlobal('fetch', (url, init) => new Promise(resolve => {
    queue.push({
      url, init,
      async reply(body, status = 200) {
        await act(async () => { resolve(Response.json(body, { status })) })
      },
    })
  }))
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }, { name: 'peer18' }]} />)
  function take(mode, major, peer) {
    expect(queue).toHaveLength(1)
    const call = queue.shift()
    expect(call.init?.method ?? 'GET').toBe('GET')
    const [path, params] = call.url.split('?')
    expect(path).toBe('/api/v1/databases/shop/upgrade-brief')
    const pairs = [['method', mode]]
    if (major) pairs.push(['target_major', String(major)])
    if (peer) pairs.push(['target_database', peer])
    expect([...new URLSearchParams(params)].sort()).toEqual(pairs.sort())
    return call
  }
  return { take, queue }
}

async function load(body) {
  const page = openPlanner()
  if (body.method !== physical) {
    await page.take(physical).reply(observed([]))
    expect(document.body).toHaveTextContent(passed)
    expect(section('What blocks it')).toHaveTextContent('The checks for shop found no blockers.')
    expect(section('Steps')).toHaveTextContent('Rehearse the upgrade on a full copy.')
    choose(method, body.method)
  }
  await page.take(body.method).reply(body)
  expect(select(method)).toHaveValue(body.method)
  expect(page.queue).toHaveLength(0)
  return page
}

function visible(node) {
  if (node.nodeType === Node.TEXT_NODE) return node.data
  if (node.nodeType !== Node.ELEMENT_NODE) return ''
  const style = getComputedStyle(node)
  if (node.hidden || style.display === 'none' || style.opacity === '0' ||
      style.visibility === 'hidden' || node.matches('details:not([open]) > :not(summary)')) {
    return ''
  }
  return Array.from(node.childNodes, visible).join(' ').replace(/\s+/g, ' ').trim()
}

function rowText(row) {
  const matches = screen.getAllByRole('listitem').map(visible).filter(t => t.includes(row.table))
  expect(matches, row.table).toHaveLength(1)
  return matches[0]
}

function full(row) {
  const text = rowText(row)
  expect(text).toContain(row.cause)
  expect(text).toMatch(/\bFULL\b/i)
  expect(text).not.toMatch(/\b(default|nothing|disabled)\b|no (row|replica) identity/i)
  expect(text).not.toMatch(noKey)
  expect(document.body).not.toHaveTextContent(passed)
  return text
}

function blocked(body) {
  expect(section('What blocks it')).toHaveTextContent(body.replica_identity.reason)
  expect(section('Steps')).toHaveTextContent(body.checklist[0].detail)
  expect(document.body).not.toHaveTextContent(assurance)
}

function hidden() {
  expect(document.body).not.toHaveTextContent(/parcels|revision 74/i)
  expect(document.body).not.toHaveTextContent(assurance)
  expect(document.body).not.toHaveTextContent(passed)
  for (const row of [update, removal, generated]) {
    expect(document.body).not.toHaveTextContent(row.cause)
  }
}

async function reject(body) {
  await load(body)
  expect(screen.getByRole('alert')).toHaveTextContent(/table/i)
  expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled()
  hidden()
}

it('C01 warns about the UPDATE column list on FULL without blocking pg_upgrade', async () => {
  const body = observed([update])
  await load(body)
  full(update)
  expect(document.body).toHaveTextContent(body.replica_identity.reason)
  expect(document.body).toHaveTextContent(/saved as revision 74/i)
  expect(document.body).not.toHaveTextContent(noKey)
  const summary = 'No confirmed blockers. Review publisher writes before copying.'
  expect(section('What blocks it')).toHaveTextContent(summary)
  expect(section('What blocks it')).not.toHaveTextContent(body.replica_identity.reason)
  const action = 'Test the affected publisher writes on a copy before cutover.'
  expect(section('Steps')).toHaveTextContent(action)
  expect(section('Steps')).not.toHaveTextContent(/U1\b/)
  expect(document.body).not.toHaveTextContent(assurance)
})

it('C02 blocks logical replication with the DELETE column list reason on FULL', async () => {
  const body = report(logical, [removal])
  await load(body)
  blocked(body)
  expect(full(removal)).not.toMatch(/\bUPDATE\b/i)
  expect(document.body).not.toHaveTextContent(noKey)
})

it('C03 keeps the generated column reason on a reused blue green blocker', async () => {
  const body = { ...report(blue, [generated]), stored: false }
  await load(body)
  blocked(body)
  expect(full(generated)).not.toMatch(/column list/i)
  expect(document.body).toHaveTextContent(/reused revision 74/i)
  expect(document.body).not.toHaveTextContent(noKey)
})

it('C04 binds two FULL causes and both older modes to distinct tables', async () => {
  const other = { ...generated, table: 'north."Open Parcels"' }
  const body = report(logical, [plain, update, empty, other])
  await load(body)
  blocked(body)
  expect(full(update)).not.toContain(other.cause)
  expect(full(other)).not.toContain(update.cause)
  expect(rowText(plain)).toMatch(/default.*no usable primary key/i)
  expect(rowText(empty)).toMatch(/nothing.*disabled/i)
  expect(rowText(empty)).not.toMatch(/primary key/i)
  for (const row of [plain, empty]) expect(rowText(row)).not.toMatch(/full|column list|route_code/i)
})

it('C05 clears FULL evidence on older rows and a legacy brief with no details', async () => {
  const page = await load(observed([update]))
  full(update)
  choose(method, logical)
  const old = report(logical, [plain, empty])
  await page.take(logical).reply(old)
  blocked(old)
  expect(rowText(plain)).toMatch(/default.*no usable primary key/i)
  expect(rowText(empty)).toMatch(/nothing.*disabled/i)
  expect(rowText(empty)).not.toMatch(/primary key/i)
  expect(document.body).not.toHaveTextContent(update.cause)
  choose(method, blue)
  const legacy = report(blue, [plain])
  delete legacy.replica_identity
  await page.take(blue).reply(legacy)
  expect(section('What blocks it')).toHaveTextContent(legacy.blockers.items[0].reason)
  expect(section('Steps')).toHaveTextContent(legacy.checklist[0].detail)
  expect(document.body).not.toHaveTextContent(/parcels|route_code/i)
  expect(document.body).not.toHaveTextContent(assurance)
  expect(page.queue).toHaveLength(0)
})

it('C06 keeps the unread inventory warning beside a confirmed FULL blocker', async () => {
  const body = report(logical, [update], true)
  await load(body)
  full(update)
  blocked(body)
  expect(section('What blocks it')).toHaveTextContent(body.blockers.reason)
  expect(document.body).toHaveTextContent(gap)
  expect(section('Steps')).toHaveTextContent(/verify U1/i)
})

it('C07 replaces FULL with unknown guidance after an unread inventory', async () => {
  const page = await load(observed([update]))
  full(update)
  choose(method, blue)
  const missing = report(blue, [], true)
  await page.take(blue).reply(missing)
  expect(section('What blocks it')).toHaveTextContent(missing.blockers.reason)
  expect(section('Steps')).toHaveTextContent(missing.checklist[0].detail)
  expect(document.body).toHaveTextContent(gap)
  expect(document.body).not.toHaveTextContent(update.table)
  expect(document.body).not.toHaveTextContent(update.cause)
  expect(document.body).not.toHaveTextContent(assurance)
  expect(page.queue).toHaveLength(0)
})

it('C08 rejects a missing FULL cause even beside a valid older row', async () => {
  await reject(report(physical, [plain, { table: update.table, replica_identity: 'full' }]))
})

it('C09 rejects a whitespace only FULL cause on logical replication', async () => {
  await reject(report(logical, [{ ...removal, cause: ' \t\n ' }]))
})

it('C10 rejects an array in place of the blue green FULL explanation', async () => {
  await reject(report(blue, [{ ...generated, cause: [generated.cause] }]))
})

it('C11 rejects FULL and NOTHING for the same table', async () => {
  await reject(report(logical, [update, { ...empty, table: update.table }]))
})

it('C12 rejects two FULL rows for one table even with different reasons', async () => {
  await reject(report(physical, [update, removal]))
})

it('C13 rejects a FULL warning presented as sufficient for logical replication', async () => {
  await reject({ ...report(physical, [update]), method: logical })
})

it('C14 rejects a clear first step beside a confirmed FULL blocker', async () => {
  const body = report(blue, [removal])
  body.checklist[0].detail = clear
  await reject(body)
})

it('C15 retries the same comparison and replaces the prior FULL cause', async () => {
  const page = await load(observed([update]))
  full(update)
  choose(version, '18')
  const old = { ...report(physical, [removal]), target: { major: 18 } }
  await page.take(physical, 18).reply(old)
  full(removal)
  expect(document.body).not.toHaveTextContent(update.cause)
  choose(comparison, 'peer18')
  await page.take(physical, 18, 'peer18').reply({ error: 'Inventory interrupted' }, 503)
  expect(screen.getByRole('alert')).toHaveTextContent('Inventory interrupted')
  hidden()
  fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
  expect(screen.getByRole('status')).toHaveTextContent(/checking shop/i)
  hidden()
  const next = {
    ...report(physical, [generated]), target: { major: 18 }, target_database: 'peer18',
  }
  await page.take(physical, 18, 'peer18').reply(next)
  expect(screen.queryByRole('alert')).toBeNull()
  full(generated)
  expect(document.body).not.toHaveTextContent(removal.cause)
  expect(select(version)).toHaveValue('18')
  expect(select(comparison)).toHaveValue('peer18')
  expect(page.queue).toHaveLength(0)
})

it('C16 ignores a late FULL cause for the same table after a method change', async () => {
  const page = await load(observed([update]))
  full(update)
  choose(method, logical)
  const late = page.take(logical)
  hidden()
  choose(method, blue)
  hidden()
  const fresh = report(blue, [generated])
  await page.take(blue).reply(fresh)
  full(generated)
  await late.reply(report(logical, [removal]))
  blocked(fresh)
  full(generated)
  expect(document.body).not.toHaveTextContent(removal.cause)
  expect(document.body).not.toHaveTextContent(update.cause)
  expect(select(method)).toHaveValue(blue)
  expect(page.queue).toHaveLength(0)
})
