import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

const method = 'Upgrade method'
const peer = 'Compare extensions with a database at that version'
const open = 'Open saved checklist'
const heading = 'Saved upgrade checklists'
const empty = 'No matching saved checklist'
const refused = 'An upgrade requires a higher target version.'
const missing = 'The requested revision no longer exists.'
const unavailable = 'Could not read saved checklists.'
const clear = /nothing found that blocks it|no blockers found|ready to upgrade/i
const fleet = ['shop', 'warehouse', 'candidate']
const paired = { method: 'logical', target_database: 'candidate' }
const saved = { view: 'handoff' }
const row = {
  id: '9223372036854775807', stored_at: '2024-02-29T23:59:59.123456Z',
  source_major: 18, target_major: 19, hash: 'ab'.repeat(32),
}
const other = { ...row, id: '9223372036854775806', source_major: 14, hash: 'c'.repeat(64) }
const list = {
  requested_database: 'shop', database: 'storefront', current_major: 19, newest_major: 19,
  method: 'pg_upgrade', target_database: '', revisions: [row], more: false,
}
const checklist = [
  ['resolve_blockers', 'Review blockers', 'Confirm the missing checks before proceeding.'],
  ['extension_path', 'Check packages', 'Confirm the target has the required versions.'],
  ['reindex_plan', 'Review sorting changes', 'Review the collation of "two  spaces".'],
  ['slot_plan', 'Review slots', 'Inventory all consumers.'],
  ['rehearsal', 'Rehearse offline', 'Compare ' + 'a'.repeat(300) + ' with the original.'],
  ['cutover', 'Change over', 'The operator owns this step.'],
  ['post_upgrade', 'Verify after the move', 'Check the copied values and refresh statistics.'],
].map(([step, title, detail], i) => ({
  step, title, detail, order: i + 1, owner: [2, 6].includes(i) ? 'pg_sage' : 'operator',
}))
const detail = { ...list, checklist }

function brief(patch = {}) {
  const known = { state: 'known', items: [] }
  return {
    requested_database: 'shop', database: 'storefront', method: 'pg_upgrade',
    source: { major: 17 }, target: { major: 19 }, newest_major: 19,
    extension_path: known, slot_plan: known, collation_reindex: known, blockers: known,
    checklist: [{ ...checklist[0], title: 'Live checks', detail: 'no blockers found' }],
    ...patch,
  }
}

function view(alias = 'shop', names = fleet) {
  return <UpgradePage database={alias} databases={names.map(name => ({ name }))} />
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

// Let even cancelled fetches finish so stale responses reach the real useAPI lifecycle.
function planner() {
  const queue = []
  vi.stubGlobal('fetch', (url, init) => new Promise(resolve => {
    queue.push({
      url, init,
      async reply(body, status = 200) {
        await act(async () => { resolve(Response.json(body, { status })) })
      },
    })
  }))
  const { rerender } = render(view())
  function take(params = {}, alias = 'shop') {
    expect(queue).toHaveLength(1)
    const call = queue.shift()
    const [path, query, ...extra] = call.url.split('?')
    const live = '/api/v1/databases/' + alias + '/upgrade-brief'
    expect(path).toBe(params.view ? live + '/history' : live)
    expect(extra).toHaveLength(0)
    const expected = Object.entries({ method: 'pg_upgrade', ...params })
    expect([...new URLSearchParams(query)].sort()).toEqual(expected.sort())
    expect(call.init.method ?? 'GET').toBe('GET')
    expect(call.init.signal.aborted).toBe(false)
    return call
  }
  return { take, rerender, queue }
}

const choice = name => screen.getByRole('combobox', { name })
const pick = (name, value) => fireEvent.change(choice(name), { target: { value } })
const button = name => screen.getByRole('button', { name })
const click = name => fireEvent.click(button(name))
const openRow = item => 'Open revision ' + item.id

function noLive() {
  for (const name of ['What blocks it', 'What needs care']) {
    expect(screen.queryByRole('heading', { name })).toBeNull()
  }
  expect(document.body).not.toHaveTextContent(clear)
  expect(document.body).not.toHaveTextContent('Live checks')
}

function noDetail() {
  expect(document.body).not.toHaveTextContent(/Saved revision [0-9]/i)
  for (const step of checklist) {
    expect(document.body.textContent).not.toContain(step.title)
    expect(document.body.textContent).not.toContain(step.detail)
  }
}

function cleared() {
  noLive()
  noDetail()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.queryByRole('button', { name: /^Open revision / })).toBeNull()
  expect(document.body).not.toHaveTextContent(row.stored_at)
  expect(document.body).not.toHaveTextContent(empty)
}

