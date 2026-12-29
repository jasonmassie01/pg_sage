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
  pageErrors: 0, horizontalOverflow: 0, methods: [], readings: [],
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

function routineCheck(b) {
  const c = b.settings
  const restore = b.method === inPlace
  const change = 'removed in PostgreSQL 19. Reset the setting even when its value is on.'
  requireValue(c?.id === 'U6' && c.status === (restore ? 'block' : 'warn'), 'u6-verdict')
  requireValue(c.title === 'Settings the target removed or renamed' &&
    c.total === 1 && c.rows?.length === 1 && !c.sqlstate && !c.incomplete, 'u6-coverage')
  const [row] = c.rows
  requireValue(row.name === 'escape_string_warning' && row.source === 'routine' &&
    row.object === 'public.walk_probe(integer)', 'u6-source')
  requireValue(row.setting === (step === 1 ? 'off' : 'on') && row.change === change, 'u6-value')
  const risk = restore ? 'during restore' : 'Review incompatible settings'
  requireValue(c.reason.includes(risk) && c.reason.includes(row.name), 'u6-reason')
  const blocks = b.blockers.items.filter(item => item.check === 'U6')
  requireValue(blocks.length === Number(restore) &&
    !(b.blockers.unknown_checks ?? []).includes('U6'), 'u6-class')
  if (restore) {
    const [item] = blocks
    requireValue(item.title === c.title && item.total === c.total &&
      item.reason === c.reason, 'u6-blocker')
  }
  return row
}

// Walk real text nodes so a tooltip, a closed disclosure or a clipped row cannot stand in
// for readable evidence. The page itself can scroll vertically.
function visibleGroups() {
  const groups = []
  function inside(rect, element) {
    if (rect.left < -1 || rect.right > document.documentElement.clientWidth + 1) return false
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
  function read(node) {
    if (node.nodeType === Node.TEXT_NODE) {
      const el = node.parentElement
      if (!node.data.trim() ||
          !el.checkVisibility({ opacityProperty: true, visibilityProperty: true })) return ''
      const range = document.createRange()
      range.selectNodeContents(node)
      const rects = Array.from(range.getClientRects()).filter(rect => rect.width > 0)
      if (!rects.length || !rects.every(rect => inside(rect, el))) return ''
      return node.data
    }
    if (node.nodeType !== Node.ELEMENT_NODE) return ''
    const text = Array.from(node.childNodes, read).join(' ').replace(/\s+/g, ' ').trim()
    if (text) groups.push(text)
    return text
  }
  return { all: read(document.body), groups }
}

async function settingsEvidence(page, b, shown, width) {
  stage = 'u6-browser'
  const { name, source, object, setting, change } = routineCheck(b)
  const { all, groups } = await page.evaluate(visibleGroups)
  const saves = all.replace(/(\d) \./g, '$1.').match(/Saved as revision \d+\./g) ?? []
  requireValue(saves.length === 1 && saves[0] === 'Saved as revision ' + b.brief_id + '.' &&
    !all.includes('Could not save this report'), 'save-receipt')
  const c = b.settings
  const restore = b.method === inPlace
  requireValue(all.split(object).length === 2, 'u6-routine-count')
  const local = groups.filter(text => text.includes(object) &&
    !/Plan an upgrade|What blocks it|pg_sage will not perform/.test(text))
  const group = local.find(text => text.includes(name) && text.includes(change) &&
    text.toLowerCase().includes(source))
  requireValue(group, 'u6-advice')
  // The advice and rehearsal sentence both contain "on". Neither is the observed value.
  const fields = group.replaceAll(c.reason, '').replaceAll(change, '')
  const values = fields.match(/\b(?:off|on)\b/g) ?? []
  requireValue(values.length === 1 && values[0] === setting, 'u6-visible-value')
  requireValue(shown.first.includes('U6 ' + c.title + ' (1)') === restore &&
    shown.blockers.includes(c.reason) === restore, 'u6-visible-status')
  requireValue(!/not checked: U6|verify U6|prevent startup|no incompatible settings/i.test(all) &&
    all.includes('during restore') === restore, 'u6-stale')
  if (!restore) {
    requireValue(local.some(text => /\b(?:warn(?:ing)?|review|needs attention)\b/i.test(
      text.replaceAll('1 more to review', ''))), 'u6-visible-warning')
  }
  audit.readings.push([b.brief_id, width, c.status, values[0]].join('-'))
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
    const image = await page.screenshot({
      path: file.pathname, quality: 86, type: 'jpeg', fullPage: true,
    })
    requireValue(image.length > 0 && image.length <= 350000, 'capture-size')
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
      await settingsEvidence(page, plan, shown, width)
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
