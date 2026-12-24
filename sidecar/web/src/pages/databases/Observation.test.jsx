import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { DiscoveredDatabases } from './DiscoveredDatabases'

const base = '/api/v1/databases/discovered'
const feed = base + '?view=coverage'
const pinned = feed + '&registration_id=18'
const id = '9007199254740993'
const reg = '18'
const source = {
  id: Number(id), id_text: id, source: 'agent', dbname: 'shop', database_id: 18,
  database_id_text: reg, owner: 'db-team', status: 'enrolled',
  expires_at: '2026-12-21T12:00:00Z', host: 'unrelated.example', port: 5432,
}
const current = {
  registration_id: reg, discovery_id: id, discovery_status: 'enrolled', tier: 'observe_only',
  enabled: true, name: 'staging-shop', dbname: 'shop', creator: 'branch-agent',
  owner: 'db-team', source: 'agent', set_name: 'branch-policy',
  registered_at: '2026-12-17T13:00:00Z', enrolled_at: '2026-12-17T13:01:00Z',
  first_graded_at: '2026-12-17T13:06:00Z', baseline_at: '2026-12-18T13:00:00Z',
  status: 'ok', swept_at: '2026-12-20T11:57:00Z', sweep_status: 'ok', overdue: false,
  coverage_pct: 100, limited: false, exposure_findings: 2, ttl_state: 'due',
  expires_at: '2026-12-21T12:00:00Z', ttl_review: true, urgency: 'high',
  reason: 'Check the grants with the owner.', next_action: 'review_exposure',
}
const snapshot = members => ({
  as_of: '2026-12-20T12:00:00Z', members, interval_seconds: 900, stale_after_seconds: 1800,
  partial: false, truncated: false,
})
const ok = json => new Response(JSON.stringify(json))
const failure = status => new Response(JSON.stringify({ error: 'private-sample' }), { status })
const view = (registrationID = '') => <DiscoveredDatabases registrationID={registrationID} />
const find = () => screen.findByTestId('discovered-table')
let list, coverage, reply, writes
beforeEach(() => {
  list = { discovered: [source], sources: [] }
  coverage = () => ok(snapshot([current]))
  reply = () => ok({ status: 'adopted' })
  writes = []
  vi.stubGlobal('fetch', vi.fn(async (url, init = {}) => {
    if (init.method === 'POST') {
      writes.push([url, init.body])
      return reply()
    }
    if (url === base) return ok(list)
    if (url.startsWith(feed)) return coverage(url)
    throw new Error('unexpected endpoint: ' + url)
  }))
})
afterEach(() => { vi.unstubAllGlobals() })

it('opens just the selected registration with its latest read and who created it', async () => {
  render(view(reg))
  const row = await find()
  expect(fetch.mock.calls.map(([url]) => url)).toEqual([pinned])
  for (const word of ['staging-shop', 'db-team', 'branch-agent', 'branch-policy',
    '2 exposure issues', '100%', 'Baseline', 'First grade', 'Extend 24h', 'Adopt']) {
    expect(row).toHaveTextContent(word)
  }
  expect(row).toHaveTextContent(/review exposed access/i)
  expect(row).toHaveTextContent(/expires/i)
  expect(row).not.toHaveTextContent(/not running|healthy|disabled/i)
  expect(row.querySelector('time[datetime="2026-12-20T11:57:00Z"]')).toBeTruthy()
  expect(writes).toEqual([])
})

it('distinguishes a single access issue from a fresh connection on refresh', async () => {
  coverage = () => ok(snapshot([{ ...current, exposure_findings: 1 }]))
  render(view(reg))
  const row = await find()
  expect(row).toHaveTextContent(/current 1 exposure issue\b/i)
  const summary = screen.getByText(/how visits, access checks and expiry work/i)
  fireEvent.click(summary)
  const guide = summary.closest('details')
  expect(guide).toHaveTextContent(/periodic read-only visits/i)
  expect(guide).toHaveTextContent(/refresh reads stored evidence.+never opens a connection/i)
  expect(guide).toHaveTextContent(/earlier access issues stay visible/i)
  expect(writes).toEqual([])
})

