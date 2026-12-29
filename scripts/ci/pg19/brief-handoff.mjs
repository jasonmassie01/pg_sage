import { isDeepStrictEqual as equal } from 'node:util'
import { chromium } from '@playwright/test'

const major = Number(process.argv[2])
const origin = 'http://127.0.0.1:56043'
const api = '/api/v1/databases/shop/upgrade-brief'
const saved = api + '/history'
const physical = 'pg_upgrade'
const database = 'astra_operator_source'
const openLabel = 'Open saved checklist'
const chooseLabel = 'Open revision 1'
const historyLabel = 'Saved upgrade checklists'
const emptyLabel = 'No matching saved checklist'
const methodLabel = 'Upgrade method'
const journey = ['fresh', 'list', 'detail', 'fresh', 'list', 'detail', 'logical']
const screens = ['source', 'old-list', 'old-detail', 'reload-list', 'reload-detail', 'logical']
const stepNames = [
  'resolve_blockers', 'extension_path', 'reindex_plan', 'slot_plan',
  'rehearsal', 'cutover', 'post_upgrade',
]

function visit() {
  return {
    list: false, manual: false, selected: 0, detail: false, matched: false, shown: false,
    alert: false,
  }
}

const audit = {
  browser: 'chromium', version: '', major, requests: 0, queries: [], statuses: [],
  blocked: 0, pageErrors: 0, source: { saved: false, steps: false, receipt: false, open: false },
  old: visit(), reload: visit(), logical: { empty: false, clear: false },
  widths: [390, 1280], screens: [], overflow: [], clipped: [], issues: [], ok: false,
}
const calls = []
let source
let stage = 'setup'

function check(ok, code) {
  if (!ok && !audit.issues.includes(code)) audit.issues.push(code)
  return Boolean(ok)
}

function query(request) {
  const url = new URL(request.url())
  const path = url.searchParams.has('view') ? saved : api
  if (url.pathname !== path || request.method() !== 'GET' || request.postData() !== null) {
    return 'unexpected'
  }
  const q = url.searchParams
  const method = q.get('method')
  if (q.size === 1 && method === physical) return 'fresh'
  if (q.get('view') !== 'handoff') return 'unexpected'
  if (q.size === 2 && method === physical) return 'list'
  if (q.size === 2 && method === 'logical') return 'logical'
  if (q.size === 3 && method === physical && q.get('revision') === '1') return 'detail'
  return 'unexpected'
}

async function watch(context) {
  context.on('request', request => {
    if (!new URL(request.url()).pathname.startsWith('/api/')) return
    calls.push(request)
    audit.requests++
    audit.queries.push(query(request))
    audit.statuses.push(0)
  })
  context.on('response', response => {
    const index = calls.indexOf(response.request())
    if (index >= 0) audit.statuses[index] = response.status()
  })
  await context.route('**/*', route => {
    const request = route.request()
    const url = new URL(request.url())
    const app = ['/', api, saved].includes(url.pathname) || url.pathname.startsWith('/assets/')
    if (url.origin === origin && app && request.method() === 'GET') return route.continue()
    audit.blocked++
    return route.abort()
  })
}

async function body(index, kind, label) {
  if (!check(audit.queries[index] === kind && audit.statuses[index] === 200, label)) return null
  try {
    return await (await calls[index].response()).json()
  } catch (error) {
    if (!(error instanceof Error)) throw error
    check(false, label + '-json')
    return null
  }
}

function validSource(b) {
  const utc = /^\d{4}-\d{2}-\d{2}T\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/
  return b?.requested_database === 'shop' && b.database === database &&
    b.method === physical && (b.target_database === undefined || b.target_database === '') &&
    b.source?.major === major && b.target?.major === 19 && b.newest_major === 19 &&
    b.stored === true && b.brief_id === 1 && !b.store_error &&
    typeof b.hash === 'string' && /^[0-9a-f]{64}$/.test(b.hash) &&
    utc.test(b.stored_at) && Date.parse(b.stored_at) > 0
}

function validSteps(steps) {
  return Array.isArray(steps) && steps.length === stepNames.length &&
    steps.every((row, i) => row?.order === i + 1 && row.step === stepNames[i] &&
      row.owner === ([2, 6].includes(i) ? 'pg_sage' : 'operator') &&
      typeof row.title === 'string' && row.title.trim() &&
      typeof row.detail === 'string' && row.detail.trim() &&
      equal(Object.keys(row).sort(), ['detail', 'order', 'owner', 'step', 'title']))
}

