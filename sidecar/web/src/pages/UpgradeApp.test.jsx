import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import App from '../App'
import { stubFetch } from '../test/fetchStub'
import { settleView } from '../test/settleView'

// Drive the actual fleet poll, picker, routed page and request hook with a simulated clock.
// Live event delivery is independent of the scheduled inventory read under test.
vi.mock('../hooks/useLiveEvents', () => ({
  LiveEventsProvider: ({ children }) => children,
  useLiveRefetch: vi.fn(),
}))

const shop = { id: 1, name: 'shop' }
const copy = { id: 2, name: 'copy' }
const inventory = (...databases) => ({ json: { summary: {}, databases } })
const initial = inventory(shop, copy)
const outage = { status: 503, json: { error: 'Fleet unavailable' } }
const known = { state: 'known', items: [] }
const clean = {
  requested_database: 'shop', source: { major: 17 }, newest_major: 19, target: { major: 19 },
  method: 'pg_upgrade', provider: 'self-managed',
  cluster_settings: {
    status: 'pass', reason: 'All defaults checked.', incomplete: false, defaults_complete: true,
    databases_required: 1, databases_checked_for_routines: 1, total: 0, rows: [],
  },
  settings: { status: 'pass' }, blockers: known,
  extension_path: known, slot_plan: known, collation_reindex: known,
  pg19_objects: {
    id: 'pg19_objects', title: 'Objects that block PostgreSQL 19',
    database_state_checked: true, database_oid_checked: true, reason: 'No conflicting casts.',
    status: 'pass', total: 0, rows: [],
  },
  checklist: [{ step: 'resolve_blockers', order: 1, title: 'Resolve the blockers',
    owner: 'operator', detail: 'No blockers found.' }],
}
const earlier = { ...clean, target: { major: 18 } }
const default18 = { ...earlier, newest_major: 18 }
const comparison = { ...clean, target_database: 'copy' }
const blocked = {
  ...comparison,
  pg19_objects: {
    ...clean.pg19_objects, status: 'block', total: 1, totals: { database_oid: 1 },
    rows: [{ kind: 'database_oid', oid: '5', object: '"original_database"' }],
    reason: 'Review source database "original_database" at OID 5 before upgrading.',
  },
}
const path = '/api/v1/databases/shop/upgrade-brief'
const base = path + '?method=pg_upgrade'
const selected18 = base + '&target_major=18'
const selected19 = base + '&target_major=19'
const pinned = selected19 + '&target_database=copy'
const choices = [base, selected18, selected19, pinned]
const versions = [{ json: clean }, { json: earlier }, { json: clean }]
const replies = [...versions, { json: comparison }]
const scope = () => screen.getByRole('combobox', { name: 'Database scope' })
const version = () => screen.getByLabelText('Target version')
const target = () => screen.getByRole('combobox', { name: /compare extensions/i })
const briefs = () => fetch.mock.calls.map(([url]) => url)
  .filter(url => url.includes('upgrade-brief'))
const tick = (ms = 0) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })

beforeEach(() => {
  vi.useFakeTimers()
  localStorage.clear()
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  localStorage.clear()
  window.history.replaceState(null, '', '#/')
})

async function open(polls, reports = replies, linked = false, start = initial) {
  const hash = '#/advanced/upgrade' + (linked ? '?database=shop' : '')
  window.history.replaceState(null, '', hash)
  stubFetch({
    '/api/v1/auth/mode': { json: { mode: 'session' } },
    '/api/v1/auth/me': { json: { role: 'viewer', id: 1 } },
    '/api/v1/databases': [start, ...polls],
    '/api/v1/inbox/count': { json: { total: 0 } },
    [path]: reports,
    '/api/v1/databases/copy/upgrade-brief': { json: { ...clean, requested_database: 'copy' } },
  })
  render(<App />)
  await tick()
  await settleView()
  await tick()
  expect(screen.getByTestId('app-loaded')).toBeVisible()
  if (!linked) {
    expect(scope()).toHaveValue('all')
    fireEvent.change(scope(), { target: { value: 'shop' } })
    await tick()
  }
  expect(scope()).toHaveValue('shop')
  expect(briefs()).toEqual([base])
}

async function compare(major = '19') {
  expect(version()).toHaveValue('19')
  fireEvent.change(version(), { target: { value: '18' } })
  await tick()
  expect(version()).toHaveValue('18')
  if (major === '19') {
    fireEvent.change(version(), { target: { value: '19' } })
    await tick()
    expect(version()).toHaveValue('19')
  }
  fireEvent.change(target(), { target: { value: 'copy' } })
  await tick()
  if (major === '19') expect(briefs()).toEqual(choices)
}

