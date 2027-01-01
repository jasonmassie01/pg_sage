import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import { verified19 } from './upgradeEvidence.fixture'

const livePath = '/api/v1/databases/shop/upgrade-brief'
const historyPath = livePath + '/history'
const saved = { view: 'handoff' }
const method = 'Upgrade method'
const peer = 'Compare extensions with a database at that version'
const open = 'Open saved checklist'
const clear = 'no blockers found'
const scoped = 'The checks for shop found no blockers.'
const verdict = 'Nothing found that blocks it.'
const refused = 'An upgrade requires a higher target version.'
const row = {
  id: '9007199254740993', stored_at: '2026-12-11T12:45:00.123456Z',
  source_major: 17, target_major: 18, hash: 'ac'.repeat(32),
}
const prior = { ...row, id: '9007199254740992', hash: 'de'.repeat(32) }
const list = {
  requested_database: 'shop', database: 'storefront', current_major: 18, newest_major: 19,
  method: 'pg_upgrade', target_database: '', revisions: [row], more: false,
}
const steps = [
  ['resolve_blockers', 'Resolve the blockers', clear, 'operator'],
  ['extension_path', "Prepare each extension's path", 'no extensions beyond plpgsql', 'operator'],
  ['reindex_plan', 'Plan the collation reindex', 'no indexes to reindex', 'pg_sage'],
  ['slot_plan', 'Plan each logical slot and subscription', 'no logical slots', 'operator'],
  ['rehearsal', 'Try the upgrade on a copy first', 'Upgrade a copy.', 'operator'],
  ['cutover', 'Cut over', 'Plan a window for PostgreSQL 18.', 'operator'],
  ['post_upgrade', 'After the upgrade', 'ANALYZE every database.', 'pg_sage'],
].map(([step, title, detail, owner], i) => ({ step, title, detail, owner, order: i + 1 }))

function detail(owner, index = 6) {
  const checklist = steps.map((step, i) => i === index ? { ...step, owner } : step)
  return { ...list, checklist }
}

function live(patch = {}) {
  const known = { state: 'known', items: [] }
  return {
    requested_database: 'shop', database: 'storefront', method: 'pg_upgrade',
    source: { major: 18 }, target: { major: 19 }, newest_major: 19,
    blockers: known, extension_path: known, collation_reindex: known, slot_plan: known,
    checklist: [{ ...steps[0], title: 'Live checks', detail: clear }],
    ...patch,
  }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const click = name => fireEvent.click(screen.getByRole('button', { name }))
const select = name => screen.getByRole('combobox', { name })
const pick = (name, value) => fireEvent.change(select(name), { target: { value } })
const revision = item => 'Open revision ' + item.id

// Record paths independently so a route failure cannot mask the saved owner on the old page.
// Let late replies through even after abort to exercise the real request lifecycle.
function planner() {
  const queue = []
  const paths = []
  vi.stubGlobal('fetch', (url, init) => new Promise(resolve => {
    queue.push({ url, init, resolve })
  }))
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }, { name: 'peer' }]} />)
  function take(params = {}) {
    expect(queue).toHaveLength(1)
    const { url, init, resolve } = queue.shift()
    const [path, query, ...extra] = url.split('?')
    paths.push(path)
    expect(extra).toHaveLength(0)
    const wanted = Object.entries({ method: 'pg_upgrade', ...params })
    expect([...new URLSearchParams(query)].sort()).toEqual(wanted.sort())
    expect(init.method ?? 'GET').toBe('GET')
    expect(init.cache).toBe('no-store')
    expect(init.signal.aborted).toBe(false)
    return {
      signal: init.signal,
      async reply(body, status = 200) {
        const response = typeof body === 'string'
          ? new Response(body, { status }) : Response.json(body, { status })
        await act(async () => { resolve(response) })
      },
    }
  }
  function done(expectedPaths) {
    expect(queue).toHaveLength(0)
    if (expectedPaths) expect(paths).toEqual(expectedPaths)
  }
  return { take, done }
}

function current(mode = 'pg_upgrade') {
  const expected = mode === 'pg_upgrade' ? scoped : verdict
  expect(screen.getByText(expected)).toBeVisible()
  expect(screen.getByText('Live checks')).toBeVisible()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(document.body).not.toHaveTextContent(/Historical only|Saved revision \d/)
}

