import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import { verified19 } from './upgradeEvidence.fixture'

const inPlace = 'pg_upgrade'
const logical = 'logical'
const blue = 'blue_green'
const method = 'Upgrade method'
const version = 'Target version'
const comparison = 'Compare extensions with a database at that version'
const names = ['shop', 'candidate18', 'candidate19']
const clear = /nothing found that blocks it|no blockers found|found no blockers/i
const failed = 'upgrade readiness not checked: connection unavailable'
const known = { state: 'known', items: [] }
const first = {
  order: 1, step: 'resolve_blockers', title: 'Resolve the blockers', owner: 'operator',
}

// Synthetic HTTP fields consumed by the page. The request alias and database may differ.
function plan(mode, major, peer) {
  return {
    requested_database: 'shop', database: 'app', method: mode,
    source: { major: 17, version_num: 170004 }, target: { major }, newest_major: 19,
    ...(peer ? { target_database: peer } : {}),
    blockers: { ...known, summary: 'no blockers found' },
    extension_path: known, slot_plan: known, collation_reindex: known,
    query_time_share: known, checklist: [{ ...first, detail: 'no blockers found' }],
  }
}

function brief(mode, major = 19, peer = '') {
  const evidence = mode === inPlace && major === 19 ? verified19 : { settings: verified19.settings }
  return { ...evidence, ...plan(mode, major, peer) }
}

function blocked(mode, major = 19, peer = '') {
  const settings = {
    ...verified19.settings, title: 'Settings',
    reason: 'No incompatible settings found for this database or its global roles.',
  }
  const item = mode === inPlace
    ? { check: 'U4', title: 'Data checksums', reason: 'Source checksums are off', total: 1 }
    : { check: 'U1', title: 'Replica identity', reason: 'A table has no primary key', total: 1 }
  return {
    ...plan(mode, major, peer),
    ...(mode === inPlace ? { settings } : {}),
    blockers: { state: 'known', summary: '1 blocker', items: [item] },
    checklist: [{ ...first, detail: item.check + ' ' + item.title + ' (1)' }],
  }
}

function view(members = names) {
  return <UpgradePage database="shop" databases={members.map(name => ({ name }))} />
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

// The transport deliberately allows aborted requests to finish out of order.
function openPlanner() {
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
  function take(mode, major = '', peer = '') {
    expect(queue).toHaveLength(1)
    const call = queue.shift()
    const [path, query, ...extra] = call.url.split('?')
    expect(path).toBe('/api/v1/databases/shop/upgrade-brief')
    expect(extra).toHaveLength(0)
    const pairs = [['method', mode]]
    if (major) pairs.push(['target_major', String(major)])
    if (peer) pairs.push(['target_database', peer])
    expect([...new URLSearchParams(query)].sort()).toEqual(pairs.sort())
    expect(call.init.method ?? 'GET').toBe('GET')
    expect(call.init.signal.aborted).toBe(false)
    return call
  }
  return { take, rerender, queue }
}

const choice = name => screen.getByRole('combobox', { name })
const pick = (name, value) => fireEvent.change(choice(name), { target: { value } })

// Capture the visible state while a particular reply is still outstanding.
function pendingView() {
  return {
    status: screen.queryByRole('status')?.textContent ?? '',
    alert: screen.queryByRole('alert')?.textContent ?? '',
    sections: ['What blocks it', 'What needs care', 'Steps']
      .filter(name => screen.queryByRole('heading', { name })),
    verdict: clear.test(document.body.textContent),
    support: document.body.textContent.includes('shop runs Postgres'),
  }
}

function expectChecking(snapshot) {
  expect(snapshot).toEqual({
    status: expect.stringMatching(/checking shop/i),
    alert: '', sections: [], verdict: false, support: false,
  })
}

function expectChoices(page, mode, major, peer) {
  expect(choice(method)).toHaveValue(mode)
  expect(choice(version)).toHaveValue(String(major))
  expect(choice(comparison)).toHaveValue(peer)
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.queryByRole('status')).toBeNull()
  expect(page.queue).toHaveLength(0)
}

function expectBlocked(page, mode, major = 19, peer = '') {
  expectChoices(page, mode, major, peer)
  const issue = mode === inPlace ? 'Source checksums are off' : 'A table has no primary key'
  const detail = mode === inPlace ? 'U4 Data checksums (1)' : 'U1 Replica identity (1)'
  expect(screen.getByRole('heading', { name: 'What blocks it' }).parentElement)
    .toHaveTextContent(issue)
  expect(screen.getByRole('listitem')).toHaveTextContent(detail)
  expect(document.body).not.toHaveTextContent(clear)
}

function expectClear(page, mode, major = 19, peer = '') {
  expectChoices(page, mode, major, peer)
  const physical19 = mode === inPlace && major === 19
  const step = physical19 ? 'Rehearse the upgrade on a full copy.' : 'no blockers found'
  const verdict = physical19
    ? 'The checks for shop found no blockers.' : 'Nothing found that blocks it.'
  expect(screen.getByRole('listitem')).toHaveTextContent(step)
  expect(screen.getByRole('heading', { name: 'What blocks it' }).parentElement)
    .toHaveTextContent(verdict)
  expect(document.body).not.toHaveTextContent(/Source checksums are off|A table has no primary key/)
}

