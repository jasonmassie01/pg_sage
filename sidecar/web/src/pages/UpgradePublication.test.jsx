import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import { verified19 } from './upgradeEvidence.fixture'

const inPlace = 'pg_upgrade'
const title = 'Tables without a primary key or replica identity'
const known = { state: 'known', items: [] }
const clear = /nothing found that blocks it|no blockers found|found no blockers/i
const saved = /\bsaved\b.{0,24}\b428\b/i
const plain = { table: 'audit."Open Shift"', replica_identity: 'default' }
const disabled = { table: 'audit."Open  Shift"', replica_identity: 'nothing' }
const gap = 'Some publisher tables could not be read. Repeat the inventory on a fresh copy.'
const pass = {
  id: 'U1', title, status: 'pass', total: 0, rows: [],
  reason: 'every replicated table has a replica identity logical replication can use',
}
const setting = {
  id: 'U6', title: 'Settings the target removed or renamed', status: 'block', total: 1,
  reason: 'Stored settings can stop pg_upgrade during restore even if its check succeeds.',
  rows: [{
    name: 'escape_string_warning', source: 'routine', object: 'batch.stamp(integer)',
    setting: 'off', change: 'Removed in PostgreSQL 19. Reset this setting.',
  }],
}

// Synthetic reasons exercise the supplied text independently of any particular server wording.
function finding(status, rows, { total = rows.length, incomplete = false } = {}) {
  const impact = status === 'warn' ? 'Review before copying with pg_upgrade.' :
    'This plan requires usable row identities.'
  const writes = 'Published UPDATE and DELETE can fail even when INSERT succeeds.'
  const reason = [impact, writes, incomplete && gap].filter(Boolean).join(' ')
  return { ...pass, status, reason, rows, total, ...(incomplete && { incomplete }) }
}

function brief(check, method = inPlace, settings) {
  const checks = [check, settings].filter(Boolean)
  const items = checks.filter(c => c.status === 'block').map(c => ({
    check: c.id, title: c.title, reason: c.reason, total: c.total,
  }))
  const missing = checks.filter(c => c.incomplete || c.status === 'unknown')
  const blockers = { ...known, items, summary: items.length ? '1 blocker' : 'no blockers found' }
  let detail = items.length ? items.map(b => b.check + ' ' + b.title + ' (' + b.total + ')')
    .join('; ') : blockers.summary
  if (missing.length) {
    blockers.state = 'unknown'
    blockers.unknown_checks = missing.map(c => c.id)
    blockers.reason = 'Verify ' + missing.map(c => c.id + ' ' + c.title).join(', ') +
      ' before upgrading.'
    blockers.summary = 'Checks incomplete' + (items.length ? ' with 1 confirmed blocker' : '')
    detail = blockers.reason + (items.length ? ' Resolve ' + detail + '.' : '')
  }
  return {
    requested_database: 'shop', database: 'warehouse', method,
    source: { major: 18, version_num: 180004 }, target: { major: 19 }, newest_major: 19,
    blockers, ...(settings && { settings }), replica_identity: check,
    extension_path: known, slot_plan: known, collation_reindex: known, query_time_share: known,
    brief_id: 428, stored: true, stored_at: '2026-12-01T18:00:00Z',
    checklist: [{
      order: 1, step: 'resolve_blockers', owner: 'operator', title: 'Resolve the blockers', detail,
    }],
  }
}

function observed(check) {
  return { ...verified19, ...brief(check) }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

// Only fetch is replaced. Even superseded requests may complete.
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
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
  function take(method) {
    expect(queue).toHaveLength(1)
    const call = queue.shift()
    expect(call.url).toBe('/api/v1/databases/shop/upgrade-brief?method=' + method)
    expect(call.init?.method ?? 'GET').toBe('GET')
    return call
  }
  function choose(method) {
    const control = screen.getByRole('combobox', { name: 'Upgrade method' })
    fireEvent.change(control, { target: { value: method } })
    return take(method)
  }
  return { take, choose, queue }
}

async function load(body) {
  const page = openPlan()
  const initial = page.take(inPlace)
  if (body.method === inPlace) await initial.reply(body)
  else {
    await initial.reply(brief())
    await page.choose(body.method).reply(body)
  }
  expect(page.queue).toHaveLength(0)
  return page
}

const section = name => screen.getByRole('heading', { name }).parentElement
const blockers = () => section('What blocks it')
const steps = () => section('Steps')

// Compare visible groups without prescribing a row tag, a new heading or presentation order.
// Normal flow collapses repeated spaces. A quoted identifier must remain distinguishable.
function visible() {
  const groups = []
  function read(node, whitespace) {
    if (node.nodeType === Node.TEXT_NODE) {
      const literal = /^(pre|pre-wrap|break-spaces)$/.test(whitespace)
      return literal ? node.data : node.data.replace(/[ \t\r\n]+/g, ' ')
    }
    if (node.nodeType !== Node.ELEMENT_NODE) return ''
    const style = getComputedStyle(node)
    if (node.hidden || style.display === 'none' || style.visibility === 'hidden' ||
        style.opacity === '0' || node.matches('details:not([open]) > :not(summary)')) return ''
    const mode = style.whiteSpace || whitespace
    const text = Array.from(node.childNodes, child => read(child, mode)).join(' ').trim()
    if (text) groups.push(text)
    return text
  }
  const all = read(document.body, 'normal')
  return { groups, all }
}

