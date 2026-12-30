import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { resolveSelectedDB } from '../lib/selectedDatabase'
import { renderRoute } from '../routeRender'
import { settleView } from '../test/settleView'
import { verified19 } from './upgradeEvidence.fixture'

const shop = { name: 'shop', id: 1, database_id: 1, registration_key: 'shop-1' }
const peer = { name: 'candidate', id: 2, database_id: 2, registration_key: 'candidate-1' }
const spare = { name: 'warehouse', id: 3, database_id: 3, registration_key: 'warehouse-1' }
const fleet = [shop, peer, spare]
const replaced = { ...shop, registration_key: 'shop-2' }
const upgraded = { ...peer, registration_key: 'candidate-2' }
const method = 'Upgrade method'
const compare = 'Compare extensions with a database at that version'
const open = 'Open saved checklist'
const again = 'Check again'
const verdict = /Nothing found that blocks it|found no blockers\./i
const defaultPlan = { method: 'pg_upgrade' }
const logical = { method: 'logical' }
const paired = { ...logical, target_database: peer.name }
const saved = { view: 'handoff' }
const row = {
  id: '9007199254740993', stored_at: '2026-12-21T14:00:00.229Z',
  source_major: 17, target_major: 18, hash: 'ab'.repeat(32),
}
const next = { ...row, id: '9007199254740994', hash: 'cd'.repeat(32) }
const original = {
  requested_database: shop.name, database: 'storefront', current_major: 18, newest_major: 19,
  ...paired, revisions: [row], more: false,
}
const renewed = { ...original, revisions: [next] }
const phases = ['a pending list', 'an open list', 'a pending detail', 'an open detail']

function detail(list, label) {
  const steps = [
    'resolve_blockers', 'extension_path', 'reindex_plan', 'slot_plan',
    'rehearsal', 'cutover', 'post_upgrade',
  ]
  const checklist = steps.map((step, i) => ({
    step, order: i + 1, owner: step === 'reindex_plan' ? 'pg_sage' : 'operator',
    title: 'Review ' + step, detail: label + ' instruction ' + (i + 1),
  }))
  return { ...list, checklist }
}

function live(choices, alias = shop.name, label = 'First live check') {
  const known = { state: 'known', items: [] }
  return {
    requested_database: alias, database: alias === shop.name ? 'storefront' : 'stockroom',
    ...(choices.method === 'pg_upgrade' ? verified19 : { settings: verified19.settings }),
    ...choices, source: { major: 18 }, target: { major: 19 }, newest_major: 19,
    blockers: known, extension_path: known, slot_plan: known, collation_reindex: known,
    checklist: [{
      order: 1, step: 'resolve_blockers', title: label, detail: 'no blockers found',
      owner: 'operator',
    }],
  }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const button = name => screen.getByRole('button', { name })
const click = name => fireEvent.click(button(name))
const select = name => screen.getByRole('combobox', { name })
const pick = (name, value) => fireEvent.change(select(name), { target: { value } })
const revision = item => 'Open revision ' + item.id

// App retains the last inventory on a failed refresh. Pass the error and the rows together.
function route(rows, selected = shop.name, inventoryError = null) {
  const databases = rows.map(db => ({ ...db }))
  const database = resolveSelectedDB(selected, databases)
  const fleetData = { databases }
  const ctx = {
    route: '/advanced/upgrade', user: { role: 'operator' }, database, databases,
    databaseInventory: databases, inventoryError, fleetData, fleetLoading: false,
    fleetQuery: { data: fleetData, error: inventoryError, stale: !!inventoryError },
    selectedDatabase: databases.find(db => db.name === database) ?? null,
  }
  return renderRoute('/advanced/upgrade', ctx).node
}

// Let a cancelled read still resolve so a late reply can challenge the visible result.
async function planner(rows = fleet) {
  const queue = []
  vi.stubGlobal('fetch', (url, init) => new Promise(resolve => {
    queue.push({ url, init, resolve })
  }))
  const { rerender } = render(route(rows))
  await settleView()
  function take(params, alias = shop.name) {
    expect(queue.map(call => call.url)).toHaveLength(1)
    const { url, init, resolve } = queue.shift()
    const [path, query, ...extra] = url.split('?')
    const base = '/api/v1/databases/' + alias + '/upgrade-brief'
    expect(path).toBe(params.view ? base + '/history' : base)
    expect(extra).toHaveLength(0)
    expect([...new URLSearchParams(query)].sort()).toEqual(Object.entries(params).sort())
    expect(init.method ?? 'GET').toBe('GET')
    expect(init.cache).toBe('no-store')
    expect(init.signal.aborted).toBe(false)
    return {
      signal: init.signal,
      async reply(body) {
        await act(async () => { resolve(Response.json(body)) })
      },
    }
  }
  return {
    take,
    refresh: (...args) => rerender(route(...args)),
    quiet: () => expect(queue.map(call => call.url)).toEqual([]),
    pending: () => queue.length,
  }
}

function noLive() {
  expect(document.body).not.toHaveTextContent(verdict)
  expect(document.body).not.toHaveTextContent(/First live check|no blockers found|runs Postgres/i)
  for (const name of ['What blocks it', 'What needs care', 'Steps']) {
    expect(screen.queryByRole('heading', { name })).toBeNull()
  }
}

function noInstructions() {
  noLive()
  expect(document.body).not.toHaveTextContent(/Saved revision \d|instruction \d/i)
  expect(document.querySelector('ol')).toBeNull()
}

function cleared() {
  noInstructions()
  expect(document.body).not.toHaveTextContent('storefront')
  expect(document.body).not.toHaveTextContent(row.id)
  expect(screen.queryByRole('button', { name: /^Open revision / })).toBeNull()
}

function current(page, choices = defaultPlan, alias = shop.name, label = 'First live check') {
  expect(document.body).toHaveTextContent(alias + ' runs Postgres 18')
  const text = choices.method === 'pg_upgrade'
    ? `The checks for ${alias} found no blockers.` : 'Nothing found that blocks it.'
  expect(screen.getByText(text)).toBeVisible()
  expect(screen.getByText(label)).toBeVisible()
  expect(document.body).not.toHaveTextContent(row.id)
  expect(document.body).not.toHaveTextContent(/Historical only|instruction \d|Saved revision \d/i)
  expect(screen.queryByRole('alert')).toBeNull()
  page.quiet()
}

function historical(page, data) {
  noLive()
  expect(screen.getByText(/Historical only/i)).toBeVisible()
  expect(document.body).toHaveTextContent(data.database)
  expect(select(method)).toHaveValue(data.method)
  if (data.target_database) expect(select(compare)).toHaveValue(data.target_database)
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.queryByRole('status')).toBeNull()
  expect(screen.queryByRole('button', { name: /^(run|start|approve|execute|apply)\b/i })).toBeNull()
  page.quiet()
}

