import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { canonicalRoute } from '../routes'
import { renderRoute } from '../routeRender'
import { settleView } from '../test/settleView'

const planner = '#/advanced/upgrade?database=shop'
const saved = '#/advanced/upgrade/history?database=shop'
const base = '/api/v1/databases/shop/upgrade-brief'
const shop = { name: 'shop', registration_key: '1' }
const compare = { name: 'next', registration_key: '2' }
const both = [shop, compare]
const peerLabel = 'Compare extensions with a database at that version'
const empty = {
  database: 'shop', requested_database: 'shop', current_major: 19, newest_major: 19,
  revisions: [], more: false, target_database: '', method: 'pg_upgrade',
}
const button = name => screen.getByRole('button', { name })
const choose = (name, value) => fireEvent.change(screen.getByRole('combobox', { name }),
  { target: { value } })
const oldURL = window.location.href

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', oldURL)
})

// Keep the real renderer and UpgradePage. Drive hash navigation separately so an extra
// read started inside the old planner is observable before the browser changes pages.
async function start(hash = planner, rows = both) {
  const requests = []
  const moves = []
  vi.stubGlobal('fetch', (url, init) => new Promise(resolve => {
    requests.push({ url, init, resolve })
  }))
  const quiet = () => expect(requests.map(r => r.url)).toEqual([])
  const mount = async (address, inventory = both) => {
    window.history.replaceState(null, '', address)
    const route = canonicalRoute(window.location.hash)
    const ctx = {
      route, database: 'shop', selectedDatabase: shop, databases: inventory,
      databaseInventory: inventory, openSavedUpgrade: link => moves.push(link),
      fleetData: { databases: inventory }, fleetQuery: { data: { databases: inventory } },
    }
    const mounted = render(renderRoute(route.split('?')[0], ctx).node)
    await settleView()
    return mounted
  }
  const first = await mount(hash, rows)
  function take({ method = 'pg_upgrade', target_database: peer } = {}, history = true) {
    expect(requests.map(r => r.url)).toHaveLength(1)
    const { url, init, resolve } = requests.shift()
    const [path, q] = url.split('?')
    expect(path).toBe(base + (history ? '/history' : ''))
    const args = { method }
    if (peer) args.target_database = peer
    if (history) args.view = 'handoff'
    expect([...new URLSearchParams(q)].sort()).toEqual(Object.entries(args).sort())
    expect(init.method ?? 'GET').toBe('GET')
    expect(init.cache).toBe('no-store')
    expect(init.signal.aborted).toBe(false)
    return async (data, status = 200) => {
      await act(async () => { resolve(Response.json(data, { status })) })
      quiet()
    }
  }
  return { first, mount, moves, quiet, take }
}

function verify(data) {
  expect(screen.getByText(/No matching saved checklist/i)).toBeVisible()
  expect(screen.getByText(/Historical only/i)).toBeVisible()
  expect(screen.queryByRole('button', { name: 'Check again' })).toBeNull()
  expect(screen.getByRole('combobox', { name: 'Upgrade method' })).toHaveValue(data.method)
  expect(screen.getByRole('combobox', { name: peerLabel })).toHaveValue(data.target_database)
  expect(button('Refresh list')).toBeEnabled()
}

const logical = { method: 'logical' }
const paired = { method: 'blue_green', target_database: 'next' }

async function live(page, options) {
  const section = { state: 'known', items: [] }
  await page.take(options, false)({
    database: 'shop', requested_database: 'shop', method: 'pg_upgrade', ...options,
    source: { major: 18 }, target: { major: 19 }, newest_major: 19,
    blockers: section, slot_plan: section, extension_path: section, collation_reindex: section,
  })
  expect(screen.getByRole('heading', { name: 'What blocks it' })).toBeVisible()
}

it.each([
  ['a physical plan', {}, ''],
  ['a logical plan', logical, '&method=logical'],
  ['a paired plan', paired, '&method=blue_green&target_database=next'],
  ['a failed check', null, ''],
])('enters a saved address and stays there on reload after %s', async (_, options, query) => {
  const page = await start()
  if (!options) {
    await page.take({}, false)({ error: 'Read unavailable' }, 503)
    expect(screen.getByRole('alert')).toHaveTextContent('Read unavailable')
  } else {
    await live(page, {})
    if (options.method) {
      choose('Upgrade method', options.method)
      await live(page, { method: options.method })
    }
    if (options.target_database) {
      choose(peerLabel, options.target_database)
      await live(page, options)
    }
  }
  fireEvent.click(button('Open saved checklist'))
  await settleView()
  expect(page.moves).toEqual([saved + query])
  page.quiet()
  page.first.unmount()
  const data = { ...empty, ...options }
  for (let i = 0; i < 2; i++) {
    const view = await page.mount(page.moves[0])
    await page.take(options ?? {})(data)
    verify(data)
    view.unmount()
  }
  expect(page.moves).toHaveLength(1)
})

it.each([
  ['unsupported method', 'method=other'],
  ['empty method', 'method='],
  ['repeated method', 'method=pg_upgrade&method=logical'],
  ['empty comparison', 'target_database='],
  ['ambiguous comparison', 'target_database=next&target_database=shop'],
  ['invalid comparison', 'target_database=all'],
])('does not substitute a physical lookup after an %s', async (_, query) => {
  const page = await start(saved + '&' + query)
  page.quiet()
  expect(screen.getByText(/offline copy/i)).toBeVisible()
  expect(screen.queryByRole('button', { name: 'Check again' })).toBeNull()
  expect(page.moves).toEqual([])
})

it.each(['next', 'shop'])('blocks unavailable comparison %s after a cold load', async target => {
  const hash = saved + '&method=logical&target_database=' + target
  const page = await start(hash, [shop])
  page.quiet()
  expect(screen.getByText(/offline copy/i)).toBeVisible()
  expect(screen.getByRole('combobox', { name: peerLabel })).toHaveValue(target)
  choose(peerLabel, '')
  await page.take(logical)({ ...empty, ...logical })
  expect(screen.getByText(/No matching saved checklist/i)).toBeVisible()
  expect(page.moves).toEqual([])
})