function expected(method) {
  const revisions = method === physical ? [{
    id: '1', stored_at: source?.stored_at, source_major: major, target_major: 19,
    hash: source?.hash,
  }] : []
  return {
    requested_database: 'shop', database, current_major: 19, newest_major: 19,
    method, target_database: '', revisions, more: false,
  }
}

function role(page, type, name) {
  return page.getByRole(type, { name, exact: true })
}

async function appeared(locator) {
  try {
    await locator.waitFor({ state: 'visible' })
    return true
  } catch (error) {
    if (!(error instanceof Error) || error.name !== 'TimeoutError') throw error
    return false
  }
}

// This function runs in Chromium. Measure individual text fragments and active controls.
// Vertical scrolling of the document is fine. A hidden or clipped instruction is not readable.
function measure() {
  const root = document.documentElement
  let clipped = 0
  function fits(rect, element) {
    if (rect.left < -1 || rect.right > root.clientWidth + 1) return false
    for (let el = element; el && el !== document.body; el = el.parentElement) {
      const style = getComputedStyle(el)
      const box = el.getBoundingClientRect()
      if (style.overflowX !== 'visible' &&
          (rect.left < box.left - 1 || rect.right > box.right + 1)) return false
      if (style.overflowY !== 'visible' &&
          (rect.top < box.top - 1 || rect.bottom > box.bottom + 1)) return false
    }
    return rect.width > 0 && rect.height > 0
  }
  const visible = el => el.checkVisibility({ opacityProperty: true, visibilityProperty: true })
  for (const el of document.querySelectorAll('button,select,a[href]')) {
    if (visible(el) && !fits(el.getBoundingClientRect(), el.parentElement)) clipped++
  }
  const walk = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
  for (let node = walk.nextNode(); node; node = walk.nextNode()) {
    const el = node.parentElement
    if (!node.data.trim() || el.closest('select,script,style')) continue
    if (!visible(el)) {
      if (el.getClientRects().length) clipped++
      continue
    }
    const range = document.createRange()
    range.selectNodeContents(node)
    const boxes = Array.from(range.getClientRects()).filter(r => r.width > 0)
    if (!boxes.length || boxes.some(r => !fits(r, el))) clipped++
  }
  const find = selector => Array.from(document.querySelectorAll(selector)).filter(visible)
  const values = find('select').map(el => el.value)
  const items = find('ol > li').map(el => el.innerText)
  const buttons = find('button').map(el => el.innerText.trim())
  return {
    clipped, overflow: Math.max(0, root.scrollWidth - root.clientWidth), values, items, buttons,
    text: document.body.innerText.replace(/\s+/g, ' '), lists: find('ol').length,
    errors: find('[role="alert"]').length,
  }
}

async function views(page, name) {
  audit.screens.push(name)
  const result = []
  for (const width of audit.widths) {
    await page.setViewportSize({ width, height: 850 })
    const v = await page.evaluate(measure)
    audit.overflow.push(v.overflow)
    audit.clipped.push(v.clipped)
    check(!v.overflow && !v.clipped, name + '-geometry')
    result.push(v)
  }
  return result
}

async function readSource(page) {
  stage = 'source'
  const index = audit.requests
  check((await page.goto(origin + '/'))?.ok(), 'source-page')
  const ready = await appeared(role(page, 'heading', 'Steps'))
  source = await body(index, 'fresh', 'source-response')
  const s = audit.source
  s.saved = check(validSource(source), 'source-save')
  s.steps = check(validSteps(source?.checklist), 'source-steps')
  const pair = await views(page, stage)
  s.receipt = check(ready && pair.every(v => !v.errors &&
    /\bSaved as revision 1\./.test(v.text) && v.text.includes('shop runs Postgres ' + major) &&
    v.values.includes(physical) && v.values.includes('') && v.values.includes('19') &&
    v.items.length === 7 && s.steps &&
    v.items.every((row, i) => row.includes(source.checklist[i].detail))), 'source-receipt')
  const open = role(page, 'button', openLabel)
  s.open = check(pair.every(v => v.buttons.includes(openLabel)) &&
    await open.isVisible() && await open.isEnabled(), 'source-open')
  check(audit.requests === index + 1, 'source-extra')
  if (!s.open) return
  await page.setViewportSize({ width: 390, height: 850 })
  await history(page, 'old', open)
}

