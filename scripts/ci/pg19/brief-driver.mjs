import { chromium } from '@playwright/test'

const major = Number(process.argv[2])
const origin = 'http://127.0.0.1:56043'
const api = origin + '/api/v1/databases/shop/upgrade-brief'
const methodLabel = 'Upgrade method'
const peerLabel = 'Compare extensions with a database at that version'
const inPlace = 'pg_upgrade'
const logical = 'logical'
const blue = 'blue_green'
const peer = 'peer19'
const choices = [
  [inPlace, '', 'unknown'], [inPlace, peer, 'warn'],
  [logical, peer, 'mixed'], [blue, peer, 'mixed'], [logical, peer, 'mixed'],
  [logical, 'wrong', 'unknown'], [logical, peer, 'mixed'],
]

const audit = {
  browser: 'chromium', version: '', major, views: 0, mixed: 0, unknown: 0, warn: 0,
  pageErrors: 0, horizontalOverflow: 0, methods: [],
}
let step = 0
let stage = 'setup'

function requireValue(ok, name) {
  if (!ok) {
    stage = name
    throw new Error(name)
  }
}

function choice(page, name) {
  return page.getByRole('combobox', { name, exact: true })
}

async function select(page, i, method, target) {
  if (!i) {
    const response = await page.goto(origin + '/')
    requireValue(response?.ok(), 'load-page')
    return
  }
  const [prior] = choices[i - 1]
  if (prior === method) await choice(page, peerLabel).selectOption(target)
  else await choice(page, methodLabel).selectOption(method)
}

async function readPlan(page, i, method, target) {
  stage = 'request'
  const [response] = await Promise.all([
    page.waitForResponse(r => r.url().split('?')[0] === api, { timeout: 15000 }),
    select(page, i, method, target),
  ])
  requireValue(response.request().method() === 'GET' && response.status() === 200, 'response')
  const query = new URL(response.url()).searchParams
  requireValue(query.get('method') === method, 'query-method')
  requireValue(query.size === (target ? 2 : 1), 'query-size')
  requireValue(query.get('target_database') === (target || null), 'query-peer')
  stage = 'decode'
  const b = await response.json()
  requireValue(b.requested_database === 'shop' && b.database === 'astra_operator_source', 'alias')
  requireValue(b.source.major === major && b.target.major === 19 && b.newest_major === 19, 'major')
  requireValue(b.method === method && (b.target_database ?? '') === target, 'echo')
  requireValue(b.stored === true && b.brief_id === i + 1 && !b.store_error, 'history')
  stage = 'check-report'
  await page.getByRole('heading', { name: 'Steps', exact: true }).waitFor()
  requireValue(await choice(page, peerLabel).inputValue() === target, 'shown-peer')
  requireValue(await choice(page, methodLabel).inputValue() === method, 'shown-method')
  requireValue(await choice(page, 'Target version').inputValue() === '19', 'shown-target')
  return b
}

function section(page, name) {
  return page.getByRole('heading', { name, exact: true }).locator('..')
}

async function evidence(page, b) {
  stage = 'visible-paths'
  const care = section(page, 'What needs care')
  for (const title of ['What blocks it', 'What needs care', 'Steps']) {
    requireValue(await section(page, title).isVisible(), 'hidden-section')
  }
  for (const item of b.extension_path.items) {
    const row = care.locator('p').filter({ has: page.getByText(item.extension, { exact: true }) })
    requireValue(await row.count() === 1 && await row.isVisible(), 'path-missing')
    const value = await row.innerText()
    requireValue(value.includes(item.installed_version + ' · ' + item.path), 'path-value')
    requireValue(value.includes('Blocks this upgrade') === Boolean(item.blocker), 'path-severity')
  }
  const steps = section(page, 'Steps')
  const first = steps.getByRole('listitem').first()
  const text = await steps.innerText()
  requireValue(text.includes('pg_sage will not perform the upgrade.'), 'scope')
  requireValue(text.includes('You') && (await first.innerText()).includes('Resolve'), 'first')
  const blockers = await section(page, 'What blocks it').innerText()
  return { text, blockers, care: await care.innerText(), first: await first.innerText() }
}

