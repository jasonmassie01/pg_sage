import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { resolveSelectedDB } from '../lib/selectedDatabase'
import { renderRoute } from '../routeRender'
import { canonicalRoute, routeParam } from '../routes'
import { settleView } from '../test/settleView'

const originalURL = window.location.href
const bare = '#/advanced/upgrade/history'
const named = name => bare + '?database=' + encodeURIComponent(name)
const shop = { name: 'shop', id: 1, database_id: 1, registration_key: 'shop-1' }
const other = { name: 'West_2.db-7', id: 2, database_id: 2, registration_key: 'west-1' }
const duplicate = { name: shop.name, id: 3, database_id: 3, registration_key: 'shop-2' }
const fleet = [shop, other]
const row = {
  id: '9007199254740993', stored_at: '2026-12-12T12:34:56.123456Z',
  source_major: 17, target_major: 18, hash: 'bc'.repeat(32),
}
const list = {
  requested_database: shop.name, database: 'storefront', current_major: 18, newest_major: 19,
  method: 'pg_upgrade', target_database: '', revisions: [row], more: false,
}
const empty = { ...list, revisions: [] }
const west = {
  ...list, requested_database: other.name, database: 'depot',
  revisions: [{ ...row, id: '9007199254740992', hash: 'ab'.repeat(32) }],
}
const steps = [
  'resolve_blockers', 'extension_path', 'reindex_plan', 'slot_plan',
  'rehearsal', 'cutover', 'post_upgrade',
]
const detail = {
  ...list,
  checklist: steps.map((step, i) => ({
    step, order: i + 1, owner: step === 'reindex_plan' ? 'pg_sage' : 'operator',
    title: 'Review ' + step, detail: 'Previous instruction ' + (i + 1),
  })),
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', originalURL)
})

// Model the shell's selection independently from the saved page's decision to read.
// A stale poll retains rows. A header pick sets the selection and removes the query.
function view({ hash = named(shop.name), rows = fleet, selected = 'all', error } = {}) {
  window.history.replaceState(null, '', hash)
  const route = canonicalRoute(window.location.hash)
  const databases = rows.map(member => ({ ...member }))
  const linked = routeParam(route, 'database')
  const known = databases.some(member => member.name === linked)
  const database = resolveSelectedDB(known ? linked : linked ? 'all' : selected, databases)
  const fleetData = { databases }
  const ctx = {
    route, database, databases, databaseInventory: databases, inventoryError: error,
    fleetData, fleetLoading: false,
    fleetQuery: { data: fleetData, error, loading: false, stale: !!error },
    selectedDatabase: databases.find(member => member.name === database) ?? null,
  }
  return renderRoute(route.split('?')[0], ctx).node
}

function noLive() {
  expect(screen.queryByRole('button', { name: 'Check again' })).toBeNull()
  expect(screen.queryByRole('heading', { name: 'What blocks it' })).toBeNull()
}

// Keep even aborted requests. Consume exactly one expected history GET at a time.
// A late reply still reaches the client so the test can detect obsolete detail.
async function visit(options) {
  const queue = []
  vi.stubGlobal('fetch', (url, init) => new Promise(resolve => {
    queue.push({ url, init, resolve })
  }))
  const { rerender } = render(view(options))
  await settleView()
  function quiet() {
    expect(queue.map(call => call.url)).toEqual([])
    noLive()
  }
  function saved(member = shop, revision) {
    noLive()
    expect(queue.map(call => call.url)).toHaveLength(1)
    const { url, init, resolve } = queue.shift()
    const [path, query, ...extra] = url.split('?')
    const base = '/api/v1/databases/' + encodeURIComponent(member.name)
    expect(path).toBe(base + '/upgrade-brief/history')
    expect(extra).toHaveLength(0)
    const params = { method: 'pg_upgrade', view: 'handoff' }
    if (revision) params.revision = revision
    expect([...new URLSearchParams(query)].sort()).toEqual(Object.entries(params).sort())
    expect(init.method ?? 'GET').toBe('GET')
    expect(init.cache).toBe('no-store')
    expect(init.signal.aborted).toBe(false)
    return {
      signal: init.signal,
      async reply(body, status = 200) {
        await act(async () => { resolve(Response.json(body, { status })) })
        quiet()
      },
    }
  }
  async function show(next) {
    rerender(view(next))
    await settleView()
  }
  return { quiet, saved, show }
}

const button = name => screen.getByRole('button', { name })
const refresh = () => fireEvent.click(button('Refresh list'))

function listed(data) {
  noLive()
  expect(screen.getByText(/Historical only/i)).toBeVisible()
  expect(screen.getByText(data.database)).toBeVisible()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.queryByRole('heading', { name: /^Saved revision / })).toBeNull()
  if (data.revisions.length) {
    expect(button('Open revision ' + data.revisions[0].id)).toBeEnabled()
    expect(screen.queryByText(/No matching saved checklist/i)).toBeNull()
  } else {
    expect(screen.getByText(/No matching saved checklist/i)).toBeVisible()
    expect(screen.queryByRole('button', { name: /^Open revision / })).toBeNull()
  }
}

function cleared(page) {
  page.quiet()
  expect(document.body).not.toHaveTextContent(/storefront|depot/)
  expect(document.body).not.toHaveTextContent(/Previous instruction|Saved revision/)
  expect(screen.queryByRole('button', { name: /^Open revision / })).toBeNull()
}

function replacement(member) {
  const name = 'Open saved checklists for ' + member.name
  const link = screen.getByRole('link', { name })
  expect(link).toBeVisible()
  expect(link).toHaveAttribute('href', named(member.name))
  return link
}

