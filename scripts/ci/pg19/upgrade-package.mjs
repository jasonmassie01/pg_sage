// Run from sidecar/web on the disposable hosted checkout. See the two phases below.
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { resolve } from 'node:path'
import { createContext, SourceTextModule, SyntheticModule } from 'node:vm'

const phase = process.argv[2]
assert.ok(['tracked', 'rebuilt'].includes(phase))
assert.equal(process.env.RUNNER_ENVIRONMENT, 'github-hosted')
assert.equal(process.env.NODE_ENV, 'production')
const require = createRequire(resolve('package.json'))
const { parse } = require('acorn')
const { JSDOM } = require('jsdom')
const React = require('react')
const { renderToStaticMarkup } = require('react-dom/server')
const read = name => readFileSync('../internal/api/' + name, 'utf8')
const digest = body => createHash('sha256').update(body).digest('hex')
const context = createContext({ URLSearchParams, TextEncoder })
const previous = 'Could not save this report. Results are shown below.'
const uncertain = 'Could not confirm whether this report was saved. Results are shown below.'
const mismatch = 'The settings check does not match this plan. Check again.'

function entryPoint() {
  assert.match(read('embed.go'), /^\/\/go:embed dist\/\*\r?\nvar staticFiles embed\.FS\s*$/m)
  const html = read('dist/index.html')
  const doc = new JSDOM(html).window.document
  const scripts = doc.querySelectorAll('script[type=module][src]')
  assert.equal(scripts.length, 1)
  for (const link of doc.querySelectorAll('link[rel=stylesheet],link[rel=modulepreload]')) {
    const file = link.getAttribute('href')
    assert.match(file, /^\/assets\/[a-zA-Z0-9][\w-]*\.(css|js)$/)
    assert.ok(read('dist' + file).length > 0)
  }
  assert.ok(doc.querySelector('link[rel=stylesheet]'))
  const src = scripts[0].getAttribute('src')
  assert.match(src, /^\/assets\/index-[\w-]+\.js$/)
  console.log('HTML', phase, digest(html))
  return src.replace('/assets/', './')
}

function* nodes(root) {
  if (!root || typeof root !== 'object') return
  if (root.type) yield root
  for (const value of Object.values(root)) yield* nodes(value)
}

function literal(node) {
  if (node?.type === 'TemplateLiteral' && !node.expressions.length) {
    return node.quasis[0].value.cooked
  }
  return node?.value
}

// Follow the route's variable binding. A preload, orphan file or string alone cannot pass.
function route(source) {
  const ast = parse(source, { ecmaVersion: 'latest', sourceType: 'module' })
  const bindings = new Map()
  const handlers = []
  const history = []
  for (const node of nodes(ast)) {
    if (node.type === 'VariableDeclarator' && node.init?.type === 'CallExpression' &&
        literal(node.init.arguments[1]) === 'UpgradePage') {
      const loads = [...nodes(node.init)].filter(n => n.type === 'ImportExpression')
      assert.equal(loads.length, 1)
      bindings.set(node.id.name, literal(loads[0].source))
    }
    if (node.type === 'Property' && (node.key.name ?? literal(node.key)) === 'upgrade' &&
        node.value.type === 'ArrowFunctionExpression') {
      handlers.push(node.value.body.arguments?.[0]?.name)
    }
    if (node.type === 'Property' && (node.key.name ?? literal(node.key)) === 'upgradeHistory' &&
        node.value.type === 'ArrowFunctionExpression') {
      history.push(node.value.body.arguments?.[0]?.name)
    }
  }
  assert.equal(bindings.size, 1)
  assert.equal(handlers.length, 1)
  if (phase === 'rebuilt') assert.deepEqual(history, handlers)
  const spec = bindings.get(handlers[0])
  assert.match(spec, /^\.\/UpgradePage-[\w-]+\.js$/)
  return spec
}

const assets = new Map()
function moduleFor(spec) {
  assert.match(spec, /^\.\/[a-zA-Z0-9][\w-]*\.js$/)
  if (!assets.has(spec)) {
    const text = read('dist/assets/' + spec.slice(2))
    const mod = new SourceTextModule(text, { context, identifier: spec })
    assets.set(spec, { text, mod })
  }
  return assets.get(spec).mod
}

