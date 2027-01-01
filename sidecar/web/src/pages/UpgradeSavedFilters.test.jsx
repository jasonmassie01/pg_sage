import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { resolveSelectedDB } from '../lib/selectedDatabase'
import { renderRoute } from '../routeRender'
import { canonicalRoute, routeParam } from '../routes'
import { settleView } from '../test/settleView'

const originalURL = window.location.href
const shop = { name: 'shop', registration_key: 'shop-1' }
const west = { name: 'West_2.db-7', registration_key: 'west-1' }
const peer = { name: 'candidate', registration_key: 'peer-1' }
const otherPeer = { ...peer, registration_key: 'peer-2' }
const fleet = [shop, west, peer]
const method = 'Upgrade method'
const comparison = 'Compare extensions with a database at that version'
const saved = '#/advanced/upgrade/history?database='
const home = saved + shop.name
const away = saved + west.name
const logical = home + '&method=logical'
const paired = logical + '&target_database=candidate'
const revision = {
  id: '9007199254740993', stored_at: '2026-12-12T12:34:56.123456Z',
  source_major: 17, target_major: 18, hash: 'bc'.repeat(32),
}
const steps = [
  'resolve_blockers', 'extension_path', 'reindex_plan', 'slot_plan',
  'rehearsal', 'cutover', 'post_upgrade',
]

function historyFor(member, mode = 'pg_upgrade', target = '') {
  return {
    requested_database: member.name, database: 'copy-' + member.name,
    current_major: 18, newest_major: 19, method: mode, target_database: target,
    revisions: [revision], more: false,
  }
}

const initial = historyFor(shop)
const survivor = historyFor(west)
const unpaired = historyFor(shop, 'logical')
const compared = historyFor(shop, 'logical', peer.name)
const chosen = name => screen.getByRole('combobox', { name })
const edit = (name, value) => fireEvent.change(chosen(name), { target: { value } })
const button = name => screen.getByRole('button', { name })
const open = 'Open revision ' + revision.id

function detail(data) {
  return {
    ...data,
    checklist: steps.map((step, index) => ({
      step, order: index + 1, owner: step === 'reindex_plan' ? 'pg_sage' : 'operator',
      title: 'Review ' + step, detail: 'Instruction from ' + data.database + ' ' + step,
    })),
  }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', originalURL)
})

