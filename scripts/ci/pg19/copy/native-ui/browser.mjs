import { createHash } from 'node:crypto'
import { readFileSync, readdirSync } from 'node:fs'
import { Socket } from 'node:net'

const origin = 'http://127.0.0.1:56043'
const planner = '#/advanced/upgrade?database=shop'
const history = '#/advanced/upgrade/history?database=shop'
const base = '/api/v1/databases/shop/upgrade-brief'
const live = base + '?method=pg_upgrade'
const list = base + '/history?view=handoff&method=pg_upgrade'
const detail = list + '&revision=1'
const empty = base + '/history?view=handoff&method=logical'
const targets = [null, live, list, detail, list, detail, empty, live, list, detail, empty]
const files = new Map()
const start = performance.now()
const limit = 140000
const actionLimit = 12000
const stopped = Promise.withResolvers()
let fault, output, command, done = false
let contexts = 0, pages = 0, calls = 0, blocked = 0, errors = 0

class Fault extends Error {}
function check(condition, category) {
  if (!condition) throw new Fault(category)
}

function stop(category) {
  fault ??= new Fault(category)
  stopped.resolve()
}

function category(error, fallback) {
  return error instanceof Fault ? error.message : fallback
}

async function bounded(work, ms = actionLimit) {
  if (fault) throw fault
  const remaining = limit - (performance.now() - start)
  check(remaining > 0, 'deadline')
  const alarm = setTimeout(stop, Math.min(ms, remaining), 'timeout')
  try {
    const result = await Promise.race([work(), stopped.promise])
    if (fault) throw fault
    return result
  } finally {
    clearTimeout(alarm)
  }
}

function receive(chunk) {
  if (!command || chunk.length > command.expected.length) return stop('command')
  command.seen = Buffer.concat([command.seen, chunk])
  if (!command.expected.subarray(0, command.seen.length).equals(command.seen)) {
    return stop('command')
  }
  if (command.seen.length === command.expected.length) {
    command.resolve()
    command = null
  }
}

function connect() {
  output = new Socket({ fd: 3, readable: false, writable: true })
  output.on('error', () => stop('pipe'))
  process.stdin.on('data', receive)
  process.stdin.on('error', () => stop('stdin'))
  process.stdin.on('end', () => { if (!done) stop('eof') })
  for (const signal of ['SIGINT', 'SIGTERM', 'SIGHUP']) {
    process.on(signal, () => stop('signal'))
  }
}

async function send(kind, payload) {
  if (fault) throw fault
  const line = Buffer.from(JSON.stringify({ kind, payload }) + '\n')
  check(line.length <= 65536, 'line')
  await bounded(() => new Promise((resolve, reject) => {
    output.write(line, error => error ? reject(new Fault('write')) : resolve())
  }))
}

async function barrier(name, reply) {
  const waiting = Promise.withResolvers()
  command = { expected: Buffer.from(reply + '\n'), seen: Buffer.alloc(0), ...waiting }
  await send('barrier', { name })
  await bounded(() => waiting.promise, limit)
}

const digest = bytes => createHash('sha256').update(bytes).digest('hex')
function loadAssets() {
  const site = '/opt/native/site'
  files.set('/', { type: 'document', hash: digest(readFileSync(site + '/index.html')) })
  for (const item of readdirSync(site + '/assets', { withFileTypes: true })) {
    check(item.isFile() && /^[\w-][\w.-]*\.(js|css|jpg)$/.test(item.name), 'asset-name')
    // Vite emits shared images for other routes. This page must never request them.
    if (item.name.endsWith('.jpg')) continue
    const path = '/assets/' + item.name
    const type = path.endsWith('.css') ? 'stylesheet' : 'script'
    files.set(path, { type, hash: digest(readFileSync(site + path)) })
  }
  const kinds = new Set(Array.from(files.values(), file => file.type))
  check(kinds.has('script') && kinds.has('stylesheet'), 'asset-set')
}

// Runs in each new document before the application. Observe event targets, not intended actions.
function observeActions() {
  const clicks = [], selected = []
  document.addEventListener('click', event => {
    const target = event.target.closest('button, a') ?? event.target
    clicks.push(target.innerText.trim().replace(/\s+/g, ' '))
  }, true)
  document.addEventListener('change', event => selected.push(event.target.value), true)
  window.takeNativeActions = () => ({
    clicks: clicks.splice(0), selected: selected.splice(0), hash: location.hash,
  })
}