// Link the real JavaScript graph, including named imports. Never evaluate the application.
const entry = entryPoint()
await moduleFor(entry).link(moduleFor)
const page = route(assets.get(entry).text)
await moduleFor(page).link(moduleFor)
// Reading descriptors before evaluation can force an uninitialized binding.
const exportsOf = spec => Object.getOwnPropertyNames(moduleFor(spec).namespace)
assert.ok(exportsOf(page).includes('UpgradePage'))
const source = assets.get(page).text
for (const spec of [entry, page]) console.log('ASSET', phase, spec, digest(assets.get(spec).text))
console.log('CHECK-01 PASS', phase, 'upgrade route linked', assets.size, 'modules')

// Render the exact page export in isolation. Use installed production React for SSR.
// The two shell calls are the alias filter and data hook. Never open a connection.
const database = 'parcel'
const endpoint = '/api/v1/databases/parcel/upgrade-brief'
let payload, calls
function shell(input, delay, reader) {
  if (input === database && delay === undefined) return null
  assert.equal(input, phase === 'tracked' ? endpoint : endpoint + '?method=pg_upgrade')
  assert.equal(delay, 0)
  assert.equal(typeof reader, 'function')
  calls++
  return { data: payload }
}

function isolated(spec) {
  if (spec.startsWith('./rolldown-runtime-')) return moduleFor(spec)
  if (phase === 'rebuilt' && /^\.\/upgradeHistory-[\w-]+\.js$/.test(spec)) {
    // Vite extracted the shared route helpers. Link their real bytes in the
    // isolated graph, without initializing the application entry module.
    const body = assets.get(spec).text
    console.log('ASSET', phase, spec, digest(body))
    return new SourceTextModule(body, { context, identifier: spec })
  }
  const runtime = { ...React, ...require('react/jsx-runtime') }
  let adapter
  if (spec === entry) adapter = shell
  else if (spec.startsWith('./react-runtime-')) adapter = () => runtime
  else if (spec.startsWith('./api-')) adapter = () => assert.fail('Unexpected transport')
  else assert.fail('Unexpected page import ' + spec)
  const names = exportsOf(spec)
  return new SyntheticModule(names, function () {
    for (const name of names) this.setExport(name, adapter)
  }, { context })
}

const component = new SourceTextModule(source, { context })
await component.link(isolated)
await component.evaluate()
const { UpgradePage } = component.namespace
assert.equal(typeof UpgradePage, 'function')
const title = 'Stored settings to fix before restore'
const reason = 'Stored settings can stop pg_upgrade during restore even if its check succeeds.'
const reset = 'Reset the escape_string_warning default on the source database, even if it is on.'
const compare = 'Cluster-wide defaults can disappear during pg_upgrade. ' +
  'Compare them on the copy before cutover.'
const practice = 'Upgrade a copy. Compare pg_column_compression on stored, non-NULL column values.'
const locks = 'The old max_locks_per_transaction value can leave less lock space than ' +
  'the PostgreSQL 19 default, so rehearse your peak workload on a copy.'
const warning = {
  name: 'escape_string_warning', source: 'database', object: 'warehouse', setting: 'on',
  change: 'removed in PostgreSQL 19. Reset the setting even when its value is on.',
}
const server = {
  name: 'max_locks_per_transaction', source: 'configuration file', object: 'server', setting: '',
  change: 'Verify lock space with the planned server settings on a copy.',
}
const globalRow = {
  name: 'work_mem', source: 'global', object: 'all roles and databases', setting: '',
  change: 'Compare this default on the copy. Reapply it only if needed and supported.',
}

function steps(id, global) {
  let first = global ? 'no blockers found' : 'U6 ' + title + ' (1)'
  if (id === 'P02' || id === 'P04') first += '. ' + reset
  return [
    ['resolve_blockers', 'Resolve the blockers', first],
    ['extension_path', id === 'P05' ? reset : 'Prepare extensions', 'Only plpgsql.'],
    ['reindex_plan', 'Review sorting changes', 'No indexes to reindex.'],
    ['slot_plan', 'Review replication', 'No logical slots or subscriptions.'],
    ['rehearsal', 'Try the upgrade on a copy first', practice + ' ' + (global ? compare : locks)],
    ['cutover', 'Cut over', 'Run the upgrade in a window.'],
    ['post_upgrade', 'After the upgrade', 'Refresh statistics.'],
  ].map(([step, name, detail], i) => ({
    order: i + 1, step, title: name, detail, owner: [2, 6].includes(i) ? 'pg_sage' : 'operator',
  }))
}