function noCurrent() {
  expect(document.body).not.toHaveTextContent(/Nothing found that blocks it|ready to upgrade/i)
  expect(document.body).not.toHaveTextContent(/found no blockers/i)
  expect(document.body).not.toHaveTextContent('Live checks')
  for (const name of ['What blocks it', 'What needs care', 'Steps']) {
    expect(screen.queryByRole('heading', { name })).toBeNull()
  }
}

function noCopy() {
  noCurrent()
  expect(document.body).not.toHaveTextContent(/Saved revision \d|no blockers found/i)
  expect(document.querySelector('ol')).toBeNull()
  for (const step of steps) {
    expect(document.body.textContent).not.toContain(step.title)
    expect(document.body.textContent).not.toContain(step.detail)
  }
}

function rejected() {
  noCopy()
  expect(screen.getByRole('alert')).toHaveTextContent(/\S/)
  expect(document.body).not.toHaveTextContent('No matching saved checklist')
  expect(screen.queryByRole('button', { name: /^Open revision / })).toBeNull()
}

function historical(copy) {
  noCurrent()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.getByText(/Historical only/i)).toBeVisible()
  expect(screen.getByText(/cannot prove|does not prove/i)).toBeVisible()
  const name = 'Saved revision ' + copy.revisions[0].id
  expect(screen.getByRole('heading', { name })).toBeVisible()
  const ordered = screen.getByRole('list')
  expect(ordered.tagName).toBe('OL')
  const items = within(ordered).getAllByRole('listitem')
  expect(items).toHaveLength(7)
  expect(within(items[0]).getByText(clear)).toBeVisible()
  expect(document.body.textContent.match(/no blockers found/gi)).toHaveLength(1)
  copy.checklist.forEach(({ title, detail: text, owner }, i) => {
    expect(items[i]).toBeVisible()
    expect(items[i].textContent).toContain(title)
    expect(items[i].textContent).toContain(text)
    const expected = owner === 'operator' ? /\bYou\b/ : /\bpg_sage\b/
    expect(within(items[i]).getByText(expected)).toBeVisible()
    expect(items[i]).not.toHaveTextContent(owner === 'operator' ? 'pg_sage' : 'You')
  })
}

function checked(choices = { method: 'pg_upgrade' }) {
  const evidence = choices.method === 'pg_upgrade' ? verified19 : { settings: verified19.settings }
  return live({ ...evidence, ...choices })
}

async function start() {
  const page = planner()
  await page.take().reply(checked())
  current()
  return page
}

async function choose() {
  const page = await start()
  click(open)
  noCopy()
  await page.take(saved).reply(list)
  noCopy()
  click(revision(row))
  noCopy()
  return page
}

it.each(['operator', 'pg_sage'])('shows the saved clear step and final owner %s', async owner => {
  const page = await choose()
  const copy = detail(owner)
  await page.take({ ...saved, revision: row.id }).reply(copy)
  historical(copy)
  page.done()
})

it.each([
  ['empty', ''],
  ['blank', ' '],
  ['missing', undefined],
  ['null', null],
  ['unknown', 'unassigned'],
  ['wrong type', ['operator']],
])('rejects a final owner that is %s', async (_, owner) => {
  const page = await choose()
  await page.take({ ...saved, revision: row.id }).reply(detail(owner))
  rejected()
  page.done()
})

it.each(steps.slice(0, 6).map(({ step, owner }, i) => [
  step, i, owner === 'operator' ? 'pg_sage' : 'operator',
]))('rejects a reassigned %s step', async (_, i, owner) => {
  const page = await choose()
  await page.take({ ...saved, revision: row.id }).reply(detail(owner, i))
  rejected()
  page.done()
})