function observe(tab) {
  const ctx = tab.ctx
  ctx.on('page', page => {
    if (tab.page) return stop('popup')
    tab.page = page
    tab.id = ++pages
    page.on('pageerror', () => {
      errors++
      stop('page')
    })
    page.on('crash', () => stop('crash'))
    page.on('dialog', () => stop('dialog'))
    page.on('download', () => stop('download'))
    page.on('close', () => { if (!tab.closing) stop('closed') })
  })
  ctx.on('request', request => {
    tab.active.add(request)
    if (!tab.window || request.redirectedFrom()) stop('late-or-redirect')
  })
  ctx.on('requestfinished', request => {
    if (!tab.active.delete(request)) stop('unmatched')
    if (tab.api === request) tab.api = null
  })
  ctx.on('requestfailed', () => stop('request'))
  ctx.on('response', response => {
    if (response.status() >= 300 && response.status() < 400) stop('redirect')
  })
}

function documentOrAsset(tab, request, url) {
  const asset = files.get(url.pathname)
  check(!url.search && request.resourceType() === asset.type, 'asset-type')
  if (url.pathname === '/') {
    check(!tab.loaded && request.isNavigationRequest(), 'navigation')
    tab.loaded = true
    tab.navigation = true
  }
  check(tab.navigation && tab.window.navigate, 'late-asset')
  tab.window.assets.push({ request, asset })
}

async function capture(tab, request) {
  const url = new URL(request.url())
  check(!fault && tab.window && url.origin === origin && !url.username && !url.password,
    'origin')
  check(request.frame() === tab.page.mainFrame() && request.method() === 'GET' &&
    request.postDataBuffer() === null && !request.redirectedFrom(), 'method')
  if (files.has(url.pathname)) return documentOrAsset(tab, request, url)
  check(!url.pathname.startsWith('/assets/'), 'unreferenced-asset')
  const call = ++calls
  check(tab.loaded && !tab.api && request.resourceType() === 'fetch' &&
    call <= tab.window.last &&
    url.pathname + url.search === targets[call], 'api-order')
  tab.api = request
  const { hash, clicks, selected } = await tab.page.evaluate(() => window.takeNativeActions())
  check(selected.length <= 1, 'selection')
  const record = {
    call, method: request.method(), path: url.pathname, query: url.search.slice(1),
    request_bytes: request.postDataBuffer()?.length ?? 0,
    context: tab.serial, page: tab.id, hash, navigation: tab.navigation,
    clicks, select: selected[0] ?? '',
  }
  tab.navigation = false
  tab.window.fetches.push({ request, record })
}

async function intercept(tab, route) {
  try {
    await capture(tab, route.request())
  } catch (error) {
    blocked++
    stop(category(error, 'intercept'))
    return route.abort()
  }
  return route.continue()
}

async function newTab(browser) {
  const ctx = await browser.newContext({
    viewport: { width: 390, height: 850 }, serviceWorkers: 'block', acceptDownloads: false,
    locale: 'en-US', timezoneId: 'UTC',
  })
  const tab = { ctx, serial: ++contexts, active: new Set() }
  ctx.setDefaultTimeout(actionLimit)
  observe(tab)
  await ctx.addInitScript(observeActions)
  await ctx.route('**/*', route =>
    intercept(tab, route).catch(error => stop(category(error, 'route'))))
  await ctx.routeWebSocket('**/*', socket => {
    blocked++
    stop('socket')
    return socket.close()
  })
  check(await ctx.newPage() === tab.page, 'tab')
  return tab
}

async function read(request) {
  const response = await request.response()
  check(response && !response.fromServiceWorker() && !await response.finished(), 'response')
  const body = await response.body()
  const status = response.status()
  const cache_control = await response.headerValue('cache-control')
  let redirects = 0
  for (let r = request.redirectedFrom(); r; r = r.redirectedFrom()) redirects++
  return { bytes: body.length, sha256: digest(body), status, cache_control, redirects }
}