function evidence(body) {
  const check = body.replica_identity
  const { all, groups } = visible()
  expect(all).toContain(check.reason)
  for (const row of check.rows) {
    const peers = check.rows.filter(other => other !== row)
    const mode = new RegExp('\\b' + row.replica_identity + '\\b', 'i')
    const matches = groups.filter(text => text.includes(row.table) && mode.test(text) &&
      !peers.some(other => text.includes(other.table)))
    expect(matches.length, row.table).toBeGreaterThan(0)
    // The generic U1 title lists both cases. Only row-specific explanations count.
    const detail = matches.join(' ').replaceAll(title, '').replaceAll(check.reason, '')
    if (row.replica_identity === 'default') {
      expect(detail).toMatch(/DEFAULT.*No usable primary key/i)
    } else {
      expect(detail).toMatch(/NOTHING.*Row identity disabled/i)
      expect(detail).not.toMatch(/primary key/i)
    }
  }
  return all
}

function review(body) {
  const summary = 'No confirmed blockers. Review publisher writes before copying.'
  expect(blockers()).toHaveTextContent(summary)
  expect(blockers()).not.toHaveTextContent(body.replica_identity.reason)
  expect(steps()).toHaveTextContent('Test the affected publisher writes on a copy before cutover.')
  expect(steps()).not.toHaveTextContent(/U1\b/)
  expect(document.body).not.toHaveTextContent(clear)
}

function blocked(body) {
  expect(blockers()).toHaveTextContent(body.replica_identity.reason)
  expect(steps()).toHaveTextContent(body.checklist[0].detail)
  expect(document.body).not.toHaveTextContent(clear)
  return evidence(body)
}

function unresolved(body) {
  expect(blockers()).toHaveTextContent(/\bU1\b/)
  expect(steps()).toHaveTextContent(body.checklist[0].detail)
  expect(document.body).not.toHaveTextContent(clear)
  expect(document.body).not.toHaveTextContent(pass.reason)
}

async function reject(body) {
  await load(body)
  expect(screen.getByRole('alert')).toBeVisible()
  expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled()
  expect(document.body).not.toHaveTextContent(clear)
  expect(document.body).not.toHaveTextContent(saved)
  expect(document.body).not.toHaveTextContent(pass.reason)
}

it('P01 pairs names differing by one space with the correct mode and warning', async () => {
  const body = observed(finding('warn', [plain, disabled]))
  await load(body)
  expect(evidence(body)).toMatch(saved)
  review(body)
})

it('P02 shows explicit NOTHING as a logical blocker without assuming a missing key', async () => {
  const body = brief(finding('block', [disabled]), 'logical')
  await load(body)
  blocked(body)
})

it('P03 keeps a blue green blocker and the reused revision with its table', async () => {
  const body = { ...brief(finding('block', [plain]), 'blue_green'), stored: false }
  await load(body)
  expect(blocked(body)).toMatch(/\breused\b.{0,24}\b428\b/i)
  expect(document.body).not.toHaveTextContent(saved)
})

it('P04 keeps a settings blocker separate from an in-place replication warning', async () => {
  const body = brief(finding('warn', [plain]), inPlace, setting)
  await load(body)
  expect(evidence(body)).toContain(setting.rows[0].object)
  expect(blockers()).toHaveTextContent(setting.reason)
  expect(blockers()).not.toHaveTextContent(body.replica_identity.reason)
  expect(steps()).toHaveTextContent(body.checklist[0].detail)
  expect(steps()).toHaveTextContent('Test the affected publisher writes on a copy before cutover.')
  expect(steps()).not.toHaveTextContent(/U1\b/)
  expect(document.body).not.toHaveTextContent(clear)
})

it('P05 reports 50 shown out of 53 and keeps exactly the supplied names', async () => {
  const rows = Array.from({ length: 50 }, (_, n) => ({
    ...plain, table: 'branch.batch_' + String(n).padStart(2, '0'),
  }))
  const body = brief(finding('block', rows, { total: 53 }), 'logical')
  await load(body)
  const all = blocked(body)
  expect(all).toMatch(/\b50\b.{0,26}\b53\b|\b53\b.{0,26}\b50\b/)
  expect((all.match(/branch\.batch_\d+/g) ?? []).sort()).toEqual(rows.map(row => row.table))
})

it('P06 keeps a partial warning and the issuer gap while verification is open', async () => {
  const body = brief(finding('warn', [plain], { incomplete: true }))
  await load(body)
  unresolved(body)
  expect(evidence(body)).toContain(gap)
  expect(blockers()).not.toHaveTextContent(body.replica_identity.reason)
})