function noClearance() {
  expect(document.body).not.toHaveTextContent(/no blockers|rehearse the upgrade on a full copy/i)
}

it('requires the operator to choose a sole former comparison before using it as source',
  async () => {
    await open([inventory(copy)])
    await compare()
    expect(target()).toHaveValue('copy')
    expect(briefs()).toEqual(choices)
    await tick(30000)
    expect(briefs()).toEqual(choices)
    expect(scope()).toHaveValue('all')
    expect(document.body).toHaveTextContent(/shop.*(?:no longer|unavailable|not listed)/i)
    expect(screen.queryByLabelText('Target version')).toBeNull()
    noClearance()
    fireEvent.change(scope(), { target: { value: 'copy' } })
    await tick()
    expect(scope()).toHaveValue('copy')
    expect(briefs()).toEqual(choices)
    expect(document.body).toHaveTextContent(/choose what to open for this database/i)
    fireEvent.click(screen.getByRole('button', { name: 'Check again' }))
    await tick()
    expect(briefs()).toEqual([...choices, '/api/v1/databases/copy/upgrade-brief?method=pg_upgrade'])
    expect(document.body).toHaveTextContent('Plan an upgrade of copy')
  })

it('keeps the linked source, explicit major and comparison through a malformed inventory',
  async () => {
    await open([{ json: {} }, initial], [...replies, { json: blocked }], true)
    await compare()
    expect(briefs().at(-1)).toBe(pinned)
    await tick(30000)
    expect(target()).toHaveValue('copy')
    expect(target()).toBeDisabled()
    expect(version()).toHaveValue('19')
    expect(document.body).toHaveTextContent(/inventory unavailable/i)
    noClearance()
    await tick(30000)
    expect(briefs()).toEqual([...choices, pinned])
    expect(target()).toHaveValue('copy')
    expect(version()).toHaveValue('19')
    expect(document.body).toHaveTextContent('original_database')
    noClearance()
  })

it.each([
  ['same aliases', initial],
  ['changed source', inventory({ ...shop, id: 8 }, copy)],
  ['changed comparison', inventory(shop, { ...copy, id: 9 })],
])('requires a fresh result after an outage with %s', async (_, recovered) => {
  let finish
  const pending = new Promise(resolve => { finish = resolve })
  await open([outage, recovered], [...replies, () => pending])
  await compare()
  expect(document.body).toHaveTextContent(/the checks for shop found no blockers/i)
  await tick(30000)
  noClearance()
  await tick(30000)
  noClearance()
  expect(briefs()).toEqual([...choices, pinned])
  expect(briefs().at(-1)).toBe(pinned)
  expect(document.body).toHaveTextContent(/checking|refreshing/i)
  await act(async () => { finish({ json: comparison }) })
  expect(document.body).toHaveTextContent(/the checks for shop found no blockers/i)
  expect(document.body).toHaveTextContent(/rehearse the upgrade on a full copy/i)
  await tick(30000)
  expect(briefs()).toEqual([...choices, pinned])
})

it('keeps a known blocker historical on a failed recovery read', async () => {
  const failed = { status: 503, json: { error: 'Brief interrupted' } }
  await open([outage, initial], [...versions, { json: blocked }, failed])
  await compare()
  await tick(30000)
  expect(document.body).toHaveTextContent('original_database')
  await tick(30000)
  expect(document.body).toHaveTextContent(/brief interrupted.*out of date/i)
  expect(document.body).toHaveTextContent('original_database')
  expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled()
  expect(briefs().at(-1)).toBe(pinned)
  noClearance()
})

it('pins a selected major for comparison, retry and deliberate standalone checks', async () => {
  const matched = { ...earlier, target_database: 'copy' }
  await open([inventory(shop)], [
    { json: clean }, { json: earlier }, { json: comparison }, { json: matched }, { json: earlier },
  ])
  await compare('18')
  const url = selected18 + '&target_database=copy'
  expect(briefs()).toEqual([base, selected18, url])
  expect(document.body).toHaveTextContent(/did not match/i)
  noClearance()
  fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
  await tick()
  expect(briefs().at(-1)).toBe(url)
  expect(version()).toHaveValue('18')
  await tick(30000)
  fireEvent.click(screen.getByRole('button', { name: /without comparison/i }))
  await tick()
  expect(briefs()).toEqual([base, selected18, url, url, selected18])
  expect(version()).toHaveValue('18')
})