it('isolates both history reads and returns to the chosen live method and peer', async () => {
  const page = await start()
  const logical = { method: 'logical' }
  const paired = { ...logical, target_database: 'peer' }
  pick(method, 'logical')
  await page.take(logical).reply(checked(logical))
  current(logical.method)
  pick(peer, 'peer')
  await page.take(paired).reply(checked(paired))
  current(paired.method)
  click(open)
  noCopy()
  await page.take({ ...saved, ...paired }).reply({ ...list, ...paired })
  noCopy()
  click(revision(row))
  const copy = { ...detail('pg_sage'), ...paired }
  await page.take({ ...saved, ...paired, revision: row.id }).reply(copy)
  historical(copy)
  click('Check again')
  noCopy()
  await page.take(paired).reply(checked(paired))
  current(paired.method)
  expect(select(method)).toHaveValue('logical')
  expect(select(peer)).toHaveValue('peer')
  page.done([livePath, livePath, livePath, historyPath, historyPath, livePath])
})

it.each(['logical', 'blue_green'])('keeps a fresh %s refusal out of history', async value => {
  const page = await start()
  pick(method, value)
  await page.take({ method: value }).reply({ error: refused }, 400)
  rejected()
  expect(screen.getByRole('alert')).toHaveTextContent(refused)
  click('Retry')
  await page.take({ method: value }).reply(checked({ method: value }))
  current(value)
  page.done([livePath, livePath, livePath])
})

it.each([
  ['a default plan', live()],
  ['an omitted method', live({ method: undefined })],
  ['a saved list', { ...list, method: 'logical' }],
])('rejects a fresh logical response containing %s', async (_, body) => {
  const page = await start()
  pick(method, 'logical')
  await page.take({ method: 'logical' }).reply(body)
  rejected()
  expect(screen.getByRole('alert')).toHaveTextContent(/did not match/i)
  page.done([livePath, livePath])
})

it('reports a missing history route on an eligible source without another live read', async () => {
  const page = await start()
  click(open)
  await page.take(saved).reply('404 page not found\n', 404)
  rejected()
  expect(screen.getByRole('alert')).toHaveTextContent('404')
  page.done([livePath, historyPath])
})

it('preserves the initial refusal when the legacy service has no history route', async () => {
  const page = planner()
  await page.take().reply({ error: refused }, 400)
  await page.take(saved).reply('404 page not found\n', 404)
  rejected()
  expect(screen.getByRole('alert')).toHaveTextContent(refused)
  expect(screen.getByRole('alert')).not.toHaveTextContent('404')
  page.done([livePath, historyPath])
})

it('rejects a previous revision returned for a new choice even at the same time', async () => {
  const page = await choose()
  const copy = detail('pg_sage')
  await page.take({ ...saved, revision: row.id }).reply(copy)
  historical(copy)
  click('Refresh list')
  noCopy()
  // Only the decimal id differs. These ids collapse to one JavaScript Number.
  const other = { ...row, id: prior.id }
  await page.take(saved).reply({ ...list, revisions: [row, other] })
  click(revision(other))
  noCopy()
  await page.take({ ...saved, revision: other.id }).reply(copy)
  rejected()
  expect(screen.getByRole('alert')).toHaveTextContent(/revision/i)
  page.done([livePath, historyPath, historyPath, historyPath, historyPath])
})

it('drops a late detail after a method change and reopens history from scratch', async () => {
  const page = await choose()
  const stale = page.take({ ...saved, revision: row.id })
  const logical = { ...saved, method: 'logical' }
  pick(method, 'logical')
  expect(stale.signal.aborted).toBe(true)
  await page.take(logical).reply({ ...list, method: 'logical', revisions: [prior] })
  click(revision(prior))
  const copy = { ...detail('operator'), method: 'logical', revisions: [prior] }
  await page.take({ ...logical, revision: prior.id }).reply(copy)
  historical(copy)
  await stale.reply(detail('pg_sage'))
  historical(copy)
  expect(document.body).not.toHaveTextContent(row.id)
  click('Check again')
  await page.take({ method: 'logical' }).reply(checked({ method: 'logical' }))
  current('logical')
  click(open)
  noCopy()
  await page.take(logical).reply({ ...list, method: 'logical', revisions: [prior] })
  noCopy()
  click(revision(prior))
  await page.take({ ...logical, revision: prior.id }).reply(copy)
  historical(copy)
  page.done([
    livePath, historyPath, historyPath, historyPath, historyPath,
    livePath, historyPath, historyPath,
  ])
})