function historical(page, data = list) {
  expect(page.queue).toHaveLength(0)
  expect(screen.getByRole('heading', { name: heading })).toBeVisible()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(document.body).toHaveTextContent('Historical only')
  expect(document.body).toHaveTextContent(/(cannot|does not|can't|doesn’t|doesn't) prove/i)
  expect(document.body).toHaveTextContent(data.requested_database)
  expect(document.body).toHaveTextContent(data.database)
  const major = new RegExp('(^|[^0-9])' + data.current_major + '(?![0-9])')
  expect(document.body).toHaveTextContent(major)
  expect(choice(method)).toHaveValue(data.method)
  expect(choice(peer)).toHaveValue(data.target_database)
  expect(button('Check again')).toBeEnabled()
  expect(screen.queryByRole('button', { name: /^(run|start|approve|execute|apply)\b/i }))
    .toBeNull()
  noLive()
}

function selected(page, data = detail) {
  historical(page, data)
  expect(document.body).toHaveTextContent('Saved revision ' + data.revisions[0].id)
  const lists = document.body.querySelectorAll('ol')
  expect(lists).toHaveLength(1)
  const items = within(lists[0]).getAllByRole('listitem')
  expect(items).toHaveLength(7)
  data.checklist.forEach((step, i) => {
    expect(items[i]).toBeVisible()
    expect(items[i].textContent).toContain(step.title)
    expect(items[i].textContent).toContain(step.detail)
    expect(items[i]).toHaveTextContent(step.owner === 'operator' ? 'You' : step.owner)
  })
}

function rejected(page) {
  expect(page.queue).toHaveLength(0)
  expect(screen.getByRole('alert')).toHaveTextContent(/\S/)
  expect(document.body).not.toHaveTextContent(empty)
  noLive()
  noDetail()
}

async function start(patch) {
  const page = planner()
  await page.take().reply(brief(patch))
  expect(document.body).toHaveTextContent('Live checks')
  return page
}

async function history() {
  const page = await start()
  expect(button(open)).toBeEnabled()
  click(open)
  cleared()
  return page
}

async function choose() {
  const page = await history()
  await page.take(saved).reply(list)
  historical(page)
  noDetail()
  click(openRow(row))
  return page
}

it('opens the chosen 64-bit revision and rechecks the current alias from scratch', async () => {
  const page = await history()
  await page.take(saved).reply({ ...list, revisions: [row, other] })
  historical(page)
  noDetail()
  const buttons = screen.getAllByRole('button', { name: /^Open revision / })
  expect(buttons).toHaveLength(2)
  expect(buttons[0]).toBe(button(openRow(row)))
  expect(buttons[1]).toBe(button(openRow(other)))
  for (const item of [row, other]) {
    expect(document.body).toHaveTextContent(String(item.source_major))
    expect(document.body).toHaveTextContent(item.stored_at)
  }
  click(openRow(other))
  noDetail()
  const copy = { ...detail, revisions: [other] }
  await page.take({ ...saved, revision: other.id }).reply(copy)
  selected(page, copy)
  click('Check again')
  cleared()
  await page.take().reply(brief())
  expect(document.body).toHaveTextContent('Live checks')
  expect(screen.queryByRole('heading', { name: heading })).toBeNull()
  click(open)
  cleared()
  await page.take(saved).reply({ ...list, revisions: [] })
  historical(page)
  expect(document.body).toHaveTextContent(empty)
  expect(screen.queryByRole('button', { name: /^Open revision / })).toBeNull()
})

