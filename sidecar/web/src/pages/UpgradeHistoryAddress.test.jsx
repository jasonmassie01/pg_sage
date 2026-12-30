import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { resolveSelectedDB } from '../lib/selectedDatabase'
import { renderRoute } from '../routeRender'
import { canonicalRoute, routeParam } from '../routes'
import { settleView } from '../test/settleView'

const original = { url: window.location.href, state: window.history.state }
const shop = { name: 'shop', registration_key: 'shop-1' }
const west = { name: 'West_2.db-7', registration_key: 'west-1' }
const peer = { name: 'next', registration_key: 'next-1' }
const other = { ...peer, registration_key: 'next-2' }
const missing = [shop, west]
const unique = [shop, west, peer]
const duplicate = [...unique, other]
const method = 'Upgrade method'
const comparison = 'Compare extensions with a database at that version'
const saved = '#/advanced/upgrade/history?database='
const home = saved + 'shop'
const logical = home + '&method=logical'
const blue = home + '&method=blue_green'
const target = '&target_database=next'
const alternate = '&target_database=West_2.db-7'
const blocked = logical + target
const field = name => screen.getByRole('combobox', { name })
const edit = (name, value) => fireEvent.change(field(name), { target: { value } })

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  window.history.replaceState(original.state, '', original.url)
})

function report(mode, name = '', source = shop) {
  return {
    requested_database: source.name, database: 'copy-' + source.name,
    method: mode, target_database: name, current_major: 18, newest_major: 19,
    revisions: [], more: false,
  }
}

function view(rows, callbacks) {
  const route = canonicalRoute(window.location.hash)
  const databases = rows.map(row => ({ ...row }))
  const database = resolveSelectedDB(routeParam(route, 'database'), databases)
  const fleetData = { databases }
  const ctx = {
    route, database, databases, databaseInventory: databases, ...callbacks,
    fleetData, fleetLoading: false, fleetQuery: { data: fleetData, loading: false },
    selectedDatabase: databases.find(row => row.name === database) ?? null,
  }
  return renderRoute(route.split('?')[0], ctx).node
}

function noLive() {
  expect(screen.queryByRole('button', { name: 'Check again' })).toBeNull()
  expect(screen.queryByRole('heading', { name: 'What blocks it' })).toBeNull()
  expect(screen.queryByText(/^Checking .*…$/)).toBeNull()
}

// Capture every call, including canceled reads. Deliver obsolete replies on demand.
function transport() {
  const calls = []
  vi.stubGlobal('fetch', (url, init) => new Promise(resolve => {
    calls.push({ url, init, resolve })
  }))
  function quiet() {
    expect(calls.map(call => call.url)).toEqual([])
    noLive()
  }
  function take(data, revision) {
    noLive()
    expect(calls.map(call => call.url)).toHaveLength(1)
    const { url, init, resolve } = calls.shift()
    const [path, query, ...extra] = url.split('?')
    const base = '/api/v1/databases/' + encodeURIComponent(data.requested_database)
    expect(path).toBe(base + '/upgrade-brief/history')
    expect(extra).toEqual([])
    const params = { view: 'handoff', method: data.method }
    if (data.target_database) params.target_database = data.target_database
    if (revision) params.revision = revision
    expect([...new URLSearchParams(query)].sort()).toEqual(Object.entries(params).sort())
    expect(init.method ?? 'GET').toBe('GET')
    expect(init.cache).toBe('no-store')
    expect(init.signal.aborted).toBe(false)
    return {
      signal: init.signal,
      async reply(body = data, status = 200) {
        await act(async () => { resolve(Response.json(body, { status })) })
        quiet()
      },
    }
  }
  return { quiet, take }
}

// Model the shell's replacement separately from opening a saved page. Read the hash back
// on each render so a local edit alone can never supply the address under test.
async function visit(hash, rows, mode = 'both') {
  const api = transport()
  const opens = []
  const changes = []
  const callbacks = {}
  if (mode !== 'replace') callbacks.openSavedUpgrade = link => opens.push(link)
  if (mode !== 'open') callbacks.replaceSavedUpgrade = link => {
    changes.push(link)
    window.history.replaceState(window.history.state, '', link)
  }
  window.history.replaceState(null, '', hash)
  let mounted = render(view(rows, callbacks))
  await settleView()
  function address(expected, edits = []) {
    expect(window.location.hash).toBe(expected)
    expect(changes).toEqual(edits)
    expect(opens).toEqual([])
  }
  async function show(members = unique) {
    mounted.rerender(view(members, callbacks))
    await settleView()
  }
  async function reload(members = unique) {
    mounted.unmount()
    mounted = render(view(members, callbacks))
    await settleView()
  }
  return { ...api, address, show, reload }
}