function listed(page, data) {
  historical(page, data)
  noInstructions()
  expect(screen.getAllByRole('button', { name: /^Open revision / })).toHaveLength(1)
  expect(button(revision(data.revisions[0]))).toBeEnabled()
}

function opened(page, data) {
  historical(page, data)
  const name = 'Saved revision ' + data.revisions[0].id
  expect(screen.getByRole('heading', { name })).toBeVisible()
  expect(screen.getAllByRole('listitem')).toHaveLength(7)
  for (const step of data.checklist) expect(screen.getByText(step.detail)).toBeVisible()
}

async function start(rows) {
  const page = await planner(rows)
  await page.take(defaultPlan).reply(live(defaultPlan))
  current(page)
  return page
}

async function compareLive() {
  const page = await start()
  pick(method, logical.method)
  cleared()
  await page.take(logical).reply(live(logical))
  current(page, logical)
  pick(compare, peer.name)
  cleared()
  await page.take(paired).reply(live(paired))
  current(page, paired)
  return page
}

async function historyAt(phase) {
  const page = await compareLive()
  click(open)
  cleared()
  const list = page.take({ ...saved, ...paired })
  if (phase === 'a pending list') return { page, pending: list, body: original }
  await list.reply(original)
  listed(page, original)
  if (phase === 'an open list') return { page }
  click(revision(row))
  noInstructions()
  const read = page.take({ ...saved, ...paired, revision: row.id })
  const body = detail(original, 'Previous')
  if (phase === 'a pending detail') return { page, pending: read, body }
  await read.reply(body)
  opened(page, body)
  return { page }
}

function lostInventory(page, rows = fleet) {
  page.refresh(rows, shop.name, 'Fleet refresh failed')
  cleared()
  page.quiet()
}

async function recovered({ page, pending, body }, rows) {
  page.refresh(rows)
  cleared()
  if (pending) expect(pending.signal.aborted).toBe(true)
  const list = page.take({ ...saved, ...paired })
  await list.reply(renewed)
  listed(page, renewed)
  expect(document.body).not.toHaveTextContent(row.id)
  if (pending) {
    await pending.reply(body)
    listed(page, renewed)
    expect(document.body).not.toHaveTextContent(row.id)
  }
  click(revision(next))
  noInstructions()
  const read = page.take({ ...saved, ...paired, revision: next.id })
  const copy = detail(renewed, 'Updated')
  await read.reply(copy)
  opened(page, copy)
  expect(document.body).not.toHaveTextContent(/Previous instruction/i)
}