function historyText(v, method) {
  const { text, values, buttons } = v
  const proof = /(?:does not|is not|cannot|can['’]t|doesn['’]t|isn['’]t|won['’]t|no)\s+/
  const meaning = /(?:prove|confirm|verify|show|proof|tell|establish)[^.]{0,100}(ran|used|run|did)/
  const live = /What blocks it|What needs care|Saved as revision|Reused revision/
  const stale = text.includes('shop runs Postgres ' + major + '.')
  const claim = /no blockers found|nothing found that blocks|ready to upgrade|safe to proceed/i
  const action = /^(apply|approve|execute|run|start|upgrade|cut over|switch over)\b/i
  const shownMethod = method === physical ? /\bpg_upgrade\b/i : /\blogical\b/i
  const lower = text.toLowerCase()
  const disclaimer = lower.split(/[.!?]/).some(s => proof.test(s) && meaning.test(s))
  return text.includes(historyLabel) && text.includes('Historical only') && disclaimer &&
    /\bshop\b/.test(text) && text.includes(database) &&
    /(?:postgres(?:ql)?|pg|current|server|major|version|now)\D{0,30}19\b/i.test(text) &&
    (values.includes(method) || (!values.length && shownMethod.test(text))) &&
    (values.includes('') || /\bno comparison\b|comparison\W+none\b/i.test(text)) &&
    buttons.includes('Check again') && !buttons.some(s => action.test(s)) &&
    !stale && !live.test(text) && !claim.test(text) && !v.errors
}

function noSteps(v) {
  return !v.items.length && !/\bSaved revision \d+/.test(v.text) &&
    audit.source.steps && !source.checklist.some(step =>
      v.text.includes(step.title) || v.text.includes(step.detail))
}

function offered(v, fresh) {
  const time = source?.stored_at
  if (typeof time !== 'string') return false
  const date = new Date(time)
  if (!Number.isFinite(date.getTime())) return false
  const read = (locale, options) => date.toLocaleDateString(locale, { ...options, timeZone: 'UTC' })
  const short = { day: 'numeric', month: 'short', year: 'numeric' }
  const dates = [time.slice(0, 10), read('en-GB', short), read('en-US', short), read('en-US', {})]
  const clock = time.slice(11, 16)
  const local = date.toLocaleTimeString('en-US', {
    hour: 'numeric', minute: '2-digit', timeZone: 'UTC',
  })
  const stamp = dates.some(d => v.text.includes(d)) &&
    (v.text.includes(clock) || v.text.includes(local.replace(/\s+/g, ' ')))
  const versions = new RegExp('(?:PG|\\b)' + major + '\\b.{0,55}(?:PG|\\b)19\\b', 'i')
  const latest = /newest|latest|no (?:known )?(?:higher|later|newer)|no upgrade target/i
  return stamp && versions.test(v.text.replace(time, '')) && (!fresh || latest.test(v.text)) &&
    equal(v.buttons.filter(b => /^Open revision\b/.test(b)), [chooseLabel]) &&
    !v.text.includes(emptyLabel) && noSteps(v)
}

function readable(v) {
  if (!audit.source.steps || v.lists !== 1 || v.items.length !== 7 ||
      !/\bSaved revision 1\b/.test(v.text) || v.text.includes(emptyLabel)) return false
  return source.checklist.every(({ title, detail, owner }, i) => {
    const row = v.items[i]
    const who = owner === 'operator' ? /\bYou\b/ : /\bpg_sage\b/
    return row.includes(title) && row.includes(detail) &&
      who.test(row.replace(title, '').replace(detail, ''))
  })
}

async function detail(page, name, listed, button) {
  stage = name + '-detail'
  const result = audit[name]
  const index = audit.requests
  await button.click()
  const ready = await appeared(page.locator('ol > li').nth(6))
  const data = await body(index, 'detail', stage + '-response')
  result.selected = audit.queries[index] === 'detail' ? 1 : 0
  const want = { ...expected(physical), checklist: source?.checklist }
  result.detail = check(audit.source.steps && equal(data, want), stage + '-api')
  result.matched = check(Boolean(listed && data) &&
    audit.source.steps && equal(data, { ...listed, checklist: source.checklist }), stage + '-match')
  result.alert ||= await page.getByRole('alert').count() > 0
  if (!check(ready, stage)) return
  const pair = await views(page, stage)
  result.shown = check(pair.every(v => historyText(v, physical) && readable(v)), stage + '-shown')
  check(audit.requests === index + 1, stage + '-extra')
}

