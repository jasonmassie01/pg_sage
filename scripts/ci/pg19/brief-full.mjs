import { chromium } from '@playwright/test'
import { captureGuide } from './brief-guide.mjs'

const major = Number(process.argv[2])
const origin = 'http://127.0.0.1:56043'
const api = origin + '/api/v1/databases/shop/upgrade-brief'
const methodLabel = 'Upgrade method'
const peerLabel = 'Compare extensions with a database at that version'
const methods = ['pg_upgrade', 'logical', 'blue_green']
const table = 'public."Parcel  Ledger"'
const routine = 'public.walk_probe(integer)'
const advice = ' can fail with an explicit publication column list.'
const cases = ['UPDATE', 'DELETE', 'UPDATE and DELETE', '']
const audit = {
  Browser: 'chromium', Version: '', Views: 0, PageErrors: 0, HorizontalOverflow: 0, Readings: [],
}
let step = 0
let stage = 'setup'
let requests = 0

function requireValue(ok, name) {
  if (!ok) {
    stage = name
    throw new Error(name)
  }
}

function control(page, name) {
  return page.getByRole('combobox', { name, exact: true })
}

function section(page, name) {
  return page.getByRole('heading', { name, exact: true }).locator('..')
}

async function select(page, method) {
  if (step === 8) {
    const response = await page.goto(origin + '/')
    requireValue(response?.ok(), 'load-page')
  } else if (step === 9) {
    await control(page, peerLabel).selectOption('peer19')
  } else {
    await control(page, methodLabel).selectOption(method)
  }
}

async function request(page, method, peer) {
  stage = 'request'
  const [response] = await Promise.all([
    page.waitForResponse(r => r.url().split('?')[0] === api, { timeout: 20000 }),
    select(page, method),
  ])
  requireValue(response.status() === 200 && response.request().method() === 'GET', 'response')
  const query = new URL(response.url()).searchParams
  requireValue(query.get('method') === method && query.size === (peer ? 2 : 1) &&
    query.get('target_database') === (peer || null), 'query')
  stage = 'decode'
  const b = await response.json()
  requireValue(b.requested_database === 'shop' && b.database === 'astra_operator_source', 'source')
  requireValue(b.method === method && (b.target_database ?? '') === peer, 'method')
  requireValue(b.source.major === major && b.target.major === 19 && b.newest_major === 19, 'major')
  requireValue(b.stored === true && b.brief_id === step && !b.store_error, 'save')
  return b
}

function checkGroup(b, c, blocked) {
  const list = b.blockers.items.filter(row => row.check === c.id)
  requireValue(!(b.blockers.unknown_checks ?? []).includes(c.id) && !c.incomplete &&
    !c.sqlstate && !c.skipped?.length && list.length === Number(blocked), 'missing-' + c.id)
  if (blocked) {
    const [item] = list
    requireValue(item.title === c.title && item.reason === c.reason &&
      item.total === c.total, 'group-' + c.id)
  }
  const detail = b.checklist[0].detail
  const label = c.id + ' ' + c.title + ' (' + c.total + ')'
  const tokens = detail.match(/\bU[0-9]+\b/g) ?? []
  requireValue(tokens.filter(id => id === c.id).length === Number(blocked) &&
    detail.includes(label) === blocked, 'step-' + c.id)
}

function tables(b, expected, physical) {
  const c = b.replica_identity
  const count = expected ? 2 : 1
  requireValue(c?.id === 'U1' && c.status === (physical ? 'warn' : 'block'), 'u1-status')
  requireValue(c.total === count && c.rows?.length === count, 'u1-total')
  const title = expected
    ? 'Publisher writes at risk'
    : 'Tables without a primary key or replica identity'
  requireValue(c.title === title, 'u1-title')
  const legacy = c.rows.find(row => row.table === 'sage.facts')
  requireValue(legacy?.replica_identity === 'default' && !legacy.cause, 'u1-default')
  const risk = c.rows.find(row => row.table === table)
  if (expected) {
    requireValue(risk?.replica_identity === 'full' && risk.cause === expected + advice, 'u1-cause')
  }
  const why = c.reason
  requireValue(why.includes('No usable replica identity on 1 table.') &&
    why.includes('Publication columns conflict with FULL on 1 table.') === Boolean(expected) &&
    why.includes('UPDATE or DELETE') && why.includes('fail on the publisher') &&
    why.includes('INSERT succeeds') && why.includes('on a copy.'), 'u1-advice')
  requireValue(why.includes('pg_upgrade can copy the data as is.') === physical &&
    why.includes('This plan needs to replicate updates and deletes.') !== physical, 'u1-method')
  checkGroup(b, c, !physical)
}