it('checks the chosen live comparison again only after leaving history', async () => {
  const { page } = await historyAt('an open detail')
  click(again)
  cleared()
  await page.take(paired).reply(live(paired))
  current(page, paired)
  expect(select(method)).toHaveValue(logical.method)
  expect(select(compare)).toHaveValue(peer.name)
})

it('starts normally when the first inventory contains only the chosen database', async () => {
  await start([shop])
})

it('keeps an unchanged list and detail through unrelated fleet updates', async () => {
  const { page } = await historyAt('an open list')
  page.refresh([peer, shop, { ...spare, registration_key: 'warehouse-2' }])
  listed(page, original)
  click(revision(row))
  const read = page.take({ ...saved, ...paired, revision: row.id })
  page.refresh([shop, peer])
  page.quiet()
  expect(read.signal.aborted).toBe(false)
  const copy = detail(original, 'Previous')
  await read.reply(copy)
  page.refresh(fleet)
  opened(page, copy)
})

it('starts a default check for a deliberate switch between visible databases', async () => {
  const { page, pending, body } = await historyAt('a pending detail')
  page.refresh(fleet, spare.name)
  cleared()
  expect(pending.signal.aborted).toBe(true)
  await page.take(defaultPlan, spare.name).reply(live(defaultPlan, spare.name))
  current(page, defaultPlan, spare.name)
  await pending.reply(body)
  current(page, defaultPlan, spare.name)
  expect(select(method)).toHaveValue(defaultPlan.method)
  expect(select(compare)).toHaveValue('')
})

it.each(phases)('restores saved choices after a failed fleet poll during %s', async phase => {
  const state = await historyAt(phase)
  lostInventory(state.page)
  if (state.pending) expect(state.pending.signal.aborted).toBe(true)
  await recovered(state, fleet)
})

it.each(phases)('refreshes history when the source registration changes during %s', async phase => {
  const state = await historyAt(phase)
  await recovered(state, [replaced, peer, spare])
})

it.each(phases)('refreshes history when the peer registration changes during %s', async phase => {
  const state = await historyAt(phase)
  await recovered(state, [shop, upgraded, spare])
})

it('restores saved choices after a poll temporarily omits the source', async () => {
  const state = await historyAt('an open detail')
  state.page.refresh([peer, spare])
  cleared()
  state.page.quiet()
  await recovered(state, fleet)
})

it('discards a late detail during an empty inventory and reloads on return', async () => {
  const { page, pending, body } = await historyAt('a pending detail')
  page.refresh([])
  cleared()
  page.quiet()
  expect(pending.signal.aborted).toBe(true)
  await pending.reply(body)
  cleared()
  page.quiet()
  await recovered({ page }, [replaced, peer])
})

it('ignores an old detail after reopening the same revision on a new registration', async () => {
  const { page, pending, body } = await historyAt('a pending detail')
  page.refresh([replaced, peer, spare])
  cleared()
  expect(pending.signal.aborted).toBe(true)
  const fresh = { ...original, revisions: [{ ...next, id: row.id }] }
  await page.take({ ...saved, ...paired }).reply(fresh)
  listed(page, fresh)
  click(revision(row))
  const copy = detail(fresh, 'Updated')
  await page.take({ ...saved, ...paired, revision: row.id }).reply(copy)
  opened(page, copy)
  await pending.reply(body)
  opened(page, copy)
  expect(document.body).not.toHaveTextContent(/Previous instruction/i)
})

function missingPeer(page) {
  cleared()
  page.quiet()
  const unavailable = /unavailable|no longer|missing|not available|not registered|isn.t available/i
  const labels = screen.getAllByText(unavailable)
  expect(labels.find(node => node.textContent.includes(peer.name))).toBeVisible()
  expect(select(compare)).toBeEnabled()
  expect(select(compare)).not.toHaveValue('')
  expect(select(compare)).not.toHaveValue(spare.name)
  expect(select(method)).toHaveValue(logical.method)
  expect(screen.getByRole('option', { name: 'No comparison' })).toBeEnabled()
}

it.each(phases)('waits for a deliberate unpaired lookup after losing the peer during %s',
  async phase => {
    const { page, pending, body } = await historyAt(phase)
    page.refresh([shop, spare])
    missingPeer(page)
    if (pending) {
      expect(pending.signal.aborted).toBe(true)
      await pending.reply(body)
      missingPeer(page)
    }
    pick(compare, '')
    cleared()
    const unpaired = { ...renewed, target_database: '' }
    await page.take({ ...saved, ...logical }).reply(unpaired)
    listed(page, unpaired)
    expect(select(compare)).toHaveValue('')
    expect(document.body).toHaveTextContent('Method logical · No comparison')
    page.refresh(fleet)
    listed(page, unpaired)
    expect(select(compare)).toHaveValue('')
  })