function checkPaths(kind, target, shown) {
  const { text, blockers, care, first } = shown
  const issue = '1 blocked, 1 more to review'
  const row = "A source column needs this extension's type"
  const missing = 'no fresh installation available'
  if (kind === 'mixed') {
    requireValue(first.split(issue).length === 2 && text.split(issue).length === 2, 'split')
    requireValue(blockers.includes('The receiver needs a package'), 'mixed-cause')
    requireValue(care.includes(row) && care.includes(missing), 'mixed-effects')
    requireValue(care.split('Blocks this upgrade').length === 2, 'mixed-count')
    requireValue(!care.includes('carried:'), 'mixed-carried')
    return
  }
  requireValue(!text.includes(issue) && !care.includes(row) && !care.includes(missing), 'stale')
  requireValue(!care.includes('Blocks this upgrade'), 'old-block')
  requireValue(!blockers.includes('The receiver needs a package'), 'old-cause')
  if (kind === 'warn') {
    requireValue(!blockers.includes('Not checked: U2'), 'physical-unknown')
    requireValue(care.includes('carried:') && care.includes('1.0--2.0'), 'physical-paths')
    requireValue(care.includes('rehearse') && !care.includes('before copying'), 'physical-step')
    return
  }
  const why = target ? 'wrong runs PostgreSQL ' + major : 'no target_database was named'
  requireValue(blockers.includes('Not checked: U2') && first.includes('U2'), 'unknown')
  requireValue(care.includes(why) && !care.includes('carried:'), 'unknown-reason')
  requireValue(!blockers.includes('Nothing found that blocks it.'), 'unknown-clear')
}

async function checkLayout(page, width) {
  stage = 'layout'
  await page.setViewportSize({ width, height: 850 })
  const styled = await choice(page, methodLabel).evaluate(input => {
    const group = getComputedStyle(input.closest('label').parentElement)
    const control = getComputedStyle(input)
    return group.display === 'flex' && group.flexWrap === 'wrap' &&
      parseFloat(group.gap) > 0 && parseFloat(control.paddingLeft) >= 8
  })
  requireValue(styled, 'missing-utilities')
  const overflow = await page.evaluate(() => {
    const area = document.documentElement
    return Math.max(0, area.scrollWidth - area.clientWidth)
  })
  if (step === 3 && major === 18) {
    const file = new URL('./brief-capture/' + width + '.jpg', import.meta.url)
    await page.screenshot({ path: file.pathname, quality: 86, type: 'jpeg' })
  }
  if (overflow) {
    audit.horizontalOverflow += overflow
    requireValue(false, 'overflow-' + width + '-' + overflow)
  }
  for (const label of [methodLabel, peerLabel, 'Target version']) {
    const bounds = await choice(page, label).boundingBox()
    requireValue(bounds && bounds.x >= 0 && bounds.x + bounds.width <= width, 'outside-viewport')
  }
}

async function observe(page) {
  let apiCalls = 0
  page.on('pageerror', () => { audit.pageErrors++ })
  page.on('request', request => {
    const url = request.url()
    if (url.split('?')[0] === api) apiCalls++
    if (!url.startsWith(origin + '/') && !url.startsWith('data:')) audit.pageErrors++
  })
  for (const [i, [method, target, kind]] of choices.entries()) {
    step = i + 1
    const plan = await readPlan(page, i, method, target)
    for (const width of [390, 1280]) {
      await checkLayout(page, width)
      const shown = await evidence(page, plan)
      requireValue(await page.getByText('shop runs Postgres ' + major + '.',
        { exact: false }).isVisible(), 'shown-source')
      const header = page.getByRole('heading', { name: 'Plan an upgrade of shop' })
      requireValue(await header.isVisible() && !await page.getByRole('alert').count(), 'shown')
      checkPaths(kind, target, shown)
    }
    requireValue(apiCalls === step && !audit.pageErrors, 'unexpected-traffic')
    audit.views++
    audit[kind]++
    audit.methods.push(method)
  }
}

async function run() {
  stage = 'browser-start'
  const browser = await chromium.launch({ executablePath: process.argv[3], headless: true })
  try {
    audit.version = browser.version()
    const page = await browser.newPage()
    page.setDefaultTimeout(12000)
    await observe(page)
  } finally {
    await browser.close()
  }
  process.stdout.write(JSON.stringify(audit) + '\n')
}

try {
  await run()
} catch (error) {
  if (!(error instanceof Error)) throw error
  process.stderr.write('BRIEFPAGE_DRIVER step=' + step + ' check=' + stage + '\n')
  process.exitCode = 1
}