function selected(data) {
  const name = 'Saved checklists for ' + data.requested_database
  expect(screen.getByRole('heading', { name })).toBeVisible()
  expect(field(method)).toHaveValue(data.method)
  expect(field(comparison)).toHaveValue(data.target_database)
  noLive()
}

function unavailable(page, data = report('logical', 'next')) {
  page.quiet()
  selected(data)
  expect(screen.getByText(/is unavailable.*offline copy/i)).toBeVisible()
  expect(screen.queryByRole('button', { name: 'Refresh list' })).toBeNull()
  expect(document.body).not.toHaveTextContent(/copy-|Saved revision|No matching saved checklist/)
}

function listed(data) {
  selected(data)
  expect(screen.getByText(data.database)).toBeVisible()
  expect(screen.getByText(/Historical only/i)).toBeVisible()
  expect(screen.getByText(/No matching saved checklist/i)).toBeVisible()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.queryByRole('button', { name: /^Open revision / })).toBeNull()
  expect(document.body).not.toHaveTextContent(/Saved revision|Obsolete instruction/)
}

async function read(page, data) {
  await page.take(data).reply()
  listed(data)
}

it.each([
  ['changing a missing', missing, 'next', west.name, logical + alternate],
  ['clearing a missing', missing, 'next', '', logical],
  ['changing a duplicate', duplicate, 'next', west.name, logical + alternate],
  ['clearing a duplicate', duplicate, 'next', '', logical],
  ['changing a self', unique, 'shop', west.name, logical + alternate],
  ['clearing a self', unique, 'shop', '', logical],
])('replays the saved link after %s comparison', async (_, rows, old, value, next) => {
  const first = logical + '&target_database=' + old
  const page = await visit(first, rows)
  unavailable(page, report('logical', old))
  page.address(first)
  edit(comparison, value)
  page.address(next, [next])
  await page.show(rows)
  const data = report('logical', value)
  await read(page, data)
  await page.show()
  page.quiet()
  listed(data)
  const shared = window.location.hash
  await page.reload()
  await read(page, data)
  page.address(next, [next])
  expect(shared).toBe(next)
  window.history.replaceState(null, '', first)
  await page.show()
  if (old === shop.name) unavailable(page, report('logical', old))
  else await read(page, report('logical', old))
  window.history.replaceState(null, '', shared)
  await page.show()
  await read(page, data)
  page.address(next, [next])
})

it.each([
  ['missing', missing, 'blue_green', blue + target],
  ['duplicate', duplicate, 'pg_upgrade', home + target],
])('remembers a method edit while a %s peer still blocks the read', async (
  _, rows, choice, next,
) => {
  const page = await visit(blocked, rows)
  unavailable(page)
  edit(method, choice)
  const data = report(choice, 'next')
  page.address(next, [next])
  await page.show(rows)
  unavailable(page, data)
  await page.reload(duplicate)
  unavailable(page, data)
  await page.show([])
  page.quiet()
  await page.show([shop, other, peer, west])
  unavailable(page, data)
  await page.show()
  await read(page, data)
  page.address(next, [next])
})

it.each([
  ['clear', '', blue],
  ['change', west.name, blue + alternate],
])('keeps the new method through peer %s and reload with replacement alone', async (
  _, value, next,
) => {
  const page = await visit(blocked, duplicate, 'replace')
  unavailable(page)
  edit(method, 'blue_green')
  await page.show(duplicate)
  unavailable(page, report('blue_green', 'next'))
  page.address(blue + target, [blue + target])
  edit(comparison, value)
  await page.show(duplicate)
  const data = report('blue_green', value)
  await read(page, data)
  await page.reload()
  await read(page, data)
  page.address(next, [blue + target, next])
})

