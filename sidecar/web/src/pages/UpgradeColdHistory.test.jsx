import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { resolveSelectedDB } from '../lib/selectedDatabase'
import { renderRoute } from '../routeRender'
import { canonicalRoute, findRoute, routeParam } from '../routes'
import { settleView } from '../test/settleView'
import { verified19 } from './upgradeEvidence.fixture'

// Keep the database links, snapshot, routing, upgrade page and HTTP hooks real.
// Unrelated database panels have their own requests and polling schedules.
vi.mock('../components/FleetHealthChart', () => ({ FleetHealthChart: () => null }))
vi.mock('../components/RecoverabilityPanel', () => ({ RecoverabilityPanel: () => null }))
vi.mock('./database/EvidencePacks', () => ({ EvidencePacks: () => null }))
vi.mock('./databases/DatabaseSummary', () => ({ DatabaseSummary: () => null }))
vi.mock('./settings/GovernedBy', () => ({ GovernedBy: () => null }))

const shop = { name: 'shop', id: 1, database_id: 1, registration_key: 'shop-1' }
const peer = { name: 'candidate', id: 2, database_id: 2, registration_key: 'candidate-1' }
const other = { name: 'warehouse', id: 3, database_id: 3, registration_key: 'warehouse-1' }
const fleet = [shop, peer, other]
const planner = '/advanced/upgrade'
const historyPath = planner + '/history'
const heading = 'Saved upgrade checklists'
const method = 'Upgrade method'
const comparison = 'Compare extensions with a database at that version'
const logical = { method: 'logical' }
const paired = { ...logical, target_database: peer.name }
const row = {
  id: '9007199254740993', stored_at: '2026-12-12T12:34:56.123456Z',
  source_major: 17, target_major: 18, hash: 'bc'.repeat(32),
}
const prior = { ...row, id: '9007199254740992', hash: 'ab'.repeat(32) }
const list = {
  requested_database: shop.name, database: 'storefront', current_major: 18, newest_major: 19,
  method: 'pg_upgrade', target_database: '', revisions: [row], more: false,
}
const second = { ...list, requested_database: other.name, database: 'stockroom' }
const open = 'Open revision ' + row.id

function detail(data, label) {
  const steps = [
    'resolve_blockers', 'extension_path', 'reindex_plan', 'slot_plan',
    'rehearsal', 'cutover', 'post_upgrade',
  ]
  const checklist = steps.map((step, i) => ({
    step, order: i + 1, owner: step === 'reindex_plan' ? 'pg_sage' : 'operator',
    title: 'Review ' + step, detail: label + ' instruction ' + (i + 1),
  }))
  return { ...data, checklist }
}