// Let the anchor change the real jsdom hash, then pass that hash through renderRoute.
async function follow(page, member, rows, data) {
  const link = replacement(member)
  page.quiet()
  fireEvent.click(link)
  await waitFor(() => expect(window.location.hash).toBe(named(member.name)))
  await page.show({ hash: window.location.hash, rows, selected: member.name })
  await page.saved(member).reply(data)
  listed(data)
}

async function pendingDetail(page) {
  await page.saved().reply(list)
  listed(list)
  fireEvent.click(button('Open revision ' + row.id))
  return page.saved(shop, row.id)
}

async function openDetail(request) {
  await request.reply(detail)
  expect(screen.getByRole('heading', { name: 'Saved revision ' + row.id })).toBeVisible()
  for (const step of detail.checklist) expect(screen.getByText(step.detail)).toBeVisible()
}

it.each([
  ['absent', ''],
  ['valueless', '?database'],
  ['empty', '?database='],
  ['whitespace', '?database=%20%20'],
])('requires a named choice for %s input', async (_, query) => {
  const page = await visit({ hash: bare + query, rows: [other] })
  cleared(page)
  await follow(page, other, [other], west)
})

it.each([
  ['identical', '?database=shop&database=shop'],
  ['conflicting', '?database=shop&database=West_2.db-7'],
  ['empty first', '?database=&database=shop'],
  ['empty last', '?database=shop&database='],
  ['encoded key', '?database=shop&%64atabase=shop'],
])('refuses repeated database parameters even when %s', async (_, query) => {
  const page = await visit({ hash: bare + query, selected: other.name })
  cleared(page)
  await page.show({ hash: named(shop.name) })
  await page.saved().reply(list)
  listed(list)
})

it('refuses two matching inventory rows until the name is unique again', async () => {
  const page = await visit({ rows: [shop, duplicate, other] })
  cleared(page)
  await page.show({ rows: [other, duplicate, shop] })
  cleared(page)
  await page.show()
  await page.saved().reply(list)
  listed(list)
})

it('offers the sole survivor when a saved link opens with its source gone', async () => {
  const page = await visit({ rows: [other] })
  cleared(page)
  await follow(page, other, [other], west)
  await page.show({ hash: named(other.name), rows: [shop] })
  cleared(page)
  replacement(shop)
})

it('returns to the requested name after an empty fleet and a temporary substitute', async () => {
  const page = await visit()
  await openDetail(await pendingDetail(page))
  await page.show({ rows: [] })
  cleared(page)
  await page.show({ rows: [other] })
  cleared(page)
  replacement(other)
  await page.show({ rows: [other, shop] })
  await page.saved().reply(empty)
  listed(empty)
  expect(document.body).not.toHaveTextContent('Previous instruction')
})

it.each(['open', 'pending'])('drops %s detail before offering the survivor', async state => {
  const page = await visit()
  const request = await pendingDetail(page)
  if (state === 'open') await openDetail(request)
  await page.show({ rows: [other] })
  cleared(page)
  if (state === 'pending') expect(request.signal.aborted).toBe(true)
  replacement(other)
  await page.show({ rows: [other] })
  cleared(page)
  await follow(page, other, [other], west)
  if (state === 'pending') {
    await request.reply(detail)
    listed(west)
  }
  expect(document.body).not.toHaveTextContent(/Previous instruction|storefront/)
  expect(document.body).not.toHaveTextContent(row.id)
})

it('waits for the named link after a header pick removes the query', async () => {
  const page = await visit()
  await openDetail(await pendingDetail(page))
  await page.show({ hash: bare, selected: other.name })
  cleared(page)
  await follow(page, other, fleet, west)
  expect(document.body).not.toHaveTextContent(/Previous instruction|storefront/)
  await page.show({ hash: named(other.name), rows: [shop] })
  cleared(page)
  replacement(shop)
})

it('updates the unclicked header choice without reading either database', async () => {
  const page = await visit({ hash: bare, selected: other.name })
  cleared(page)
  replacement(other)
  await page.show({ hash: bare, selected: other.name, rows: [shop] })
  cleared(page)
  const old = 'Open saved checklists for ' + other.name
  expect(screen.queryByRole('link', { name: old })).toBeNull()
  await follow(page, shop, [shop], list)
})

it('waits out a failed poll and retries a failed refresh for the recovered name', async () => {
  const hash = bare + '?database=%73hop'
  const page = await visit({ hash })
  const request = await pendingDetail(page)
  await page.show({ hash, error: 'Fleet refresh failed' })
  cleared(page)
  expect(request.signal.aborted).toBe(true)
  await request.reply(detail)
  cleared(page)
  await page.show({ hash, rows: [other, shop] })
  await page.saved().reply(list)
  listed(list)
  refresh()
  await page.saved().reply({ error: 'History temporarily unavailable' }, 503)
  expect(screen.getByRole('alert')).toHaveTextContent('History temporarily unavailable')
  expect(screen.queryByRole('button', { name: /^Open revision / })).toBeNull()
  refresh()
  await page.saved().reply(empty)
  listed(empty)
})

it.each([
  ['populated', list, empty],
  ['empty', empty, list],
])('refreshes a successful %s list on request', async (_, before, after) => {
  const page = await visit()
  await page.saved().reply(before)
  listed(before)
  await page.show({ rows: [other, shop] })
  page.quiet()
  expect(button('Refresh list')).toBeEnabled()
  refresh()
  await page.saved().reply(after)
  listed(after)
  expect(button('Refresh list')).toBeEnabled()
})