function view(hash, rows, openSavedUpgrade) {
  window.history.replaceState(null, '', hash)
  const route = canonicalRoute(window.location.hash)
  const databases = rows.map(row => ({ ...row }))
  const database = resolveSelectedDB(routeParam(route, 'database'), databases)
  const fleetData = { databases }
  const ctx = {
    route, database, databases, databaseInventory: databases, openSavedUpgrade,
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

function verifyGet({ url, init }, data, id) {
  const [path, query, ...extra] = url.split('?')
  const base = '/api/v1/databases/' + encodeURIComponent(data.requested_database)
  expect(path).toBe(base + '/upgrade-brief/history')
  expect(extra).toEqual([])
  const params = { view: 'handoff', method: data.method }
  if (data.target_database) params.target_database = data.target_database
  if (id) params.revision = id
  expect([...new URLSearchParams(query)].sort()).toEqual(Object.entries(params).sort())
  expect(init.method ?? 'GET').toBe('GET')
  expect(init.cache).toBe('no-store')
  expect(init.signal.aborted).toBe(false)
}

// The transport deliberately delivers old replies even after the page aborts them.
async function visit(hash = home, rows = fleet, withCallback = true) {
  const calls = []
  const moves = []
  const navigate = withCallback ? link => moves.push(link) : undefined
  vi.stubGlobal('fetch', (url, init) => new Promise(resolve => {
    calls.push({ url, init, resolve })
  }))
  let mounted = render(view(hash, rows, navigate))
  await settleView()
  function quiet() {
    expect(calls.map(call => call.url)).toEqual([])
    noLive()
  }
  function take(data, id) {
    noLive()
    expect(calls.map(call => call.url)).toHaveLength(1)
    const call = calls.shift()
    verifyGet(call, data, id)
    return {
      signal: call.init.signal,
      async reply(body, status = 200) {
        await act(async () => { call.resolve(Response.json(body, { status })) })
        quiet()
      },
    }
  }
  async function show(next, members = fleet) {
    mounted.rerender(view(next, members, navigate))
    await settleView()
  }
  async function reload(members = fleet) {
    mounted.unmount()
    mounted = render(view(window.location.hash, members, navigate))
    await settleView()
  }
  return { moves, quiet, take, show, reload }
}

function cleared() {
  noLive()
  expect(document.body).not.toHaveTextContent(/copy-|Instruction from|Saved revision/)
  expect(screen.queryByRole('button', { name: /^Open revision / })).toBeNull()
  expect(screen.queryByText(/No matching saved checklist/i)).toBeNull()
}

function unavailable(page) {
  page.quiet()
  cleared()
  expect(screen.getByText(/offline (?:copy|checklist)/i)).toBeVisible()
  expect(page.moves).toEqual([])
}

function listed(data) {
  noLive()
  expect(screen.getByText(data.database)).toBeVisible()
  expect(screen.getByText(/Historical only/i)).toBeVisible()
  expect(chosen(method)).toHaveValue(data.method)
  const select = screen.queryByRole('combobox', { name: comparison })
  if (data.target_database || select) expect(select).toHaveValue(data.target_database)
  expect(screen.queryByRole('alert')).toBeNull()
  expect(document.body).not.toHaveTextContent(/Instruction from|Saved revision/)
  if (data.revisions.length) {
    expect(button(open)).toBeEnabled()
  } else {
    expect(screen.getByText(/No matching saved checklist/i)).toBeVisible()
    expect(screen.queryByRole('button', { name: open })).toBeNull()
  }
}

async function list(page, data) {
  await page.take(data).reply(data)
  listed(data)
}

async function pending(page, data) {
  await list(page, data)
  fireEvent.click(button(open))
  return page.take(data, revision.id)
}

async function opened(request, data) {
  const copy = detail(data)
  await request.reply(copy)
  expect(screen.getByRole('heading', { name: 'Saved revision ' + revision.id })).toBeVisible()
  for (const step of copy.checklist) expect(screen.getByText(step.detail)).toBeVisible()
}

it.each([
  ['method', home, method, 'logical', logical, unpaired],
  ['peer', logical, comparison, peer.name, paired, compared],
  ['clear peer', paired, comparison, '', logical, unpaired],
  ['default method', paired, method, 'pg_upgrade', home + '&target_database=candidate',
    historyFor(shop, 'pg_upgrade', peer.name)],
  ['blue/green', paired, method, 'blue_green',
    home + '&method=blue_green&target_database=candidate',
    historyFor(shop, 'blue_green', peer.name)],
  ['switch peer', paired, comparison, west.name,
    logical + '&target_database=' + west.name, historyFor(shop, 'logical', west.name)],
])('keeps the saved link consistent on reload after editing %s', async (
  _, start, field, value, next, after,
) => {
  const before = { [home]: initial, [logical]: unpaired, [paired]: compared }[start]
  const page = await visit(start)
  const previous = await pending(page, before)
  edit(field, value)
  expect(page.moves).toEqual([next])
  await page.show(page.moves[0])
  expect(previous.signal.aborted).toBe(true)
  cleared()
  await list(page, after)
  await previous.reply(detail(before))
  listed(after)
  await page.reload()
  await list(page, after)
  expect(window.location.hash).toBe(next)
  expect(page.moves).toEqual([next])
})

it.each([
  ['method', method, 'logical', logical, unpaired],
  ['comparison', comparison, west.name, home + '&target_database=' + west.name,
    historyFor(shop, 'pg_upgrade', west.name)],
])('opens the survivor with its own defaults after editing %s', async (
  _, field, value, link, edited,
) => {
  const page = await visit()
  await list(page, initial)
  edit(field, value)
  // Replay only an actual navigation. An unchanged hash can strand local choices on the old page.
  if (page.moves.length) await page.show(page.moves[0])
  const old = await pending(page, edited)
  const address = window.location.hash
  await page.show(address, [])
  page.quiet()
  cleared()
  expect(old.signal.aborted).toBe(true)
  await page.show(address, [west])
  page.quiet()
  cleared()
  const anchor = screen.getByRole('link', { name: 'Open saved checklists for ' + west.name })
  expect(anchor).toHaveAttribute('href', away)
  fireEvent.click(anchor)
  await waitFor(() => expect(window.location.hash).toBe(away))
  await page.show(window.location.hash, [west])
  await list(page, survivor)
  await old.reply(detail(edited))
  listed(survivor)
  expect(screen.queryByText(initial.database)).toBeNull()
  await page.reload([west])
  await list(page, survivor)
  expect(page.moves).toEqual([link])
})

it('reads the new URL after source, peer and method changes during an empty poll', async () => {
  const page = await visit(paired)
  const old = await pending(page, compared)
  await page.show(paired, [])
  page.quiet()
  cleared()
  const next = away + '&method=blue_green&target_database=shop'
  await page.show(next, [])
  page.quiet()
  cleared()
  await page.show(next, [west, peer])
  unavailable(page)
  expect(old.signal.aborted).toBe(true)
  await old.reply(detail(compared))
  unavailable(page)
  await page.show(next)
  const recovered = historyFor(west, 'blue_green', shop.name)
  await list(page, recovered)
  await page.reload()
  await list(page, recovered)
  expect(page.moves).toEqual([])
})

it('discards late lists across adjacent source links with identical URL filters', async () => {
  const page = await visit(paired)
  const old = page.take(compared)
  const next = away + '&method=logical&target_database=candidate'
  await page.show(next)
  expect(old.signal.aborted).toBe(true)
  cleared()
  const fresh = { ...historyFor(west, 'logical', peer.name), revisions: [] }
  await list(page, fresh)
  await old.reply(compared)
  listed(fresh)
  expect(screen.queryByText(compared.database)).toBeNull()
  expect(page.moves).toEqual([])
})

it('follows peer-only URL changes while the previous peer stays unavailable', async () => {
  const page = await visit(paired, [shop, west])
  unavailable(page)
  const next = logical + '&target_database=' + west.name
  await page.show(next, [shop, west])
  const pendingWest = await pending(page, historyFor(shop, 'logical', west.name))
  await page.show(paired, [shop, west])
  unavailable(page)
  expect(pendingWest.signal.aborted).toBe(true)
  await pendingWest.reply(detail(historyFor(shop, 'logical', west.name)))
  unavailable(page)
  await page.show(logical, [shop, west])
  await list(page, unpaired)
  expect(page.moves).toEqual([])
})

it('retains local saved controls for a caller without navigation', async () => {
  const page = await visit(home, fleet, false)
  await list(page, initial)
  edit(method, 'logical')
  await list(page, unpaired)
  edit(comparison, peer.name)
  await opened(await pending(page, compared), compared)
  expect(window.location.hash).toBe(home)
  expect(page.moves).toEqual([])
})

it.each([
  ['zero rows', []],
  ['missing source', [west, peer]],
  ['duplicate source', [...fleet, { ...shop, registration_key: 'shop-2' }]],
  ['missing peer', [shop, west]],
  ['duplicate peer', [...fleet, otherPeer]],
  ['duplicate in reverse order', [shop, otherPeer, peer, west]],
  ['duplicate with identical registration', [...fleet, { ...peer }]],
])('waits for a unique source and peer on a cold load with %s', async (_, rows) => {
  const page = await visit(paired, rows)
  unavailable(page)
  await page.show(paired)
  await list(page, compared)
  expect(page.moves).toEqual([])
})

it.each([
  ['peer disappears', [shop, west]],
  ['second peer appended', [...fleet, otherPeer]],
  ['second peer first', [shop, otherPeer, peer, west]],
])('removes open revision detail when the %s', async (_, rows) => {
  const page = await visit(paired)
  await opened(await pending(page, compared), compared)
  await page.show(paired, rows)
  unavailable(page)
  await page.show(paired, [shop, otherPeer, peer])
  unavailable(page)
  await page.show(paired, [shop, otherPeer])
  cleared()
  await list(page, { ...compared, revisions: [] })
  expect(page.moves).toEqual([])
})

it.each(['list', 'detail'])('rejects a late %s after duplicate peers resolve', async phase => {
  const page = await visit(paired)
  const old = phase === 'detail' ? await pending(page, compared) : page.take(compared)
  await page.show(paired, [...fleet, otherPeer])
  unavailable(page)
  expect(old.signal.aborted).toBe(true)
  await page.show(paired, [shop, otherPeer, peer])
  unavailable(page)
  await page.show(paired, [shop, peer])
  const empty = { ...compared, revisions: [] }
  await list(page, empty)
  await old.reply(phase === 'detail' ? detail(compared) : compared)
  listed(empty)
  expect(page.moves).toEqual([])
})

it.each([
  ['source', { ...shop, registration_key: 'shop-2' }, peer],
  ['peer', shop, otherPeer],
])('replaces a unique %s registration and ignores a late error', async (_, source, target) => {
  const page = await visit(paired)
  const old = await pending(page, compared)
  await page.show(paired, [source, target, west])
  expect(old.signal.aborted).toBe(true)
  cleared()
  await list(page, compared)
  await old.reply({ error: 'Retired registration' }, 503)
  listed(compared)
  expect(document.body).not.toHaveTextContent('Retired registration')
  await page.show(paired, [target, west, source])
  page.quiet()
  listed(compared)
  expect(page.moves).toEqual([])
})
