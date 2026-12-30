import assert from 'node:assert/strict'
import { once } from 'node:events'
import { readFile, readdir } from 'node:fs/promises'
import { createServer } from 'node:http'
import { isAbsolute, join } from 'node:path'
import { chromium } from '@playwright/test'

const host = '127.0.0.1'
const port = 56043
const origin = 'http://' + host + ':' + port
const outDir = process.env.ASTRA_PAGE_DIR
const executablePath = process.argv[2]
if (process.env.GITHUB_ACTIONS !== 'true' ||
    process.env.RUNNER_ENVIRONMENT !== 'github-hosted' ||
    !isAbsolute(outDir || '') || !isAbsolute(executablePath || '')) {
  throw new Error('Expected hosted runner, absolute page directory and Chromium executable')
}

async function serve() {
  const files = new Map([['/', ['text/html', await readFile(join(outDir, 'index.html'))]]])
  const folder = join(outDir, 'assets')
  for (const file of await readdir(folder, { withFileTypes: true })) {
    if (!file.isFile() || !/^[\w.-]+\.(js|css)$/.test(file.name)) continue
    const type = file.name.endsWith('.js') ? 'text/javascript' : 'text/css'
    files.set('/assets/' + file.name, [type, await readFile(join(folder, file.name))])
  }
  const server = createServer((req, res) => {
    const resource = req.method === 'GET' && files.get(req.url)
    if (!resource) return res.writeHead(404).end()
    const [type, data] = resource
    res.writeHead(200, { 'Content-Type': type + '; charset=utf-8' }).end(data)
  })
  server.listen(port, host)
  await once(server, 'listening')
  return { server, files }
}

const west = 'West_2.db-7'
const prior = { database: west, method: 'logical', target: 'shop' }
const methodLabel = 'Upgrade method'
const peerLabel = 'Compare extensions with a database at that version'
const choose = (page, name) => page.getByRole('combobox', { name, exact: true })
const marker = { saved: 'shop' }

function address({ database, method, target }) {
  let hash = '#/advanced/upgrade/history?database=' + database
  if (method !== 'pg_upgrade') hash += '&method=' + method
  if (target) hash += '&target_database=' + target
  return hash
}

function expectedRead({ database, method, target, blocked }) {
  if (blocked) return null
  const base = origin + '/api/v1/databases/' + database + '/upgrade-brief/history'
  const peer = target ? '&target_database=' + target : ''
  const url = base + '?view=handoff&method=' + method + peer
  const json = {
    requested_database: database, database: 'copy-' + database, method,
    target_database: target, current_major: 18, newest_major: 19, revisions: [], more: false,
  }
  return { url, json }
}

// Record calls even if React cancels one before Chromium starts the request.
function observeBrowser() {
  const trace = { calls: [], writes: [], changes: [] }
  const send = window.fetch.bind(window)
  window.fetch = (input, init) => {
    const url = new URL(input.url ?? input, location.href).href
    const method = init?.method ?? input.method ?? 'GET'
    trace.calls.push([url, method, init?.cache ?? input.cache])
    return send(input, init)
  }
  const replace = history.replaceState.bind(history)
  history.replaceState = (...args) => {
    replace(...args)
    trace.writes.push(location.hash)
  }
  trace.mark = state => replace(state, '')
  window.addEventListener('hashchange', () => trace.changes.push(location.hash))
  window.addressTrace = trace
}

async function intercept(route, run) {
  const req = route.request()
  const url = new URL(req.url())
  const kind = req.resourceType()
  const path = url.pathname + url.search
  const local = url.origin === origin && req.method() === 'GET'
  if (local && kind === 'document' && path === '/') return route.continue()
  if (local && path.startsWith('/assets/') && run.files.has(path) &&
      ['script', 'stylesheet', 'other'].includes(kind)) return route.continue()
  if (local && kind === 'fetch' && run.pending?.url === url.href) {
    const { json } = run.pending
    run.pending = null
    run.reads++
    return route.fulfill({ json })
  }
  run.errors.push('unexpected-' + kind)
  return route.abort()
}