function fixture(id) {
  const global = id === 'P03'
  const known = { state: 'known', items: [] }
  const items = global ? [] : [{ check: 'U6', title, reason, total: 1 }]
  const rows = global ? [globalRow] : [warning, server]
  const settings = {
    id: 'U6', rows, total: rows.length, status: global ? 'warn' : 'block',
    title: global ? 'Settings to check on PostgreSQL 19' : title,
    reason: global ? compare : reason,
  }
  return {
    database: id === 'P04' ? 'parcel' : 'warehouse', requested_database: database,
    source: { major: 18, version_num: 180007 }, target: { major: 19 }, newest_major: 19,
    method: 'pg_upgrade', settings, checklist: steps(id, global),
    blockers: { state: 'known', summary: global ? 'no blockers found' : '1 blocker', items },
    extension_path: known, slot_plan: known, collation_reindex: known, query_time_share: known,
    brief_id: 314, stored: true, stored_at: '2026-12-01T12:00:00Z',
  }
}

function scenario(id) {
  const combined = id === 'P06' || id === 'P07'
  const report = structuredClone(fixture(combined ? 'P02' : id))
  if (combined) {
    report.settings.rows.push({ ...globalRow })
    report.settings.total++
    report.settings.reason += ' ' + compare
    report.blockers.items[0].reason = report.settings.reason
    if (id === 'P06') report.checklist[4].detail += ' ' + compare
  }
  if (id === 'P08') report.store_error = 'synthetic storage fault'
  return report
}

function render(id) {
  calls = 0
  payload = scenario(id)
  if (phase === 'tracked') payload.store_error = 'synthetic storage fault'
  const element = React.createElement(UpgradePage, { database, databases: [{ name: database }] })
  const doc = JSDOM.fragment(renderToStaticMarkup(element))
  assert.equal(calls, 1)
  assert.equal(doc.querySelector('h2')?.textContent, 'Plan an upgrade of parcel')
  return doc
}

function check(id, rejected) {
  const before = scenario(id)
  const doc = render(id)
  assert.deepEqual(payload, before)
  const alert = doc.querySelector('[role=alert]')
  const visible = [...doc.querySelectorAll('li bdi')].map(n => n.closest('li'))
  const list = [...doc.querySelectorAll('ol > li')]
  const saved = doc.textContent.includes('Saved as revision 314.')
  const fields = visible.map(item => [...item.querySelectorAll('p')].map(n => n.textContent))
  const steps = list.map(item => item.querySelector('p')?.textContent)
  const conflict = Boolean(alert?.textContent.includes(mismatch))
  const retry = alert?.querySelector('button')?.textContent === 'Retry'
  const same = (x, y) => JSON.stringify(x) === JSON.stringify(y)
  const expected = before.settings.rows.map(r => [
    r.source + ' · ' + r.object, r.name + (r.setting ? ' = ' + r.setting : ''), r.change,
  ])
  const rowsMatch = same(fields, expected)
  const stepsMatch = same(steps, before.checklist.map(row => row.detail))
  const labels = list.map(li => li.firstElementChild?.textContent)
  const labelsMatch = same(labels, before.checklist.map(row =>
    row.step === 'post_upgrade' ? 'Afterwards' : row.title))
  const uncertainSave = doc.querySelector('[role=status]')?.textContent === uncertain &&
    !/saved as|reused|314|synthetic storage fault/i.test(doc.textContent)
  const receipt = id === 'P08' ? uncertainSave : saved
  const noAdvice = !doc.textContent.includes('Settings to review') &&
    !doc.textContent.includes(reset) && !doc.textContent.includes(compare)
  const good = rejected ? conflict && retry && !saved && !steps.length && !fields.length &&
    noAdvice && !alert.querySelector('button').disabled :
    !alert && receipt && rowsMatch && stepsMatch && labelsMatch && steps.length === 7
  const details = {
    id, rejected, conflict, retry, saved, fields, steps, rowsMatch, stepsMatch,
    labelsMatch, uncertainSave, noAdvice,
  }
  console.log('PACKAGE_CASE ' + JSON.stringify({ ...details, good }))
  return good
}

if (phase === 'tracked') {
  const control = render('P01')
  assert.ok(source.includes(previous) && !source.includes(uncertain))
  assert.equal(control.querySelector('[role=status]')?.textContent, previous)
  assert.equal(control.querySelector('li bdi'), null)
  console.log('CHECK-02 PASS tracked control exposed old wording and missing U6 rows')
} else {
  assert.ok(!source.includes(previous))
  const names = ['P01', 'P02', 'P03', 'P04', 'P05', 'P06', 'P07', 'P08']
  const results = names.map(id => check(id, ['P04', 'P05', 'P07'].includes(id)))
  const pass = results.filter(Boolean).length
  const failures = names.length - pass
  console.log('PACKAGE_TOTAL ' + JSON.stringify({ pass, failures, skipped: 0 }))
  if (pass !== names.length) process.exitCode = 1
}