function settings(b, physical) {
  const c = b.settings
  requireValue(c?.id === 'U6' && c.status === (physical ? 'block' : 'warn') &&
    c.total === 1 && c.rows?.length === 1, 'u6-status')
  const [row] = c.rows
  requireValue(row.source === 'routine' && row.object === routine &&
    row.name === 'escape_string_warning' && row.setting === 'on', 'u6-source')
  const change = 'removed in PostgreSQL 19. Reset the setting even when its value is on.'
  requireValue(row.change === change, 'u6-change')
  checkGroup(b, c, physical)
}

// Return the rendered text only when every nonblank fragment fits horizontally.
// Permit vertical page scrolling. Refuse hidden text or clipped descendants.
function readable(root) {
  function fits(rect, parent) {
    if (rect.left < -1 || rect.right > document.documentElement.clientWidth + 1) return false
    for (let node = parent; node && node !== document.body; node = node.parentElement) {
      const style = getComputedStyle(node)
      const box = node.getBoundingClientRect()
      if (style.overflowX !== 'visible' &&
        (rect.left < box.left - 1 || rect.right > box.right + 1)) return false
      if (style.overflowY !== 'visible' &&
        (rect.top < box.top - 1 || rect.bottom > box.bottom + 1)) return false
    }
    return rect.width > 0 && rect.height > 0
  }
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT)
  while (walker.nextNode()) {
    const text = walker.currentNode
    if (!text.data.trim()) continue
    const el = text.parentElement
    if (!el.checkVisibility({ opacityProperty: true, visibilityProperty: true })) return ''
    const range = document.createRange()
    range.selectNodeContents(text)
    const rects = Array.from(range.getClientRects()).filter(r => r.width > 0)
    if (!rects.length || !rects.every(r => fits(r, el))) return ''
  }
  return root.innerText.trim()
}

async function visible(locator, name) {
  stage = name
  const text = await locator.evaluate(readable)
  requireValue(text, name)
  return text
}

async function displayedTable(page, c, expected, physical) {
  const title = physical ? 'Replication warning' : 'Tables blocking this plan'
  const opposite = physical ? 'Tables blocking this plan' : 'Replication warning'
  const panel = section(page, title)
  const text = await visible(panel, 'table-panel')
  requireValue(!await section(page, opposite).count() &&
    text.includes(c.reason) === physical, 'table-status')
  const rows = panel.getByRole('listitem')
  requireValue(await rows.count() === c.total, 'table-count')
  const names = []
  for (let i = 0; i < c.total; i++) {
    const row = rows.nth(i)
    const name = await visible(row.locator('bdi'), 'literal-name')
    const item = await visible(row, 'table-row')
    const detail = name === table ? 'FULL · ' + expected + advice : 'DEFAULT · No primary key'
    requireValue(item === name + ' · ' + detail, 'table-detail')
    names.push(name)
  }
  requireValue(names.includes('sage.facts') && names.includes(table) === Boolean(expected),
    'table-names')
  if (!expected) return 'ok'
  const op = text.match(/FULL · (UPDATE and DELETE|UPDATE|DELETE) can fail/)
  requireValue(op?.[1] === expected, 'visible-operation')
  return { UPDATE: 'U', DELETE: 'D', 'UPDATE and DELETE': 'UD' }[op[1]]
}

async function displayedSetting(page, c, physical) {
  const panel = section(page, 'Settings to review')
  const text = await visible(panel, 'setting-panel')
  requireValue(text.includes(c.reason) !== physical, 'setting-status')
  const item = await visible(panel.getByRole('listitem'), 'setting-row')
  const value = item.match(/\bescape_string_warning\s*=\s*(on|off)\b/)
  requireValue(value?.[1] === 'on' && item.includes(routine) && item.includes(c.rows[0].change),
    'setting-value')
  return value[1]
}