async function session(browser, files, width) {
  const context = await browser.newContext({
    viewport: { width, height: 850 }, serviceWorkers: 'block',
  })
  const run = { context, files, width, reads: 0, pending: null, errors: [] }
  await context.addInitScript(observeBrowser)
  await context.route('**/*', route => intercept(route, run))
  await context.routeWebSocket('**/*', socket => {
    run.errors.push('websocket')
    return socket.close()
  })
  context.on('weberror', () => run.errors.push('page-error'))
  context.on('requestfailed', () => run.errors.push('request-failed'))
  context.on('response', res => {
    if (!res.ok()) run.errors.push('response-' + res.status())
  })
  run.page = await context.newPage()
  run.page.setDefaultTimeout(8000)
  return run
}

async function snapshot() {
  await new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done)))
  const { calls, writes, changes } = window.addressTrace
  const root = document.documentElement
  return {
    calls: calls.splice(0), writes: writes.splice(0), changes: changes.splice(0),
    width: root.clientWidth, overflow: root.scrollWidth - root.clientWidth,
    state: history.state, length: history.length,
    route: document.querySelector('main').dataset.route,
  }
}

async function checkControl(page, label, value) {
  const field = choose(page, label)
  assert.equal(await field.inputValue(), value, 'selection')
  assert.equal(await field.isEnabled(), true, 'disabled-control')
  const usable = await field.evaluate(el => {
    const box = el.getBoundingClientRect()
    const group = getComputedStyle(el.closest('label').parentElement)
    return box.left >= 0 && box.right <= document.documentElement.clientWidth &&
      box.width > 0 && box.height > 0 && group.flexWrap === 'wrap' &&
      parseFloat(getComputedStyle(el).paddingLeft) >= 6 &&
      document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2) === el
  })
  assert.ok(usable, 'control-layout')
}

async function visible(run, view) {
  const { page } = run
  const { database, method, target, blocked } = view
  const name = 'Saved checklists for ' + database
  await page.getByRole('heading', { name, exact: true }).waitFor()
  const warning = 'Comparison ' + target + ' is unavailable.'
  const text = blocked ? warning : 'No matching saved checklist.'
  await page.getByText(text, { exact: !blocked }).waitFor()
  const trace = await page.evaluate(snapshot)
  assert.equal(page.url(), origin + '/' + address(view), 'saved-address')
  assert.equal(trace.route, address(view).slice(1), 'shell-route')
  assert.equal(trace.width, run.width, 'viewport')
  assert.equal(trace.overflow, 0, 'overflow')
  await checkControl(page, methodLabel, method)
  await checkControl(page, peerLabel, target)
  assert.equal(await page.getByRole('alert').count(), 0, 'page-alert')
  assert.equal(await page.getByRole('status').count(), 0, 'page-busy')
  const body = await page.locator('main').innerText()
  assert.doesNotMatch(body, /Check again|Plan an upgrade|What blocks it|Checking /, 'live-ui')
  if (blocked) {
    assert.doesNotMatch(body, /copy-|Refresh list|Historical only|No matching saved/, 'stale-ui')
    const picked = choose(page, peerLabel).locator('option:checked')
    const state = await picked.evaluate(el => ({
      value: el.value, selected: el.selected, disabled: el.disabled,
      attribute: el.hasAttribute('disabled'), matches: el.matches(':disabled'),
      selectDisabled: el.closest('select').disabled,
    }))
    const locatorDisabled = await picked.isDisabled()
    console.log('ADDRESS_OPTION ' + JSON.stringify({ ...state, locatorDisabled }))
    assert.ok(await choose(page, peerLabel).locator('option:checked').isDisabled(), 'blocked-peer')
  } else {
    const peer = target ? 'Compared with ' + target : 'No comparison'
    assert.ok(body.includes('Method ' + method + ' \u00b7 ' + peer), 'method-summary')
    assert.ok(body.includes('Historical only.'), 'historical')
    assert.deepEqual(await page.locator('main bdi').allTextContents(), ['copy-' + database], 'copy')
    assert.ok(!body.includes('is unavailable'), 'stale-warning')
  }
  return trace
}

const totals = { cases: 0, steps: 0, reads: 0, edits: 0 }
const current = { width: 0, peer: '', edit: '', step: '' }