it('uses the exact discovery and registration IDs and shows a confirmed extension', async () => {
  const expires_at = '2026-12-22T12:00:00Z'
  reply = () => {
    coverage = () => ok(snapshot([{ ...current, ttl_state: 'active', expires_at }]))
    return ok({ expires_at })
  }
  render(view())
  const button = await screen.findByTestId('extend-' + id)
  fireEvent.click(button)
  fireEvent.click(button)
  await waitFor(() => expect(writes).toHaveLength(1))
  expect(writes[0]).toEqual([base + '/' + id + '/extend?registration_id=18', '{"hours":24}'])
  expect(await screen.findByText(/expiry extended/i)).toBeVisible()
  expect(fetch.mock.calls.filter(([url]) => url === feed)).toHaveLength(2)
  expect((await find()).querySelector('time[datetime="' + expires_at + '"]')).toBeTruthy()
})

it('does not retry or leave stale actions active on a 409', async () => {
  reply = () => failure(409)
  render(view(reg))
  fireEvent.click(await screen.findByTestId('adopt-' + id))
  expect(await screen.findByRole('alert')).toHaveTextContent(/registration changed/i)
  expect(writes).toEqual([[base + '/' + id + '/adopt?registration_id=18', undefined]])
  expect(screen.queryByRole('button', { name: /adopt|extend/i })).toBeNull()
  expect(screen.getByRole('button', { name: /refresh/i })).toBeVisible()
  expect(document.body).not.toHaveTextContent('private-sample')
})

it.each([404, 503])('shows the actual registration error for HTTP %i', async status => {
  coverage = () => failure(status)
  render(view(reg))
  expect(await screen.findByRole('alert')).toHaveTextContent(
    status === 404 ? /registration.+unavailable|no longer/i : /visit.+unavailable/i)
  expect(document.body).not.toHaveTextContent(/private-sample|nothing discovered|staging-shop/i)
  expect(fetch).toHaveBeenCalledTimes(1)
})

it.each(['0', '01', '-1', '2147483648', '1,2', ' ', '9.1', null])(
  'rejects an invalid pinned id %j before any read', async value => {
    render(view(value))
    expect(await screen.findByRole('alert')).toHaveTextContent(/invalid.+registration/i)
    expect(fetch).not.toHaveBeenCalled()
  })

it('discards a slow pinned read after navigating to another registration', async () => {
  const first = Promise.withResolvers()
  coverage = url => url === pinned ? first.promise : ok(snapshot([{ ...current,
    registration_id: '22', name: 'newly-opened', discovery_id: '981' }]))
  const page = render(view(reg))
  await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1))
  page.rerender(view('22'))
  expect(await find()).toHaveTextContent('newly-opened')
  await act(async () => first.resolve(ok(snapshot([current]))))
  expect(document.body).not.toHaveTextContent('staging-shop')
  expect(screen.queryByTestId('adopt-' + id)).toBeNull()
  expect(screen.getByTestId('adopt-981')).toBeEnabled()
})

it('withholds names and controls if a pinned response changes identity', async () => {
  coverage = () => ok(snapshot([{ ...current, registration_id: '19' }]))
  render(view(reg))
  expect(await screen.findByRole('alert')).toHaveTextContent(/registration/i)
  expect(document.body).not.toHaveTextContent('staging-shop')
  expect(screen.queryByTestId('adopt-' + id)).toBeNull()
})

it.each(['failed', 'stale', 'unreachable', 'unknown'])(
  'preserves a prior exposure without presenting a %s read as clean', async status => {
    coverage = () => ok(snapshot([{ ...current, status, exposure_findings: null,
      last_known_exposure_findings: 3, last_observed_at: '2026-12-19T08:00:00Z',
      limited: true, coverage_pct: undefined }]))
    render(view(reg))
    const row = await find()
    expect(row).toHaveTextContent(new RegExp(status, 'i'))
    expect(row).toHaveTextContent(/last known.+3 exposure issues/i)
    expect(row).toHaveTextContent(/current.+unknown/i)
    expect(row).not.toHaveTextContent(/0 exposure|clean|healthy/i)
  })