it.each([
  ['an empty row', inventory({})],
  ['a null row', inventory(null)],
  ['a partial list', inventory(shop, null)],
  ['a null response', { json: null }],
  ['a whitespace source', inventory({ ...shop, name: ' \t ' }, copy)],
  ['a padded comparison', inventory(shop, { ...copy, name: 'copy ' })],
  ['a repeated source', inventory(shop, shop, copy)],
  ['a repeated comparison', inventory(shop, { ...copy, id: 9 }, copy)],
  ['contradictory IDs', inventory(shop, { ...copy, database_id: 9 })],
  ['a nonnumeric ID', inventory({ ...shop, id: '1' }, copy)],
  ['a negative ID', inventory(shop, { ...copy, id: -1 })],
  ['a blank registration', inventory({ ...shop, registration_key: ' ' }, copy)],
  ['a malformed registration', inventory(shop, { ...copy, registration_key: {} })],
])('preserves the linked comparison through %s', async (_, invalid) => {
  await open([invalid, initial], [...replies, { json: blocked }], true)
  await compare()
  expect(briefs().at(-1)).toBe(pinned)
  await tick(30000)
  expect(version()).toHaveValue('19')
  expect(target()).toHaveValue('copy')
  expect(target()).toBeDisabled()
  expect(document.body).toHaveTextContent(/inventory unavailable/i)
  expect(document.body).not.toHaveTextContent(/shop runs Postgres/i)
  noClearance()
  expect(briefs()).toEqual(choices)
  await tick(30000)
  expect(briefs()).toEqual([...choices, pinned])
  expect(version()).toHaveValue('19')
  expect(target()).toHaveValue('copy')
  expect(target()).toBeEnabled()
  expect(document.body).toHaveTextContent('original_database')
  noClearance()
})

it('keeps the comparison through a malformed member followed by a failed poll', async () => {
  const bad = inventory(shop, { ...copy, id: -1 })
  await open([bad, outage, initial], [...replies, { json: blocked }], true)
  await compare()
  for (let i = 0; i < 2; i++) {
    await tick(30000)
    expect(briefs()).toEqual(choices)
    noClearance()
  }
  await tick(30000)
  expect(briefs()).toEqual([...choices, pinned])
  expect(version()).toHaveValue('19')
  expect(target()).toHaveValue('copy')
  expect(document.body).toHaveTextContent('original_database')
  noClearance()
})

const sourceRow = { ...shop, database_id: 1, registration_key: 'a'.repeat(64) }
const copyRow = { ...copy, database_id: 2, registration_key: 'b'.repeat(64) }
const otherRow = { name: 'other', id: 0, database_id: 0, registration_key: 'c'.repeat(64) }
const registered = inventory(sourceRow, copyRow, otherRow)
const updated = { ...otherRow, registration_key: 'd'.repeat(64) }
const stable = inventory(copyRow, updated, sourceRow)
const replacements = [
  ['source', inventory(copyRow, updated, { ...sourceRow, registration_key: 'e'.repeat(64) })],
  ['comparison', inventory({ ...copyRow, registration_key: 'f'.repeat(64) }, updated, sourceRow)],
]

it.each(replacements)('rechecks a new %s registration with the same name and IDs',
  async (_, next) => {
    let finish
    const pending = new Promise(resolve => { finish = resolve })
    await open([stable, next], [...replies, () => pending], true, registered)
    await compare()
    await tick(30000)
    expect(briefs()).toEqual(choices)
    expect(document.body).toHaveTextContent(/the checks for shop found no blockers/i)
    expect(document.body).not.toHaveTextContent(/inventory unavailable/i)
    await tick(30000)
    noClearance()
    expect(briefs()).toEqual([...choices, pinned])
    expect(document.body).toHaveTextContent(/checking shop/i)
    await act(async () => { finish({ json: blocked }) })
    expect(version()).toHaveValue('19')
    expect(target()).toHaveValue('copy')
    expect(document.body).toHaveTextContent('original_database')
    await tick(30000)
    expect(briefs()).toEqual([...choices, pinned])
    expect(document.body).toHaveTextContent('original_database')
  })

it.each(replacements)('discards late clearance after the %s registration changes',
  async (_, next) => {
    let finish
    const pending = new Promise(resolve => { finish = resolve })
    const reports = [...versions, () => pending, { json: blocked }]
    await open([next], reports, true, stable)
    // Start the brief just before the fleet poll, well before the brief timeout.
    await tick(29000)
    await compare()
    const { signal } = fetch.mock.calls.find(([url]) => url === pinned)[1]
    expect(signal.aborted).toBe(false)
    await tick(1000)
    expect(signal.aborted).toBe(true)
    expect(briefs()).toEqual([...choices, pinned])
    expect(document.body).toHaveTextContent('original_database')
    await act(async () => { finish({ json: comparison }) })
    expect(document.body).toHaveTextContent('original_database')
    noClearance()
  })