async function step(run, name, view, perform) {
  current.step = name
  const read = expectedRead(view)
  run.pending = read
  await perform()
  const trace = await visible(run, view)
  const edit = ['method', 'clear', 'replace'].includes(name)
  const changed = ['blocked', 'back', 'forward'].includes(name)
  if (name === 'blocked') run.length++
  run.length ??= trace.length
  assert.equal(trace.length, run.length, 'history-length')
  assert.deepEqual(trace.writes, edit ? [address(view)] : [], 'replacement-count')
  assert.deepEqual(trace.changes, changed ? [address(view)] : [], 'hashchange')
  const marked = edit || name === 'forward' || name === 'reload'
  assert.deepEqual(trace.state, marked ? marker : null, 'history-state')
  assert.deepEqual(trace.calls, read ? [[read.url, 'GET', 'no-store']] : [], 'fetch-attempts')
  assert.equal(run.pending, null, 'history-response')
  assert.deepEqual(run.errors, [], 'unexpected-traffic-or-page-error')
  totals.edits += Number(edit)
  totals.steps++
}

async function correct(run, peer, edit) {
  const { page } = run
  const missing = peer === 'missing'
  let view = {
    database: 'shop', method: 'logical', target: missing ? 'absent' : 'twins', blocked: true,
  }
  const link = page.getByRole('link', { name: 'Shop ' + peer, exact: true })
  await step(run, 'blocked', view, () => link.click())
  await page.evaluate(value => window.addressTrace.mark(value), marker)
  if (edit === 'replace') {
    view = { ...view, method: missing ? 'blue_green' : 'pg_upgrade' }
    await step(run, 'method', view, () => choose(page, methodLabel).selectOption(view.method))
  }
  view = { ...view, target: edit === 'clear' ? '' : west, blocked: false }
  await step(run, edit, view, () => choose(page, peerLabel).selectOption(view.target))
  return view
}

async function scenario(browser, files, width, peer, edit) {
  Object.assign(current, { width, peer, edit, step: 'setup' })
  const run = await session(browser, files, width)
  const { page } = run
  let shared, view
  try {
    await step(run, 'previous', prior, () => page.goto(origin + '/' + address(prior)))
    view = await correct(run, peer, edit)
    shared = page.url()
    await step(run, 'back', prior, () => page.goBack())
    await step(run, 'forward', view, () => page.goForward())
    await step(run, 'reload', view, () => page.reload())
    assert.equal(run.reads, 5, 'history-reads')
  } finally {
    await run.context.close()
  }
  assert.deepEqual(run.errors, [], 'late-traffic')
  const fresh = await session(browser, files, width)
  try {
    await step(fresh, 'shared', view, () => fresh.page.goto(shared))
    assert.equal(fresh.reads, 1, 'shared-reads')
  } finally {
    await fresh.context.close()
  }
  assert.deepEqual(fresh.errors, [], 'late-shared-traffic')
  const reads = run.reads + fresh.reads
  totals.reads += reads
  totals.cases++
  console.log('ADDRESS_CASE ' + JSON.stringify({ width, peer, edit, reads }))
}

async function main() {
  const { server, files } = await serve()
  try {
    const browser = await chromium.launch({ executablePath, headless: true })
    try {
      for (const width of [390, 1280]) {
        for (const peer of ['missing', 'duplicate']) {
          for (const edit of ['clear', 'replace']) {
            await scenario(browser, files, width, peer, edit)
          }
        }
      }
      assert.deepEqual(totals, { cases: 8, steps: 60, reads: 48, edits: 12 }, 'matrix')
      console.log('ADDRESS_SUMMARY ' + JSON.stringify({ version: browser.version(), ...totals }))
    } finally {
      await browser.close()
    }
  } finally {
    const closed = once(server, 'close')
    server.close()
    await closed
  }
}

try {
  await main()
} catch (error) {
  if (!(error instanceof Error)) throw error
  const reason = error.message.split('\n', 1)[0]
  const issue = /^[a-z-]+$/.test(reason) ? reason : error.name
  console.error('ADDRESS_FAILURE ' + JSON.stringify({ ...current, issue }))
  process.exitCode = 1
}