it('restores the paired list when the missing comparison returns', async () => {
  const state = await historyAt('an open detail')
  state.page.refresh([shop])
  missingPeer(state.page)
  await recovered(state, [shop, upgraded])
})

async function singleChoice(page, preferLive) {
  const choices = { ...defaultPlan, target_database: '' }
  const otherList = {
    ...renewed, ...choices, requested_database: spare.name, database: 'stockroom',
  }
  const hasCheck = screen.queryByRole('button', { name: again })
  const hasOpen = screen.queryByRole('button', { name: open })
  if (hasOpen && !(hasCheck && preferLive)) {
    expect(hasOpen).toBeVisible()
    click(open)
    cleared()
    await page.take({ ...saved, ...defaultPlan }, spare.name).reply(otherList)
    listed(page, otherList)
  } else {
    expect(hasCheck).toBeVisible()
    click(again)
    cleared()
    const fresh = live(defaultPlan, spare.name, 'Warehouse live check')
    await page.take(defaultPlan, spare.name).reply(fresh)
    current(page, defaultPlan, spare.name, 'Warehouse live check')
  }
  expect(document.body).not.toHaveTextContent('storefront')
  expect(document.body).not.toHaveTextContent(row.id)
}

it.each(['directly', 'after a failed poll'])(
  'waits for the operator when the only remaining database changes %s', async when => {
    const rows = [shop, spare]
    const page = await start(rows)
    const old = { ...original, ...defaultPlan, target_database: '' }
    const lookup = { ...saved, ...defaultPlan }
    click(open)
    await page.take(lookup).reply(old)
    listed(page, old)
    click(revision(row))
    const copy = detail(old, 'Previous')
    await page.take({ ...lookup, revision: row.id }).reply(copy)
    opened(page, copy)
    if (when === 'after a failed poll') lostInventory(page, rows)
    page.refresh([spare])
    cleared()
    page.quiet()
    expect(screen.getByRole('heading', { name: /warehouse/i })).toBeVisible()
    page.refresh([spare])
    cleared()
    page.quiet()
    await singleChoice(page, when === 'after a failed poll')
  })

it('drops an unanswered live check after replacement of the source', async () => {
  const page = await start()
  pick(method, logical.method)
  const pending = page.take(logical)
  page.refresh([replaced, peer, spare])
  cleared()
  expect(pending.signal.aborted).toBe(true)
  const fresh = page.pending() ? page.take(logical) : null
  await pending.reply(live(logical))
  cleared()
  if (fresh) {
    await fresh.reply(live(logical, shop.name, 'Updated live check'))
    current(page, logical, shop.name, 'Updated live check')
  }
  page.quiet()
})

it.each([
  ['source', [replaced, peer, spare]],
  ['comparison', [shop, upgraded, spare]],
])('clears the live result when the %s registration changes', async (_name, rows) => {
  const page = await compareLive()
  page.refresh(rows)
  cleared()
  // A live view can wait or repeat the same live check. The old verdict must be gone.
  if (page.pending()) {
    const read = page.take(paired)
    const blocker = { check: 'U4', title: 'Data checksums', reason: 'Source checksums are off' }
    const blockers = { state: 'known', items: [blocker] }
    await read.reply({ ...live(paired), settings: undefined, blockers, checklist: [] })
    expect(screen.getByText(blocker.reason)).toBeVisible()
    expect(document.body).not.toHaveTextContent(verdict)
    expect(document.body).not.toHaveTextContent('First live check')
  }
  page.quiet()
})

it.each(['untouched', 'reading', 'recovered'])(
  'waits when the original database returns after a singleton was %s', async state => {
    const { page } = await historyAt('an open detail')
    page.refresh([spare])
    cleared()
    page.quiet()
    if (state !== 'untouched') {
      await singleChoice(page, false)
      click(revision(next))
      const data = {
        ...renewed, ...defaultPlan, requested_database: spare.name, database: 'stockroom',
        target_database: '',
      }
      const copy = detail(data, 'Warehouse')
      await page.take({ ...saved, ...defaultPlan, revision: next.id }, spare.name).reply(copy)
      opened(page, copy)
    }
    if (state === 'recovered') lostInventory(page, [spare])
    page.refresh([state === 'untouched' ? shop : replaced, peer, spare])
    cleared()
    page.quiet()
    expect(screen.getByRole('heading', { name: /shop/i })).toBeVisible()
    expect(document.body).not.toHaveTextContent('stockroom')
    click(open)
    await page.take({ ...saved, ...defaultPlan }).reply({
      ...renewed, ...defaultPlan, target_database: '',
    })
    listed(page, { ...renewed, ...defaultPlan, target_database: '' })
  })