it('retains a fresh zero only when the exposure check is complete', async () => {
  coverage = () => ok(snapshot([{ ...current, exposure_findings: 0,
    next_action: 'review_ttl', reason: 'Expiry is due.', urgency: 'review' }]))
  render(view(reg))
  expect(await find()).toHaveTextContent('0 exposure issues')
  coverage = () => ok(snapshot([{ ...current, exposure_findings: 0,
    limited: true, coverage_pct: 33.333, next_action: 'check_coverage',
    reason: 'Incomplete check.', urgency: 'review' }]))
  fireEvent.click(screen.getByRole('button', { name: /refresh/i }))
  await waitFor(() => expect(screen.getByTestId('discovered-table'))
    .toHaveTextContent(/33.3%/))
  expect(screen.getByTestId('discovered-table')).not.toHaveTextContent('0 exposure')
  expect(screen.getByTestId('discovered-table')).toHaveTextContent(/unknown/i)
})

it.each(['disabled', 'identity_mismatch'])('withholds controls for %s', async status => {
  coverage = () => ok(snapshot([{ ...current, status, enabled: status !== 'disabled' }]))
  render(view(reg))
  const row = await find()
  expect(row).not.toHaveTextContent('2 exposure')
  expect(within(row).queryByRole('button', { name: /adopt|extend/i })).toBeNull()
})

it.each([
  { registration_id: '19' }, { discovery_id: '2' }, { discovery_status: 'adopted' },
  { source: 'other' }, { dbname: 'other' }, { enabled: false },
])('does not act on a contradictory list and visit read %j', async patch => {
  coverage = () => ok(snapshot([{ ...current, ...patch }]))
  render(view())
  const table = await find()
  expect(within(table).queryByRole('button', { name: /adopt|extend/i })).toBeNull()
  expect(document.body).toHaveTextContent(/verify|conflict|incomplete|unconfirmed/i)
  expect(writes).toEqual([])
})

it('shows discovery metadata without unsafe controls when visit data fails', async () => {
  coverage = () => failure(503)
  render(view())
  expect(await find()).toHaveTextContent('shop')
  expect(document.body).toHaveTextContent(/visit.+unavailable/i)
  expect(document.body).not.toHaveTextContent(/private-sample|no problems/i)
  expect(screen.queryByRole('button', { name: /adopt|extend/i })).toBeNull()
})

it('prevents a second submission after a lost extension receipt', async () => {
  reply = () => { throw new TypeError('private-sample') }
  render(view(reg))
  fireEvent.click(await screen.findByTestId('extend-' + id))
  expect(await screen.findByRole('alert')).toHaveTextContent(/unconfirmed|unknown|may have/i)
  expect(screen.queryByRole('button', { name: /adopt|extend/i })).toBeNull()
  expect(document.body).not.toHaveTextContent('private-sample')
  expect(writes).toHaveLength(1)
})

it('surfaces high urgency and searches across two thousand visits without member requests',
  async () => {
    list = { discovered: [], sources: [] }
    const many = Array.from({ length: 2000 }, (_, i) => ({ ...current,
      registration_id: String(100 + i), name: 'branch-' + i, discovery_id: undefined,
      discovery_status: undefined, exposure_findings: i === 1999 ? 2 : 0,
      next_action: i === 1999 ? 'review_exposure' : 'none',
      urgency: i === 1999 ? 'high' : 'none', ttl_state: 'none', ttl_review: false,
    }))
    coverage = () => ok(snapshot(many))
    render(view())
    const table = await find()
    expect(table).toHaveTextContent('branch-1999')
    expect(table).not.toHaveTextContent('branch-1499')
    expect(screen.getAllByTestId(/^registration-row-/).length).toBeLessThanOrEqual(50)
    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'branch-1499' } })
    expect(screen.getByTestId('registration-row-1599')).toHaveTextContent('branch-1499')
    expect(fetch.mock.calls.map(([url]) => url).sort()).toEqual([base, feed])
    expect(writes).toEqual([])
  })

it.each([
  { expires_at: '2026-02-31T12:00:00Z' }, { expires_at: 'invalid' },
  { expires_at: '2026-12-20T12:00:00Z' }, { status: 'extended' }, null, {},
])('requires an actual expiry in the receipt %j', async receipt => {
  reply = () => ok(receipt)
  render(view(reg))
  fireEvent.click(await screen.findByTestId('extend-' + id))
  expect(await screen.findByRole('alert')).toHaveTextContent(/unconfirmed|unknown|may have/i)
  expect(screen.queryByRole('button', { name: /adopt|extend/i })).toBeNull()
  expect(document.body).not.toHaveTextContent(/expiry extended/i)
  expect(writes).toHaveLength(1)
})