it('tries history once for an implicit 400 and waits for an explicit choice', async () => {
  const page = planner()
  await page.take().reply({ error: refused }, 400)
  await page.take(saved).reply(list)
  historical(page)
  expect(document.body).toHaveTextContent(/no higher|no newer|newest|latest/i)
  expect(button(openRow(row))).toBeEnabled()
  expect(document.body).toHaveTextContent(row.stored_at)
  noDetail()
  click(openRow(row))
  await page.take({ ...saved, revision: row.id }).reply(detail)
  selected(page)
})

const earlier = { ...row, target_major: 18, source_major: 17 }
it.each([
  ['an older source', { ...list, current_major: 18, revisions: [earlier] }, 200],
  ['an older server ignoring the view', brief(), 200],
  ['a different alias', { ...list, requested_database: 'warehouse' }, 200],
  ['an unsupported request', { error: 'Unknown view' }, 400],
  ['missing history', { error: unavailable }, 503],
])('preserves the original 400 and retries live after %s', async (_case, body, status) => {
  const page = planner()
  await page.take().reply({ error: refused }, 400)
  await page.take(saved).reply(body, status)
  rejected(page)
  expect(screen.getByRole('alert')).toHaveTextContent(refused)
  expect(button('Reset choices')).toBeEnabled()
  expect(screen.queryByRole('button', { name: /^Open revision / })).toBeNull()
  click('Retry')
  cleared()
  await page.take().reply(brief())
  expect(document.body).toHaveTextContent('Live checks')
  expect(page.queue).toHaveLength(0)
})

it.each([
  ['Target version', '18', { target_major: '18' }],
  [peer, 'candidate', { target_database: 'candidate' }],
])('does not replace an explicit %s error with history', async (name, value, params) => {
  const page = await start()
  pick(name, value)
  await page.take(params).reply({ error: refused }, 400)
  rejected(page)
  expect(screen.getByRole('alert')).toHaveTextContent(refused)
  click('Reset choices')
  cleared()
  await page.take().reply(brief())
  expect(document.body).toHaveTextContent('Live checks')
})

it('does not probe history on a non-400 planner error', async () => {
  const page = planner()
  await page.take().reply({ error: unavailable }, 503)
  rejected(page)
  expect(screen.getByRole('alert')).toHaveTextContent(unavailable)
})

it('re-reads the actual database when the alias now points to the upgraded server', async () => {
  const page = await start({ database: 'old_source' })
  expect(document.body).toHaveTextContent(/offline/i)
  click(open)
  await page.take(saved).reply(list)
  historical(page)
  expect(document.body).not.toHaveTextContent('old_source')
  click(openRow(row))
  await page.take({ ...saved, revision: row.id }).reply(detail)
  selected(page)
})

it('rejects a live plan from an older server ignoring the handoff parameter', async () => {
  const page = await start({ method: undefined })
  click(open)
  await page.take(saved).reply(brief({ method: undefined }))
  rejected(page)
  click('Check again')
  cleared()
  await page.take().reply(brief({ method: undefined }))
  expect(document.body).toHaveTextContent('Live checks')
})

it('keeps peer and method but drops the explicit target when opening history', async () => {
  const page = await start()
  const target = { major: 18 }
  pick('Target version', '18')
  await page.take({ target_major: '18' }).reply(brief({ target }))
  pick(method, 'logical')
  await page.take({ target_major: '18', method: 'logical' })
    .reply(brief({ target, method: 'logical' }))
  pick(peer, 'candidate')
  await page.take({ target_major: '18', ...paired }).reply(brief({ target, ...paired }))
  click(open)
  cleared()
  const data = { ...list, ...paired, current_major: 18, revisions: [earlier] }
  await page.take({ ...saved, ...paired }).reply(data)
  historical(page, data)
  click(openRow(earlier))
  const copy = { ...data, checklist }
  await page.take({ ...saved, ...paired, revision: earlier.id }).reply(copy)
  selected(page, copy)
  pick(peer, '')
  cleared()
  await page.take({ ...saved, method: 'logical' }).reply({ ...list, method: 'logical' })
  historical(page, { ...list, method: 'logical' })
  noDetail()
})