async function drain(tab, batch) {
  if (batch.navigate) {
    const served = new Set(batch.assets.map(row => row.asset.type))
    check(served.has('document') && served.has('script') && served.has('stylesheet'),
      'missing-assets')
  }
  for (const { request, asset } of batch.assets) {
    const response = await read(request)
    check(response.status === 200 && !response.redirects && response.sha256 === asset.hash,
      'asset-response')
  }
  for (const { request, record } of batch.fetches) {
    const response = await read(request)
    await send('fetch', { ...record, ...response })
    check(response.status === (record.call === 7 ? 400 : 200) &&
      response.cache_control === 'private, no-store' && !response.redirects, 'status')
  }
  check(!tab.active.size && !tab.api && calls === batch.last, 'pending')
}

const fields = [
  'button', 'select', 'input', 'textarea', 'a[href]', 'summary', '[contenteditable=true]',
  '[role=button]', '[role=link]', '[role=combobox]', '[role=checkbox]', '[role=radio]',
  '[role=menuitem]', '[role=switch]', '[role=tab]', '[role=textbox]', '[tabindex]',
].join(',')

// Chromium geometry follows brief-handoff.mjs. Vertical page scrolling is intentional.
function measure(selector) {
  const root = document.documentElement
  const visible = el => el.checkVisibility({ opacityProperty: true, visibilityProperty: true })
  const find = query => Array.from(document.querySelectorAll(query)).filter(visible)
  const normalize = el => el.innerText.replace(/\s+/g, ' ').trim()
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
  for (const el of find(selector)) {
    if (!fits(el.getBoundingClientRect(), el.parentElement)) clipped++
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
  return {
    hash: location.hash, width: innerWidth, height: innerHeight, text: normalize(document.body),
    items: find('ol > li').map(normalize), lists: find('ol').length,
    alerts: find('[role=alert]').map(normalize),
    overflow: Math.max(0, root.scrollWidth - root.clientWidth), clipped,
  }
}

function sample(elements) {
  const controls = []
  for (const [index, el] of elements.entries()) {
    if (!el.checkVisibility({ opacityProperty: true, visibilityProperty: true })) continue
    const labels = Array.from(el.labels ?? [], label => {
      const copy = label.cloneNode(true)
      copy.querySelectorAll('select,input,textarea,button').forEach(child => child.remove())
      return copy.textContent
    })
    const text = el.getAttribute('aria-label') ?? (labels.join(' ') || el.innerText)
    const label = text.replace(/\s+/g, ' ').trim()
    const enabled = !el.matches(':disabled') && !el.closest('[aria-disabled=true],[inert]')
    controls.push({ index, kind: el.localName, label, value: el.value ?? '', enabled })
  }
  return controls
}

async function controls(page) {
  const nodes = page.locator(fields)
  const result = []
  for (const { index, ...control } of await nodes.evaluateAll(sample)) {
    const role = control.kind === 'select' ? 'combobox' : 'button'
    const accessible = page.getByRole(role, { name: control.label, exact: true })
    const node = nodes.nth(index)
    check(await node.and(accessible).count() === 1 &&
      await node.isEnabled() === control.enabled, 'accessible-control')
    result.push(control)
  }
  return result
}

async function screen(tab, width) {
  const { page } = tab
  await page.setViewportSize({ width, height: 850 })
  await page.evaluate(async () => {
    await document.fonts.ready
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))
  })
  const view = await page.evaluate(measure, fields)
  const widgets = await controls(page)
  const styled = await role(page, 'combobox', 'Upgrade method').evaluate(select => {
    const row = getComputedStyle(select.closest('label').parentElement)
    return row.display === 'flex' && row.flexWrap === 'wrap' && parseFloat(row.gap) > 0 &&
      parseFloat(getComputedStyle(select).paddingLeft) >= 8
  })
  check(!tab.active.size && view.width === width && view.height === 850, 'viewport')
  await send('screen', {
    call: calls, context: tab.serial, page: tab.id, ...view, controls: widgets,
    blocked, page_errors: errors,
  })
  check(styled && !view.clipped && !view.overflow && !view.alerts.length, 'layout')
}

function role(page, kind, name) {
  return page.getByRole(kind, { name, exact: true })
}