it.each(['discovery', 'source', 'registration'])(
  'never posts using a duplicated %s identity', async kind => {
    if (kind === 'source') list.discovered.push({ ...source })
    else coverage = () => ok(snapshot([current, { ...current,
      registration_id: kind === 'registration' ? reg : '19',
      discovery_id: kind === 'discovery' ? id : '112',
    }]))
    render(view())
    expect(await find()).toHaveTextContent(/conflict|unconfirmed|verify/i)
    expect(screen.queryByRole('button', { name: /adopt|extend/i })).toBeNull()
    expect(writes).toHaveLength(0)
  })

it.each([{ as_of: 'yesterday' }, { members: [null] }, { members: {} }])(
  'survives malformed coverage %j', async broken => {
    coverage = () => ok({ ...snapshot([current]), ...broken })
    render(view(reg))
    expect(await screen.findByRole('alert')).toHaveTextContent(/visit|registration/i)
    expect(document.body).not.toHaveTextContent('staging-shop')
    expect(writes).toHaveLength(0)
  })

it('does not remove the other 1,999 rows or reset search after extending a member', async () => {
  const shop = { ...current, name: 'shop-1999', urgency: 'none' }
  const many = Array.from({ length: 1999 }, (_, i) => ({ ...current,
    registration_id: String(100 + i), name: 'other-' + i, discovery_id: undefined,
    discovery_status: undefined, urgency: 'none', dbname: 'other',
  }))
  const expires_at = '2026-12-22T12:00:00Z'
  coverage = () => ok(snapshot([...many, shop]))
  reply = () => {
    coverage = () => ok(snapshot([...many, { ...shop, expires_at }]))
    return ok({ expires_at })
  }
  render(view())
  fireEvent.change(await screen.findByRole('searchbox'), { target: { value: 'shop-1999' } })
  fireEvent.click(screen.getByTestId('extend-' + id))
  expect(await screen.findByText(/expiry extended/i)).toBeVisible()
  await waitFor(() => expect(screen.getByRole('searchbox')).toHaveValue('shop-1999'))
  expect(screen.getByTestId('registration-row-18')).toHaveTextContent('shop-1999')
  fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'other-' } })
  expect(screen.getByRole('searchbox')).toHaveValue('other-')
  expect(document.body).toHaveTextContent('1999 records')
  expect(writes).toHaveLength(1)
})


it('keeps search across a real network delay and keeps controls off until the read returns',
  async () => {
    const delayed = Promise.withResolvers()
    const expires_at = '2026-12-22T12:00:00Z'
    reply = () => {
      coverage = () => delayed.promise
      return ok({ expires_at })
    }
    render(view())
    await find()
    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'shop' } })
    fireEvent.click(screen.getByTestId('extend-' + id))
    expect(await screen.findByText(/expiry extended/i)).toBeVisible()
    expect(screen.queryByTestId('extend-' + id)).toBeNull()
    await act(async () => delayed.resolve(ok(snapshot([{ ...current, expires_at }]))))
    expect((await find()).querySelector('time[datetime="' + expires_at + '"]')).toBeTruthy()
    expect(screen.getByRole('searchbox')).toHaveValue('shop')
    expect(writes).toHaveLength(1)
  })

it('does not offer the same extension while the latest read still shows the prior expiry',
  async () => {
    reply = () => ok({ expires_at: '2026-12-22T12:00:00Z' })
    render(view(reg))
    fireEvent.click(await screen.findByTestId('extend-' + id))
    expect(await screen.findByText(/expiry extended/i)).toBeVisible()
    await find()
    expect(screen.queryByTestId('extend-' + id)).toBeNull()
    expect(document.body).toHaveTextContent(/latest read.+verify/i)
    expect(writes).toHaveLength(1)
  })

it('withholds buttons when two source links point at the same registration', async () => {
  list.discovered.push({ ...source, id: 3, id_text: '3' })
  render(view())
  expect(await find()).toHaveTextContent(/verify.+registration/i)
  expect(screen.queryByRole('button', { name: /adopt|extend/i })).toBeNull()
  expect(writes).toHaveLength(0)
})