async function start() {
  const page = openPlanner()
  await page.take(inPlace).reply(brief(inPlace))
  expectClear(page, inPlace)
  return page
}

it('hides a settled in-place plan on a quick switch to logical and back', async () => {
  const page = await start()
  pick(method, logical)
  const middle = page.take(logical)
  expectChecking(pendingView())
  pick(method, inPlace)
  const latest = page.take(inPlace)
  expect(middle.init.signal.aborted).toBe(true)
  const waiting = pendingView()
  await latest.reply(blocked(inPlace))
  expectBlocked(page, inPlace)
  await middle.reply(brief(logical))
  expectBlocked(page, inPlace)
  expectChecking(waiting)
})

it('clears a settled logical error when returning from blue/green', async () => {
  const page = await start()
  pick(method, logical)
  await page.take(logical).reply({ error: failed }, 503)
  expect(screen.getByRole('alert')).toHaveTextContent(failed)
  expect(screen.queryByRole('listitem')).toBeNull()
  pick(method, blue)
  const middle = page.take(blue)
  expectChecking(pendingView())
  pick(method, logical)
  const latest = page.take(logical)
  expect(middle.init.signal.aborted).toBe(true)
  const waiting = pendingView()
  await middle.reply(blocked(blue))
  const afterLate = pendingView()
  await latest.reply(brief(logical))
  expectClear(page, logical)
  expectChecking(waiting)
  expectChecking(afterLate)
})

it('discards an older pending logical reply after selecting logical again', async () => {
  const page = await start()
  pick(method, logical)
  const original = page.take(logical)
  pick(method, blue)
  const middle = page.take(blue)
  pick(method, logical)
  const latest = page.take(logical)
  expect(original.init.signal.aborted).toBe(true)
  expect(middle.init.signal.aborted).toBe(true)
  await middle.reply({ error: failed }, 503)
  expectChecking(pendingView())
  await latest.reply(blocked(logical))
  expectBlocked(page, logical)
  await original.reply(brief(logical))
  expectBlocked(page, logical)
})

it('refreshes blue/green with the explicit version and peer after a method change', async () => {
  const page = await start()
  pick(version, '18')
  await page.take(inPlace, 18).reply(brief(inPlace, 18))
  expectClear(page, inPlace, 18)
  pick(comparison, 'candidate18')
  await page.take(inPlace, 18, 'candidate18').reply(brief(inPlace, 18, 'candidate18'))
  expectClear(page, inPlace, 18, 'candidate18')
  pick(method, blue)
  await page.take(blue, 18, 'candidate18').reply(blocked(blue, 18, 'candidate18'))
  expectBlocked(page, blue, 18, 'candidate18')
  pick(method, logical)
  const middle = page.take(logical, 18, 'candidate18')
  expectChecking(pendingView())
  pick(method, blue)
  const latest = page.take(blue, 18, 'candidate18')
  expect(middle.init.signal.aborted).toBe(true)
  const waiting = pendingView()
  await middle.reply({ error: failed }, 503)
  const afterLate = pendingView()
  await latest.reply(brief(blue, 18, 'candidate18'))
  expectClear(page, blue, 18, 'candidate18')
  expectChecking(waiting)
  expectChecking(afterLate)
})

it('rechecks logical without the peer removed during a blue/green read', async () => {
  const page = await start()
  pick(method, logical)
  await page.take(logical).reply(brief(logical))
  expectClear(page, logical)
  pick(comparison, 'candidate19')
  const paired = page.take(logical, '', 'candidate19')
  pick(method, blue)
  const removed = page.take(blue, '', 'candidate19')
  expect(paired.init.signal.aborted).toBe(true)
  page.rerender(view(['shop', 'candidate18']))
  const unpaired = page.take(blue)
  expect(removed.init.signal.aborted).toBe(true)
  expect(choice(comparison)).toHaveValue('')
  expectChecking(pendingView())
  pick(method, logical)
  const latest = page.take(logical)
  expect(unpaired.init.signal.aborted).toBe(true)
  const waiting = pendingView()
  await paired.reply(brief(logical, 19, 'candidate19'))
  await removed.reply(blocked(blue, 19, 'candidate19'))
  const afterLate = pendingView()
  await latest.reply(blocked(logical))
  expectBlocked(page, logical)
  await unpaired.reply(brief(blue))
  page.rerender(view())
  expectBlocked(page, logical)
  expectChecking(waiting)
  expectChecking(afterLate)
})

it('keeps an old logical plan hidden when the return read fails and is retried', async () => {
  const page = await start()
  pick(method, logical)
  await page.take(logical).reply(brief(logical))
  expectClear(page, logical)
  pick(method, inPlace)
  const middle = page.take(inPlace)
  pick(method, logical)
  const latest = page.take(logical)
  expect(middle.init.signal.aborted).toBe(true)
  const waiting = pendingView()
  await latest.reply({ error: failed }, 503)
  expect(screen.getByRole('alert')).toHaveTextContent(failed)
  expect(screen.queryByRole('listitem')).toBeNull()
  expect(document.body).not.toHaveTextContent(clear)
  fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
  const retry = page.take(logical)
  await middle.reply(brief(inPlace))
  expect(screen.queryByRole('listitem')).toBeNull()
  expect(document.body).not.toHaveTextContent(clear)
  await retry.reply(blocked(logical))
  expectBlocked(page, logical)
  expectChecking(waiting)
})
