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
const context = createContext({ URLSearchParams })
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
  }
  assert.equal(bindings.size, 1)
  assert.equal(handlers.length, 1)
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
const rows = ['Pack  Box', 'Pack Box'].map((name, n) => ({
  name: 'escape_string_warning', source: 'routine', object: 'ops."' + name + '"()',
  setting: n ? 'on' : 'off', change: 'Reset this setting before restore.',
}))
const reason = 'Stored settings can stop pg_upgrade during restore.'
const known = { state: 'known', items: [] }
const blockers = {
  state: 'known', summary: '1 blocker',
  items: [{ check: 'U6', title: 'Removed settings', reason, total: 2 }],
}
const checklist = [{ step: 'resolve_blockers', order: 1, detail: 'Resolve U6 (2)' }]

function render(extra = {}) {
  calls = 0
  payload = {
    requested_database: database, source: { major: 18 }, target: { major: 19 },
    newest_major: 19, method: 'pg_upgrade', blockers, checklist,
    settings: { id: 'U6', reason, total: 2, status: 'block', rows },
    extension_path: known, slot_plan: known, collation_reindex: known,
    brief_id: 314, stored: true, stored_at: '2026-12-01T12:00:00Z', ...extra,
  }
  const element = React.createElement(UpgradePage, { database, databases: [{ name: database }] })
  const doc = JSDOM.fragment(renderToStaticMarkup(element))
  assert.equal(calls, 1)
  assert.equal(doc.querySelector('h2')?.textContent, 'Plan an upgrade of parcel')
  return doc
}

function checkRows(doc) {
  const names = [...doc.querySelectorAll('li bdi')]
  assert.deepEqual(names.map(n => n.textContent), rows.map(row => row.object))
  for (const [i, name] of names.entries()) {
    const fields = [...name.closest('li').querySelectorAll('code')]
    assert.deepEqual(fields.map(f => f.textContent), [rows[i].name, rows[i].setting])
    assert.equal(name.style.whiteSpace, 'pre-wrap')
    assert.equal(fields[1].style.whiteSpace, 'pre-wrap')
  }
}

const doc = render({ store_error: 'synthetic storage fault' })
const status = doc.querySelector('[role=status]')?.textContent
assert.ok(doc.textContent.includes(reason))
if (phase === 'tracked') {
  assert.ok(source.includes(previous) && !source.includes(uncertain))
  assert.equal(status, previous)
  assert.equal(doc.querySelector('li bdi'), null)
  console.log('CHECK-02 PASS tracked control exposed old wording and missing U6 rows')
} else {
  for (const text of [uncertain, mismatch, 'pre-wrap', 'no blockers found', 'resolve_blockers']) {
    assert.ok(source.includes(text), 'Missing page literal ' + text)
  }
  assert.ok(!source.includes(previous))
  assert.equal(status, uncertain)
  assert.doesNotMatch(doc.textContent, /314|synthetic storage fault|Saved as|Reused/)
  checkRows(doc)
  assert.match(render().textContent, /Saved as revision 314\./)
  assert.match(render({ stored: false }).textContent, /Reused revision 314\./)
  assert.doesNotMatch(render({ brief_id: 0 }).textContent, /Saved as|Reused/)
  console.log('CHECK-03 PASS rebuilt uncertain, saved, reused, invalid and spaced rows')
  const clear = 'no blockers found'
  for (const extra of [
    { blockers: { ...blockers, summary: clear } },
    { checklist: [{ ...checklist[0], detail: clear }] },
  ]) {
    const error = render(extra)
    assert.ok(error.querySelector('[role=alert]')?.textContent.includes(mismatch))
    assert.equal(error.querySelector('button')?.textContent, 'Retry')
    assert.doesNotMatch(error.textContent, /no blockers found|Saved as|Reused|Pack/)
  }
  console.log('CHECK-04 PASS rebuilt rejected both contradictory all-clear fields')
}