it.each([
  ['removed', 404, missing],
  ['inconsistent', 409, 'Saved checklist is inconsistent.'],
])('separates unavailable history, zero matches and a %s revision', async (_, status, reason) => {
  const page = await history()
  await page.take(saved).reply({ error: unavailable }, 503)
  rejected(page)
  expect(screen.getByRole('alert')).toHaveTextContent(unavailable)
  pick(method, 'blue_green')
  cleared()
  const blue = { method: 'blue_green' }
  await page.take({ ...saved, ...blue }).reply({ ...list, ...blue, revisions: [] })
  historical(page, { ...list, ...blue })
  expect(document.body).toHaveTextContent(empty)
  pick(method, 'pg_upgrade')
  cleared()
  await page.take(saved).reply(list)
  click(openRow(row))
  await page.take({ ...saved, revision: row.id }).reply({ error: reason }, status)
  rejected(page)
  expect(screen.getByRole('alert')).toHaveTextContent(reason)
  click('Check again')
  cleared()
  await page.take().reply(brief())
  expect(document.body).toHaveTextContent('Live checks')
})

it('ignores a late detail after switching methods twice and opening a new copy', async () => {
  const page = await choose()
  const old = page.take({ ...saved, revision: row.id })
  pick(method, 'logical')
  cleared()
  const pending = page.take({ ...saved, method: 'logical' })
  pick(method, 'pg_upgrade')
  cleared()
  expect(old.init.signal.aborted).toBe(true)
  expect(pending.init.signal.aborted).toBe(true)
  await page.take(saved).reply({ ...list, revisions: [other] })
  click(openRow(other))
  const copy = { ...detail, revisions: [other] }
  await page.take({ ...saved, revision: other.id }).reply(copy)
  selected(page, copy)
  await pending.reply({ error: unavailable }, 503)
  await old.reply(detail)
  selected(page, copy)
  expect(document.body).not.toHaveTextContent(row.id)
})

it('drops a disappeared comparison member while a saved list is pending', async () => {
  const page = await history()
  await page.take(saved).reply(list)
  pick(peer, 'candidate')
  const old = page.take({ ...saved, target_database: 'candidate' })
  cleared()
  page.rerender(view('shop', ['shop', 'warehouse']))
  expect(old.init.signal.aborted).toBe(true)
  expect(page.queue).toHaveLength(0)
  pick(peer, '')
  const current = page.take(saved)
  await old.reply({ ...list, target_database: 'candidate' })
  cleared()
  await current.reply({ ...list, revisions: [] })
  historical(page)
  expect(document.body).toHaveTextContent(empty)
})

it.each(['implicit list', 'detail'])('discards a late %s on database change', async phase => {
  const pending = phase === 'detail'
  const page = pending ? await choose() : planner()
  if (!pending) await page.take().reply({ error: refused }, 400)
  const old = page.take(pending ? { ...saved, revision: row.id } : saved)
  page.rerender(view('warehouse'))
  expect(old.init.signal.aborted).toBe(true)
  cleared()
  await page.take({}, 'warehouse').reply(brief({ requested_database: 'warehouse' }))
  await old.reply(pending ? detail : list)
  expect(document.body).toHaveTextContent('Live checks')
  expect(screen.queryByRole('heading', { name: heading })).toBeNull()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(page.queue).toHaveLength(0)
  expect(document.body).not.toHaveTextContent(row.id)
  expect(document.body).not.toHaveTextContent(row.stored_at)
  expect(document.body).not.toHaveTextContent(checklist[6].detail)
})
const entries = Array.from({ length: 11 }, (_, i) => ({
  ...row, id: String(11 - i), stored_at: i === 10 ? '2024-02-29T23:59:59Z' : row.stored_at,
}))
it('offers ten explicitly selectable revisions and preserves the oldest valid id', async () => {
  const page = await history()
  const revisions = entries.slice(1)
  await page.take(saved).reply({ ...list, revisions, more: true })
  historical(page)
  expect(screen.getAllByRole('button', { name: /^Open revision / })).toHaveLength(10)
  noDetail()
  expect(document.body).toHaveTextContent(entries[10].stored_at)
  click('Open revision 1')
  const copy = { ...detail, revisions: [entries[10]] }
  await page.take({ ...saved, revision: '1' }).reply(copy)
  selected(page, copy)
})