function live() {
  const known = { state: 'known', items: [] }
  return {
    requested_database: shop.name, database: 'storefront', method: 'pg_upgrade',
    source: { major: 18 }, target: { major: 19 }, newest_major: 19,
    blockers: known, extension_path: known, slot_plan: known, collation_reindex: known,
    checklist: [{
      order: 1, step: 'resolve_blockers', owner: 'operator',
      title: 'Live planning result', detail: 'Review the current checks.',
    }],
  }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const button = name => screen.getByRole('button', { name })
const click = name => fireEvent.click(button(name))
const choice = name => screen.getByRole('combobox', { name })
const pick = (name, value) => fireEvent.change(choice(name), { target: { value } })

function view({ hash = '#' + historyPath + '?database=shop', rows = fleet, error, loading } = {}) {
  const route = canonicalRoute(hash)
  const databases = rows.map(member => ({ ...member }))
  const databaseInventory = loading ? undefined : databases
  const database = resolveSelectedDB(routeParam(route, 'database'), databaseInventory)
  const fleetData = loading ? undefined : { databases }
  const ctx = {
    route, database, databases, databaseInventory, inventoryError: error,
    fleetData, fleetLoading: !!loading,
    fleetQuery: { data: fleetData, error, loading, stale: !!error },
    selectedDatabase: databases.find(member => member.name === database) ?? null,
  }
  return renderRoute(route.split('?')[0], ctx).node
}

// Queue every request, including aborted ones. Allow replies after cancellation.
async function visit(options) {
  const queue = []
  vi.stubGlobal('fetch', (url, init) => new Promise(resolve => {
    queue.push({ url, init, resolve })
  }))
  const { rerender } = render(view(options))
  await settleView()
  const quiet = () => expect(queue.map(call => call.url)).toEqual([])
  function take(path, params) {
    expect(queue.map(call => call.url)).toHaveLength(1)
    const { url, init, resolve } = queue.shift()
    const [actual, query, ...extra] = url.split('?')
    expect(actual).toBe(path)
    expect(extra).toHaveLength(0)
    expect([...new URLSearchParams(query)].sort()).toEqual(Object.entries(params).sort())
    expect(init.method ?? 'GET').toBe('GET')
    if (path.includes('/upgrade-brief')) {
      expect(init.cache).toBe('no-store')
      expect(init.signal.aborted).toBe(false)
    }
    return {
      signal: init.signal,
      async reply(body, status = 200) {
        const response = typeof body === 'string'
          ? new Response(body, { status }) : Response.json(body, { status })
        await act(async () => { resolve(response) })
        quiet()
      },
    }
  }
  function saved(params = {}, name = shop.name) {
    const path = '/api/v1/databases/' + name + '/upgrade-brief/history'
    return take(path, { method: 'pg_upgrade', view: 'handoff', ...params })
  }
  async function show(next) {
    rerender(view(next))
    await settleView()
  }
  return { take, saved, quiet, show, pending: () => queue.length }
}

function noLive() {
  expect(document.body).not.toHaveTextContent(/Live planning result|Nothing found that blocks it/)
  expect(document.body).not.toHaveTextContent(/found no blockers/i)
  expect(screen.queryByRole('heading', { name: 'What blocks it' })).toBeNull()
  expect(screen.queryByRole('button', { name: 'Check again' })).toBeNull()
}

function cleared() {
  noLive()
  expect(document.body).not.toHaveTextContent(/Saved revision \d|instruction \d|storefront/)
  expect(screen.queryByRole('button', { name: /^Open revision / })).toBeNull()
}

function historical(data) {
  noLive()
  expect(screen.getAllByRole('heading', { name: heading })[0]).toBeVisible()
  expect(screen.getByText(/Historical only/i)).toBeVisible()
  expect(screen.getByText(/cannot prove|does not prove/i)).toBeVisible()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.getByText(data.database)).toBeVisible()
  expect(document.body).toHaveTextContent('on PostgreSQL ' + data.current_major)
  expect(choice(method)).toHaveValue(data.method)
  expect(choice(comparison)).toHaveValue(data.target_database)
}

function opened(data) {
  historical(data)
  const name = 'Saved revision ' + data.revisions[0].id
  expect(screen.getByRole('heading', { name })).toBeVisible()
  expect(screen.getAllByRole('listitem')).toHaveLength(7)
  for (const item of data.checklist) expect(screen.getByText(item.detail)).toBeVisible()
}

function offline() {
  cleared()
  expect(screen.getAllByText(/offline (?:copy|checklist)/i)[0]).toBeVisible()
}

async function pendingDetail(page, choices = {}) {
  await page.saved(choices).reply({ ...list, ...choices })
  historical({ ...list, ...choices })
  click(open)
  return page.saved({ ...choices, revision: row.id })
}

async function pendingComparison() {
  const page = await visit()
  await page.saved().reply(list)
  pick(method, logical.method)
  await page.saved(logical).reply({ ...list, ...logical })
  pick(comparison, peer.name)
  const pending = await pendingDetail(page, paired)
  return { page, pending }
}

it('opens saved checklists from the database beside the live planner link', async () => {
  const page = await visit({ hash: '#/database?database=warehouse' })
  await page.take('/api/v1/snapshots/latest', { database: other.name }).reply({})
  const plan = screen.getByRole('link', { name: 'Plan an upgrade' })
  expect(plan).toBeVisible()
  expect(plan).toHaveAttribute('href', '#/advanced/upgrade?database=warehouse')
  const link = screen.getByRole('link', { name: heading })
  expect(link).toBeVisible()
  expect(link).toHaveAttribute('href', '#/advanced/upgrade/history?database=warehouse')
  await page.show({ hash: link.getAttribute('href') })
  await page.saved({}, other.name).reply(second)
  historical(second)
  expect(button(open)).toBeEnabled()
})