it.each([
  ['source', inventory({ ...shop, id: 8 }, copy)],
  ['comparison', inventory(shop, { ...copy, id: 9 })],
])('requires fresh evidence when a successful fleet poll replaces the %s', async (_, next) => {
  let finish
  const pending = new Promise(resolve => { finish = resolve })
  const unrelated = inventory(copy, { name: 'other', id: 7 }, shop)
  await open([unrelated, next], [...replies, () => pending])
  await compare()
  await tick(30000)
  expect(briefs()).toEqual(choices)
  expect(target()).toHaveValue('copy')
  expect(document.body).toHaveTextContent(/the checks for shop found no blockers/i)
  await tick(30000)
  noClearance()
  expect(briefs()).toEqual([...choices, pinned])
  expect(briefs().at(-1)).toBe(pinned)
  expect(document.body).not.toHaveTextContent(/shop runs Postgres/i)
  await act(async () => { finish({ json: blocked }) })
  expect(target()).toHaveValue('copy')
  expect(version()).toHaveValue('19')
  expect(document.body).toHaveTextContent('original_database')
  await tick(30000)
  expect(briefs()).toEqual([...choices, pinned])
})

it('does not restore another source member’s evidence after a replacement check fails',
  async () => {
    const failed = { status: 503, json: { error: 'Member unavailable' } }
    const changed = inventory({ ...shop, id: 8 })
    const prior = { ...blocked, target_database: undefined }
    await open([changed], [{ json: prior }, failed, { json: default18 }])
    expect(document.body).toHaveTextContent('original_database')
    await tick(30000)
    expect(briefs()).toEqual([base, base])
    expect(document.body).toHaveTextContent('Member unavailable')
    expect(document.body).not.toHaveTextContent(/original_database|shop runs Postgres/i)
    noClearance()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await tick()
    expect(version()).toHaveValue('18')
    expect(document.body).not.toHaveTextContent('original_database')
  })

it('drops a pending comparison reply when its database is replaced under the same alias',
  async () => {
    let finish
    const pending = new Promise(resolve => { finish = resolve })
    await open([inventory(shop, { ...copy, id: 9 })],
      [...versions, () => pending, { json: comparison }])
    await compare()
    const firstRead = fetch.mock.calls.find(([url]) => url === pinned)
    expect(firstRead[1].signal.aborted).toBe(false)
    await tick(30000)
    expect(firstRead[1].signal.aborted).toBe(true)
    expect(briefs()).toEqual([...choices, pinned])
    await act(async () => { finish({ json: blocked }) })
    expect(document.body).not.toHaveTextContent('original_database')
    expect(document.body).toHaveTextContent(/the checks for shop found no blockers/i)
  })

it.each([
  [20, 19], [17, 19], [16, 19], [18, 38],
])('rejects an unselectable target %i with newest major %i', async (major, newest_major) => {
  const invalid = { ...clean, newest_major, target: { major } }
  await open([], [{ json: invalid }, { json: default18 }])
  expect(document.body).toHaveTextContent(/did not match/i)
  expect(screen.queryByLabelText('Target version')).toBeNull()
  expect(target()).toHaveValue('')
  expect(screen.queryByRole('heading', { name: 'What blocks it' })).toBeNull()
  noClearance()
  fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
  await tick()
  expect(version()).toHaveValue('18')
  expect(briefs()).toEqual([base, base])
})

it.each([
  [19, /runs the newest version/i],
  [20, /newer than pg_sage can assess/i],
])('withholds current-version claims for PG%i until inventory and the brief recover',
  async (major, message) => {
    const current = { ...clean, source: { major }, target: { major } }
    let finish
    const pending = new Promise(resolve => { finish = resolve })
    await open([outage, initial], [{ json: current }, () => pending])
    expect(document.body).toHaveTextContent(message)
    await tick(30000)
    expect(document.body).toHaveTextContent(/inventory unavailable/i)
    expect(document.body).not.toHaveTextContent(/shop runs Postgres/i)
    expect(document.body).not.toHaveTextContent(message)
    await tick(30000)
    expect(document.body).not.toHaveTextContent(message)
    await act(async () => { finish({ json: default18 }) })
    expect(version()).toHaveValue('18')
    expect(document.body).not.toHaveTextContent(message)
  })