it('replaces edits in one entry and restores a different database on Back', async () => {
  const previous = saved + west.name + '&method=blue_green&target_database=shop'
  const before = report('blue_green', 'shop', west)
  const page = await visit(previous, missing)
  await read(page, before)
  window.history.pushState(null, '', blocked)
  const length = window.history.length
  await page.show(missing)
  unavailable(page)
  edit(comparison, '')
  await page.show(missing)
  await read(page, report('logical'))
  edit(comparison, west.name)
  await page.show(missing)
  const next = logical + alternate
  const data = report('logical', west.name)
  await read(page, data)
  page.address(next, [logical, next])
  expect(window.history.length).toBe(length)
  window.history.back()
  await waitFor(() => expect(window.location.hash).toBe(previous))
  await page.show()
  await read(page, before)
  page.address(previous, [logical, next])
  window.history.forward()
  await waitFor(() => expect(window.location.hash).toBe(next))
  await page.show()
  await read(page, data)
  page.address(next, [logical, next])
})

it('keeps recovery local when the caller only supplies openSavedUpgrade', async () => {
  const page = await visit(blocked, duplicate, 'open')
  unavailable(page)
  edit(method, 'blue_green')
  unavailable(page, report('blue_green', 'next'))
  edit(comparison, '')
  await read(page, report('blue_green'))
  page.address(blocked)
  await page.reload()
  await read(page, report('logical', 'next'))
  page.address(blocked)
})

const revision = {
  id: '9007199254740993', stored_at: '2026-12-12T12:34:56.123456Z',
  source_major: 17, target_major: 18, hash: 'bc'.repeat(32),
}
const prior = { ...report('logical', 'next'), revisions: [revision] }
const steps = [
  'resolve_blockers', 'extension_path', 'reindex_plan', 'slot_plan',
  'rehearsal', 'cutover', 'post_upgrade',
]
const detail = {
  ...prior,
  checklist: steps.map((step, index) => ({
    step, order: index + 1, owner: step === 'reindex_plan' ? 'pg_sage' : 'operator',
    title: 'Review ' + step, detail: 'Obsolete instruction ' + step,
  })),
}

async function pending(page, phase) {
  const request = page.take(prior)
  if (phase !== 'detail') return request
  await request.reply()
  const name = 'Open revision ' + revision.id
  fireEvent.click(screen.getByRole('button', { name }))
  return page.take(prior, revision.id)
}

it.each([
  ['list', missing, prior, 200],
  ['detail', duplicate, detail, 200],
  ['error', duplicate, { error: 'Previous request failed' }, 503],
])('discards a late %s after a peer becomes unavailable and is replaced', async (
  phase, rows, stale, status,
) => {
  const page = await visit(blocked, unique)
  const old = await pending(page, phase)
  await page.show(rows)
  expect(old.signal.aborted).toBe(true)
  unavailable(page)
  edit(comparison, west.name)
  const next = logical + alternate
  await page.show(rows)
  const data = report('logical', west.name)
  const interrupted = page.take(data)
  await old.reply(stale, status)
  selected(data)
  page.address(next, [next])
  expect(screen.getByRole('status')).toHaveTextContent('Looking for saved steps')
  expect(screen.queryByRole('alert')).toBeNull()
  expect(document.body).not.toHaveTextContent(/copy-|Saved revision|Obsolete instruction/)
  await page.reload()
  expect(interrupted.signal.aborted).toBe(true)
  await read(page, data)
  await interrupted.reply({ ...data, revisions: [revision] })
  listed(data)
  page.address(next, [next])
  expect(document.body).not.toHaveTextContent('Previous request failed')
})

it('retains the replacement and method when a history read fails and is retried', async () => {
  const page = await visit(blocked, duplicate)
  unavailable(page)
  edit(comparison, west.name)
  const next = logical + alternate
  await page.show(duplicate)
  const data = report('logical', west.name)
  await page.take(data).reply({ error: 'History temporarily unavailable' }, 503)
  expect(screen.getByRole('alert')).toHaveTextContent('History temporarily unavailable')
  selected(data)
  page.address(next, [next])
  fireEvent.click(screen.getByRole('button', { name: 'Refresh list' }))
  await read(page, data)
  page.address(next, [next])
})

it.each([
  ['absent source', blocked, [west, peer]],
  ['duplicate source', blocked, [...unique, { ...shop, registration_key: 'shop-2' }]],
  ['empty source', saved + '&method=logical', [shop]],
  ['duplicate method', blocked + '&method=blue_green', unique],
  ['empty comparison', logical + '&target_database=', unique],
  ['duplicate comparison', blocked + alternate, unique],
])('does not rewrite or read an unusable address with %s', async (_, hash, rows) => {
  const page = await visit(hash, rows)
  page.quiet()
  expect(screen.getByText(/offline copy/i)).toBeVisible()
  expect(screen.queryByRole('combobox', { name: method })).toBeNull()
  page.address(hash)
})