async function displayedPlan(page, b, expected, physical) {
  const blockers = await visible(section(page, 'What blocks it'), 'blockers')
  const first = section(page, 'Steps').getByRole('listitem').first()
  const detail = await visible(first, 'first-step')
  requireValue(detail.includes(b.checklist[0].detail), 'resolution')
  requireValue(blockers.includes(b.replica_identity.reason) !== physical &&
    blockers.includes(b.settings.reason) === physical, 'blocker-reasons')
  const body = await page.locator('body').innerText()
  const receipt = 'Saved as revision ' + step + '.'
  requireValue(body.includes(receipt) &&
    body.match(/(?:Saved as|Reused) revision \d+\./g)?.length === 1, 'shown-revision')
  requireValue(body.split('sage.facts').length === 2 && body.split(routine).length === 2 &&
    body.split(table).length === (expected ? 2 : 1), 'shown-once')
  requireValue(!/Not checked: U[16]\b|nothing found that blocks it|no blockers found/i.test(body),
    'false-clear')
  if (!expected) {
    requireValue(!/Parcel\s+Ledger|FULL ·|explicit publication column list|Publisher writes at risk/
      .test(body), 'stale-full')
  }
  const mixed = !physical && b.target_database === 'peer19'
  requireValue(detail.includes('1 blocked, 1 more to review') === mixed, 'extension-check')
}

async function observe(page, b, expected, width) {
  stage = 'layout'
  await page.setViewportSize({ width, height: 850 })
  const overflow = await page.evaluate(() => {
    const root = document.documentElement
    return Math.max(0, root.scrollWidth - root.clientWidth)
  })
  audit.HorizontalOverflow += overflow
  requireValue(!overflow && !await page.getByRole('alert').count(), 'page-state')
  requireValue(await control(page, methodLabel).inputValue() === b.method &&
    await control(page, peerLabel).inputValue() === (b.target_database ?? '') &&
    await control(page, 'Target version').inputValue() === '19', 'chosen-plan')
  const physical = b.method === methods[0]
  await displayedPlan(page, b, expected, physical)
  const risk = await displayedTable(page, b.replica_identity, expected, physical)
  const value = await displayedSetting(page, b.settings, physical)
  await captureGuide(page, step, width)
  audit.Readings.push([b.brief_id, width, b.replica_identity.status, risk, b.settings.status,
    value].join('-'))
}

async function walk(page) {
  page.setDefaultTimeout(10000)
  page.on('pageerror', () => { audit.PageErrors++ })
  await page.route('**/*', route => {
    const url = route.request().url()
    if (url.split('?')[0] === api) requests++
    if (url.startsWith(origin + '/') || url.startsWith('data:')) return route.continue()
    audit.PageErrors++
    return route.abort()
  })
  for (step = 8; step <= 20; step++) {
    const method = step === 8 ? methods[0] : methods[(step - 9) % 3]
    const peer = step === 8 ? '' : 'peer19'
    const phase = Math.floor(Math.max(0, step - 9) / 3)
    const expected = major === 14 ? '' : cases[phase]
    const b = await request(page, method, peer)
    const physical = method === methods[0]
    tables(b, expected, physical)
    settings(b, physical)
    stage = 'receipt'
    await page.getByText('Saved as revision ' + step + '.', { exact: true }).waitFor()
    for (const width of [390, 1280]) await observe(page, b, expected, width)
    audit.Views++
    requireValue(requests === audit.Views && !audit.PageErrors, 'traffic')
  }
}

async function run() {
  stage = 'browser-start'
  const browser = await chromium.launch({ executablePath: process.argv[3], headless: true })
  try {
    audit.Version = browser.version()
    await walk(await browser.newPage())
  } finally {
    await browser.close()
  }
  requireValue(requests === 13 && !audit.PageErrors && audit.Readings.length === 26, 'complete')
  const output = JSON.stringify(audit) + '\n'
  requireValue(Buffer.byteLength(output) <= 2048, 'audit-size')
  process.stdout.write(output)
}

try {
  await run()
} catch (error) {
  if (!(error instanceof Error)) throw error
  process.stderr.write('step=' + step + ' check=' + stage + '\n')
  process.exitCode = 1
}