async function ready(page, target) {
  let marker = role(page, 'heading', 'Steps')
  if (target === list) marker = role(page, 'button', 'Open revision 1')
  if (target === detail) marker = role(page, 'heading', 'Saved revision 1')
  if (target === empty) marker = page.getByText('No matching saved checklist.', { exact: true })
  await marker.or(page.getByRole('alert')).first().waitFor({ state: 'visible' })
}

async function step(tab, last, trigger) {
  const batch = { last, navigate: !tab.loaded, assets: [], fetches: [] }
  await bounded(async () => {
    tab.window = batch
    await Promise.all([
      tab.page.waitForEvent('requestfinished', r => r.url() === origin + targets[last]),
      trigger(),
    ])
    tab.window = null
    await drain(tab, batch)
    await ready(tab.page, targets[last])
  })
  for (const width of [390, 1280]) await bounded(() => screen(tab, width))
  const left = await bounded(() => tab.page.evaluate(() => window.takeNativeActions()))
  check(!left.clicks.length && !left.selected.length && !tab.active.size, 'extra-action')
}

async function visit(browser, hash, last) {
  const tab = await bounded(() => newTab(browser))
  await step(tab, last, () => tab.page.goto(origin + '/' + hash))
  return tab
}

async function inspect(tab, last, logical) {
  await step(tab, last, () => role(tab.page, 'button', 'Open revision 1').click())
  if (logical) {
    await step(tab, last + 1, () =>
      role(tab.page, 'combobox', 'Upgrade method').selectOption('logical'))
  }
  tab.closing = true
  await bounded(() => tab.ctx.close())
  check(!tab.active.size, 'late')
}

async function walk(browser) {
  const old = await visit(browser, planner, 1)
  await barrier('PAUSED', 'RESUME')
  await step(old, 2, () => role(old.page, 'button', 'Open saved checklist').click())
  await inspect(old, 3, false)
  await inspect(await visit(browser, history, 4), 5, true)
  await barrier('SAVED', 'CONTROL')
  await inspect(await visit(browser, planner, 8), 9, true)
  check(calls === 10 && contexts === 3 && pages === 3 && !blocked && !errors, 'totals')
}

async function launch() {
  check(process.argv.length === 2 && process.versions.node.split('.')[0] === '22' &&
    process.platform === 'linux' && process.getuid() > 0, 'runtime')
  process.env.TMPDIR = '/tmp'
  const { chromium } = await bounded(() => import('@playwright/test'))
  const timeout = Math.min(actionLimit, limit - (performance.now() - start))
  check(timeout > 0, 'deadline')
  return chromium.launch({
    executablePath: '/usr/bin/chromium', headless: true, timeout,
    handleSIGHUP: false, handleSIGINT: false, handleSIGTERM: false,
    env: {
      PATH: '/usr/bin:/bin', HOME: '/tmp', TMPDIR: '/tmp', LANG: 'C.UTF-8',
      XDG_CACHE_HOME: '/tmp', XDG_CONFIG_HOME: '/tmp',
    },
  })
}

// Keep ownership until Playwright reaps Chromium. EOF tells the parent to enter recovery
// if close stalls. The parent also enforces its own earlier process-tree deadline.
async function shutdown(browser) {
  const timer = setTimeout(() => {
    stop('close-timeout')
    output.destroy()
  }, actionLimit)
  try {
    await browser.close()
  } finally {
    clearTimeout(timer)
  }
}

async function main() {
  connect()
  loadAssets()
  const browser = await launch()
  let closing = false
  browser.on('disconnected', () => { if (!closing) stop('browser') })
  try {
    await walk(browser)
  } catch (error) {
    stop(category(error, 'walk'))
  } finally {
    closing = true
    await shutdown(browser)
  }
  if (fault) throw fault
  done = true
  await send('barrier', { name: 'DONE' })
}

process.on('uncaughtException', () => stop('runtime'))
process.on('unhandledRejection', () => stop('runtime'))
const deadline = setTimeout(() => {
  stop('deadline')
  output?.destroy()
}, limit)
try {
  await main()
} catch (error) {
  stop(category(error, 'driver'))
} finally {
  clearTimeout(deadline)
  process.stdin.destroy()
  output?.destroy()
  if (fault) {
    process.exitCode = 1
    process.stderr.write('native-browser ' + fault.message + '\n')
  }
}