it('P07 retains both a confirmed logical blocker and the unresolved check', async () => {
  const body = brief(finding('block', [disabled], { incomplete: true }), 'logical')
  await load(body)
  unresolved(body)
  expect(blocked(body)).toContain(gap)
})

it('P08 preserves the failed read reason with zero rows and no incomplete flag', async () => {
  const reason = "pg_sage could not read this check's catalog data: statement timeout"
  const body = brief({ ...pass, status: 'unknown', reason, sqlstate: '57014' })
  await load(body)
  unresolved(body)
  expect(visible().all).toContain(reason)
})

it('P09 shows an observed empty check and directs rehearsal of a full copy', async () => {
  await load(observed(pass))
  expect(visible().all).toContain(pass.reason)
  expect(blockers()).toHaveTextContent('The checks for shop found no blockers.')
  expect(steps()).toHaveTextContent('Rehearse the upgrade on a full copy.')
  expect(document.body).not.toHaveTextContent(/verify U1|not checked: U1/i)
})

it('P10 leaves an older receipt and U6 usable without claiming U1 passed', async () => {
  const body = brief(undefined, inPlace, setting)
  await load(body)
  expect(blockers()).toHaveTextContent(setting.reason)
  const first = within(steps()).getByRole('listitem')
  expect(first).toBeVisible()
  expect(first).toHaveTextContent('U6 ' + setting.title + ' (1)')
  const { all } = visible()
  expect(all).toMatch(saved)
  expect(all).toContain(setting.rows[0].object)
  expect(all).not.toContain(pass.reason)
  expect(all).not.toMatch(/\bU1\b/)
})

it('P11 keeps a legacy logical blocker even when the details were never supplied', async () => {
  const check = finding('block', [plain])
  const body = brief(check, 'logical')
  delete body.replica_identity
  await load(body)
  expect(blockers()).toHaveTextContent(check.reason)
  expect(steps()).toHaveTextContent(body.checklist[0].detail)
  expect(document.body).not.toHaveTextContent(plain.table)
  expect(document.body).not.toHaveTextContent(clear)
})

it('P12 clears old names on reselect and ignores an out of order blocker', async () => {
  const before = observed(finding('warn', [plain]))
  const page = await load(before)
  evidence(before)
  review(before)
  const late = page.choose('logical')
  expect(screen.getByRole('status')).toBeVisible()
  expect(visible().all).not.toContain(plain.table)
  const fresh = page.choose(inPlace)
  expect(screen.getByRole('status')).toBeVisible()
  expect(visible().all).not.toContain(plain.table)
  const after = observed(finding('warn', [{ ...plain, table: disabled.table }]))
  await fresh.reply(after)
  expect(evidence(after)).not.toContain(plain.table)
  review(after)
  await late.reply(brief(finding('block', [plain]), 'logical'))
  expect(evidence(after)).not.toContain(plain.table)
  review(after)
  expect(page.queue).toHaveLength(0)
})

it('P13 hides stale rows after a failed change and through a retry', async () => {
  const before = brief(finding('warn', [disabled]))
  const page = await load(before)
  evidence(before)
  await page.choose('logical').reply({ error: 'Inventory unavailable' }, 503)
  expect(screen.getByRole('alert')).toHaveTextContent('Inventory unavailable')
  expect(visible().all).not.toContain(disabled.table)
  fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
  const retry = page.take('logical')
  expect(visible().all).not.toContain(disabled.table)
  await retry.reply(brief(pass, 'logical'))
  expect(screen.queryByRole('alert')).toBeNull()
  expect(visible().all).toContain(pass.reason)
  expect(visible().all).not.toContain(disabled.table)
  expect(page.queue).toHaveLength(0)
})

it('P14 rejects a row with an unrecognized mode', async () => {
  await reject(brief(finding('warn', [{ ...plain, replica_identity: 'other' }])))
})

it('P15 rejects a finding that lost its table name', async () => {
  await reject(brief(finding('warn', [{ ...plain, table: '' }])))
})

it('P16 rejects a short sample before the evidence limit', async () => {
  await reject(brief(finding('warn', [plain], { total: 2 })))
})

it('P17 rejects a pass beside a confirmed U1 blocker', async () => {
  const body = brief(finding('block', [plain]), 'logical')
  await reject({ ...body, replica_identity: pass })
})

it('P18 rejects an unknown check paired with an all clear summary', async () => {
  const check = { ...pass, status: 'unknown', reason: 'Inventory read timed out.' }
  await reject({ ...brief(), replica_identity: check })
})

it('P19 rejects blocker and evidence counts that disagree', async () => {
  const body = brief(finding('block', [plain]), 'logical')
  body.blockers.items[0].total = 3
  await reject(body)
})

it('P20 rejects a U1 blocker with a different issuer reason in the summary', async () => {
  const body = brief(finding('block', [plain]), 'blue_green')
  body.blockers.items[0].reason = 'A different observation.'
  await reject(body)
})