const wrongScope = [
  ['another alias', { requested_database: 'warehouse' }],
  ['another method', { method: 'logical' }],
  ['another comparison', { target_database: 'candidate' }],
  ['an omitted comparison', { target_database: undefined }],
  ['a string current version', { current_major: '19' }],
  ['an inconsistent newest version', { newest_major: 18 }],
  ['an unsupported newest version', { newest_major: 20 }],
]
const wrongRow = [
  ['a numeric id', { id: 1 }],
  ['zero id', { id: '0' }],
  ['a padded id', { id: '01' }],
  ['an exponent id', { id: '1e3' }],
  ['an id above int64', { id: '9223372036854775808' }],
  ['an unsupported source', { source_major: 13 }],
  ['the same source and target', { source_major: 19 }],
  ['a different target', { source_major: 17, target_major: 18 }],
  ['a short hash', { hash: 'a'.repeat(63) }],
  ['an uppercase hash', { hash: 'A'.repeat(64) }],
  ['a non-leap day', { stored_at: '2023-02-29T12:00:00Z' }],
  ['an impossible day', { stored_at: '2024-04-31T12:00:00Z' }],
  ['a rollover hour', { stored_at: '2024-01-01T24:00:00Z' }],
  ['an absent timezone', { stored_at: '2024-02-29T12:00:00' }],
  ['an offset from UTC', { stored_at: '2024-02-29T12:00:00+01:00' }],
]

it.each([
  ...wrongScope,
  ...wrongRow.map(([name, patch]) => [name, { revisions: [{ ...row, ...patch }] }]),
  ['a blank name', { database: '' }],
  ['a missing list', { revisions: null }],
  ['a live report field', { blockers: {} }],
  ['unsolicited steps', { checklist }],
  ['too many revisions', { revisions: entries }],
  ['duplicate ids', { revisions: [row, { ...other, id: row.id }] }],
  ['reversed ids on a tie', { revisions: [other, row] }],
  ['reversed times within a millisecond', {
    revisions: [row, { ...other, stored_at: '2024-02-29T23:59:59.123457Z' }],
  }],
  ['a non-boolean continuation', { more: 'false' }],
])('rejects a saved list with %s', async (_name, patch) => {
  const page = await history()
  await page.take(saved).reply({ ...list, ...patch })
  rejected(page)
  expect(screen.queryByRole('button', { name: /^Open revision / })).toBeNull()
})

function changedStep(patch) {
  return { checklist: [{ ...checklist[0], ...patch }, ...checklist.slice(1)] }
}

it.each([
  ...wrongScope,
  ['a different actual database', { database: 'another' }],
  ['a different revision', { revisions: [{ ...row, id: other.id }] }],
  ['a different source', { revisions: [{ ...row, source_major: 17 }] }],
  ['a changed hash', { revisions: [{ ...row, hash: other.hash }] }],
  ['a changed save time', { revisions: [{ ...row, stored_at: '2024-02-29T23:59:59.123457Z' }] }],
  ['a changed version', { current_major: 18, revisions: [earlier] }],
  ['an extra revision', { revisions: [row, other] }],
  ['no revision', { revisions: [] }],
  ['a continuation', { more: true }],
  ['absent steps', { checklist: null }],
  ['a missing step', { checklist: checklist.slice(0, 6) }],
  ['an extra step', { checklist: [...checklist, checklist[6]] }],
  ['an invalid order', changedStep({ order: 2 })],
  ['a repeated step', changedStep({ step: checklist[1].step })],
  ['a wrong owner', changedStep({ owner: 'unknown' })],
  ['an absent owner', changedStep({ owner: undefined })],
  ['an extra field', changedStep({ extra: 'different' })],
  ['an oversized step', changedStep({ detail: 'x'.repeat(128 * 1024) })],
  ['an empty title', changedStep({ title: '  ' })],
  ['an empty detail', changedStep({ detail: '' })],
])('refuses to render a detail with %s', async (_name, patch) => {
  const page = await choose()
  await page.take({ ...saved, revision: row.id }).reply({ ...detail, ...patch })
  rejected(page)
})