async function history(page, name, open) {
  stage = name + '-list'
  const result = audit[name]
  const start = audit.requests
  const fresh = name === 'reload'
  if (fresh) check((await page.goto(origin + '/'))?.ok(), 'reload-page')
  else await open.click()
  const button = role(page, 'button', chooseLabel)
  const ready = await appeared(button)
  result.alert = await page.getByRole('alert').count() > 0
  if (fresh) check(audit.queries[start] === 'fresh' && audit.statuses[start] === 400, 'reload-400')
  const index = start + Number(fresh)
  if (!check(ready, stage) && audit.requests <= index) return
  const listed = await body(index, 'list', stage + '-response')
  result.list = check(audit.source.saved && equal(listed, expected(physical)), stage + '-api')
  if (!ready) return
  const pair = await views(page, stage)
  const heading = await role(page, 'heading', historyLabel).isVisible()
  result.manual = check(heading && audit.requests === index + 1 && pair.every(v =>
    historyText(v, physical) && offered(v, fresh)), stage + '-manual')
  if (!fresh) await page.setViewportSize({ width: 390, height: 850 })
  await detail(page, name, listed, button)
}

async function logical(page) {
  if (!await role(page, 'heading', historyLabel).isVisible()) return
  stage = 'logical'
  const index = audit.requests
  await role(page, 'combobox', methodLabel).selectOption('logical')
  const ready = await appeared(page.getByText(emptyLabel, { exact: false }).first())
  const data = await body(index, 'logical', 'logical-response')
  audit.logical.empty = check(equal(data, expected('logical')), 'logical-api')
  const pair = await views(page, stage)
  audit.logical.clear = check(ready && pair.every(v => historyText(v, 'logical') &&
    noSteps(v) && v.text.includes(emptyLabel) && !/\bOpen revision\b/.test(v.text) &&
    !v.values.includes(physical)), 'logical-clear')
  check(audit.requests === index + 1, 'logical-extra')
}

async function walk(browser, fresh) {
  const context = await browser.newContext({
    serviceWorkers: 'block', viewport: { width: 1280, height: 850 }, timezoneId: 'UTC',
  })
  try {
    await watch(context)
    const page = await context.newPage()
    page.on('pageerror', () => { audit.pageErrors++ })
    page.setDefaultTimeout(12000)
    if (!fresh) return await readSource(page)
    await history(page, 'reload')
    await logical(page)
  } catch (error) {
    if (!(error instanceof Error)) throw error
    check(false, stage + (error.name === 'TimeoutError' ? '-timeout' : '-error'))
  } finally {
    await context.close()
  }
}

async function run() {
  if (!/^1[4-8]$/.test(process.argv[2]) || !process.argv[3]) throw new Error('arguments')
  const browser = await chromium.launch({ executablePath: process.argv[3], headless: true })
  try {
    audit.version = browser.version()
    await walk(browser, false)
    await walk(browser, true)
  } finally {
    await browser.close()
  }
  check(equal(audit.queries, journey), 'requests')
  check(equal(audit.statuses, [200, 200, 200, 400, 200, 200, 200]), 'statuses')
  check(!audit.pageErrors && !audit.blocked, 'page')
  check(equal(audit.screens, screens), 'screens')
  check(!audit.old.alert && !audit.reload.alert, 'visible-alert')
  audit.ok = !audit.issues.length
}

try {
  await run()
} catch (error) {
  check(false, error instanceof Error ? 'driver' : 'unknown-driver')
  process.exitCode = 1
}

// Keep even a runaway request loop inside the hosted harness's output limit.
if (audit.requests > 16) {
  audit.queries.length = audit.statuses.length = 16
  check(false, 'excess-requests')
}
if (audit.issues.length > 16) audit.issues.splice(16, Infinity, 'more-issues')
process.stdout.write(JSON.stringify(audit) + '\n')