it('keeps an unknown path inert and recognizes the exact saved path outside the menu', async () => {
  const page = await visit({ hash: '#/advanced/upgrade/history-old?database=shop' })
  expect(screen.getByRole('heading', { name: 'Page not found' })).toBeVisible()
  page.quiet()
  const hash = '#/advanced/upgrade/history?database=shop'
  expect(findRoute(hash)?.path).toBe(historyPath)
  expect(findRoute(hash).navGroup).toBeFalsy()
  await page.show({ hash })
  await page.saved().reply(list)
  historical(list)
})

it.each([14, 15, 16, 17, 18, 19])('opens only saved evidence on PostgreSQL %i', async major => {
  const page = await visit()
  // PostgreSQL 14 has no supported predecessor. The two ids round to one Number.
  const revisions = major === 14 ? [] : [row, prior].map(item => ({
    ...item, source_major: major - 1, target_major: major,
  }))
  const data = { ...list, current_major: major, revisions }
  await page.saved().reply(data)
  historical(data)
  if (major === 14) {
    expect(screen.getByText(/No matching saved checklist/i)).toBeVisible()
    expect(screen.queryByRole('button', { name: /^Open revision / })).toBeNull()
    return
  }
  expect(button('Open revision ' + prior.id)).toBeEnabled()
  click(open)
  const copy = detail({ ...data, revisions: [revisions[0]] }, 'Saved')
  await page.saved({ revision: row.id }).reply(copy)
  opened(copy)
  click('Refresh list')
  cleared()
  await page.saved().reply(data)
  historical(data)
  expect(button(open)).toBeEnabled()
})

it.each([
  ['a plain 404', '404 page not found\n', 404, /404/],
  ['an unsupported view', { error: 'Unknown view' }, 400, /Unknown view/],
  ['a failed read', { error: 'History unavailable' }, 503, /History unavailable/],
  ['a live payload', live(), 200, /history/i],
])('offers an offline alternative after %s and retries history', async (_, body, status, text) => {
  const page = await visit()
  await page.saved().reply(body, status)
  offline()
  expect(screen.getByRole('alert')).toHaveTextContent(text)
  expect(document.body).not.toHaveTextContent(/No matching saved checklist/i)
  click('Refresh list')
  await page.saved().reply(list)
  historical(list)
  expect(button(open)).toBeEnabled()
})

it('distinguishes a removed revision from an empty refreshed history', async () => {
  const page = await visit()
  const missing = await pendingDetail(page)
  await missing.reply({ error: 'Revision not found' }, 404)
  offline()
  expect(screen.getByRole('alert')).toHaveTextContent('Revision not found')
  click('Refresh list')
  await page.saved().reply({ ...list, revisions: [] })
  historical(list)
  expect(screen.getByText(/No matching saved checklist/i)).toBeVisible()
})

it('ignores late replies across logical and blue/green history choices', async () => {
  const page = await visit()
  const old = await pendingDetail(page)
  pick(method, 'logical')
  const late = page.saved(logical)
  pick(method, 'blue_green')
  expect(old.signal.aborted).toBe(true)
  expect(late.signal.aborted).toBe(true)
  const blue = { method: 'blue_green' }
  const fresh = await pendingDetail(page, blue)
  const copy = detail({ ...list, ...blue }, 'Blue')
  await fresh.reply(copy)
  await old.reply(detail(list, 'Previous'))
  opened(copy)
  await late.reply({ error: 'Late failure' }, 503)
  opened(copy)
  expect(document.body).not.toHaveTextContent(/Previous instruction|Late failure/)
})

it('waits for inventory and recovers the saved list after an initial failure', async () => {
  const page = await visit({ loading: true, rows: [] })
  cleared()
  page.quiet()
  await page.show({ error: 'Fleet refresh failed' })
  cleared()
  page.quiet()
  await page.show()
  await page.saved().reply(list)
  historical(list)
  expect(button(open)).toBeEnabled()
})

it.each([
  ['a failed poll', fleet],
  ['a new source registration', [{ ...shop, registration_key: 'shop-2' }, peer, other]],
  ['a new peer registration', [shop, { ...peer, registration_key: 'candidate-2' }, other]],
])('ignores the previous paired detail after %s', async (reason, rows) => {
  const { page, pending } = await pendingComparison()
  if (reason === 'a failed poll') {
    await page.show({ error: 'Fleet refresh failed' })
    cleared()
    page.quiet()
  }
  await page.show({ rows })
  cleared()
  expect(pending.signal.aborted).toBe(true)
  const latest = await pendingDetail(page, paired)
  const copy = detail({ ...list, ...paired }, 'Current')
  await latest.reply(copy)
  opened(copy)
  await pending.reply(detail({ ...list, ...paired }, 'Obsolete'))
  opened(copy)
  expect(document.body).not.toHaveTextContent('Obsolete instruction')
})

it('waits for a deliberate unpaired choice after losing the comparison', async () => {
  const { page, pending } = await pendingComparison()
  await page.show({ rows: [shop, other] })
  expect(pending.signal.aborted).toBe(true)
  offline()
  expect(choice(method)).toHaveValue('logical')
  expect(choice(comparison)).toHaveValue(peer.name)
  expect(screen.getByRole('option', { name: 'No comparison' })).toBeEnabled()
  page.quiet()
  await pending.reply(detail({ ...list, ...paired }, 'Obsolete'))
  offline()
  pick(comparison, '')
  await page.saved(logical).reply({ ...list, ...logical })
  historical({ ...list, ...logical })
  expect(document.body).toHaveTextContent('Method logical · No comparison')
})

it('reloads the same comparison when the missing peer returns', async () => {
  const { page, pending } = await pendingComparison()
  const copy = detail({ ...list, ...paired }, 'Paired')
  await pending.reply(copy)
  opened(copy)
  await page.show({ rows: [shop] })
  offline()
  page.quiet()
  await page.show()
  cleared()
  await page.saved(paired).reply({ ...list, ...paired })
  historical({ ...list, ...paired })
  expect(button(open)).toBeEnabled()
})

it('explains the offline option when the comparison becomes the source', async () => {
  const { page, pending } = await pendingComparison()
  await page.show({ hash: '#/advanced/upgrade/history?database=candidate' })
  expect(pending.signal.aborted).toBe(true)
  offline()
  page.quiet()
  await pending.reply(detail({ ...list, ...paired }, 'Obsolete'))
  offline()
})

it('keeps a deliberate source switch in history and discards the old detail', async () => {
  const page = await visit()
  const old = await pendingDetail(page)
  await page.show({ hash: '#/advanced/upgrade/history?database=warehouse' })
  expect(old.signal.aborted).toBe(true)
  cleared()
  if (!page.pending()) click('Open saved checklist')
  await page.saved({}, other.name).reply(second)
  historical(second)
  await old.reply(detail(list, 'Obsolete'))
  historical(second)
  expect(button(open)).toBeEnabled()
  expect(document.body).not.toHaveTextContent(/storefront|Obsolete instruction/)
})

it('separates in-flight replies across deliberate planner and history navigation', async () => {
  const hash = '#/advanced/upgrade?database=shop'
  const page = await visit({ hash })
  const path = '/api/v1/databases/shop/upgrade-brief'
  const old = page.take(path, { method: 'pg_upgrade' })
  await page.show()
  expect(old.signal.aborted).toBe(true)
  await page.saved().reply(list)
  await old.reply(live())
  historical(list)
  click(open)
  const pending = page.saved({ revision: row.id })
  await page.show({ hash })
  expect(pending.signal.aborted).toBe(true)
  await page.take(path, { method: 'pg_upgrade' }).reply({ ...verified19, ...live() })
  expect(screen.getByText('Live planning result')).toBeVisible()
  await pending.reply(detail(list, 'Obsolete'))
  const blockers = screen.getByRole('heading', { name: 'What blocks it' }).parentElement
  expect(blockers).toBeVisible()
  expect(blockers).toHaveTextContent('The checks for shop found no blockers.')
  expect(screen.getByRole('listitem')).toHaveTextContent('Live planning result')
  expect(button('Open saved checklist')).toBeEnabled()
  expect(document.body).not.toHaveTextContent(/Historical only|Obsolete instruction/)
})
