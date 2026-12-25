import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { AgentsPage } from '../AgentsPage'
import { admin, callsTo, coder, frozenBot, iso, operator, response, stubAPI } from './testStub'

// All routes are local test doubles. A render and any number of retries must be GET only.
const list = 'GET /api/v1/agents'
const locks = list + '/freezes'
const sponsors = 'GET /api/v1/users'
const active = () => response(200, { items: [coder], next_cursor: '' })
const missing = () => response(503, { error: 'agent store unavailable' })
const absent = () => response(503, { code: 'unavailable', error: 'no control database' })
const fleet = { id: 7, scope: 'fleet', target: '', reason: 'incident', set_by: 'oncall',
  set_at: iso(-5), after_kill: true, review_key: 'f'.repeat(64) }
const held = () => response(200, { freezes: [fleet], truncated: false })
const before = () => response(500, { error: 'private connection details' })
const get = id => screen.getByTestId(id)
const query = id => screen.queryByTestId(id)
const find = id => screen.findByTestId(id)
const open = () => query('agents-kill-open')
const create = () => query('agent-create-form')
const refresh = () => fireEvent.click(screen.getByRole('button', { name: 'Refresh agent status' }))
const page = user => <AgentsPage user={user} databases={['orders', 'billing']} />
const mount = (routes = {}, user = admin) => {
  const calls = stubAPI(routes)
  const view = render(page(user))
  return { calls, view }
}
const readOnly = calls => {
  expect(calls.mock.calls.map(([, init]) => init?.method || 'GET').every(m => m === 'GET'))
    .toBe(true)
}

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  vi.useRealTimers()
})

it('does not offer administrative changes until their specific service answers', async () => {
  const roster = Promise.withResolvers()
  const switchRead = Promise.withResolvers()
  const { calls } = mount({ [list]: () => roster.promise, [locks]: () => switchRead.promise })
  expect(open()).toBeNull()
  expect(create()).toBeNull()
  expect(query('agents-empty')).toBeNull()
  expect(get('agents-page')).toHaveTextContent(/checking/i)
  await act(async () => switchRead.resolve(held()))
  expect(get('agents-freeze-fleet')).toHaveTextContent('incident')
  expect(open()).toBeEnabled()
  expect(create()).toBeNull()
  await act(async () => roster.resolve(active()))
  expect(get('agent-open-coder')).toBeEnabled()
  expect(create()).toBeVisible()
  readOnly(calls)
})

it('explains absent deployment prerequisites and recovers with a single read', async () => {
  let configured = false
  const { calls } = mount({ [list]: () => configured ? active() : missing(),
    [locks]: () => configured ? held() : absent() })
  await find('agents-error')
  expect(await find('agents-freezes-unavailable')).toHaveTextContent(/agents.control_database/)
  expect(get('agents-page')).toHaveTextContent(/at least one monitored database/i)
  const status = get('agents-freezes-unavailable')
  expect(status).toHaveTextContent(/sign-in database/i)
  expect(status).toHaveTextContent(/status unknown/i)
  expect(status).not.toHaveTextContent(/needs mode: meta/i)
  expect(get('agents-page')).toHaveTextContent(/fleet emergency stop/i)
  expect(open()).toBeNull()
  expect(create()).toBeNull()
  expect(query('agents-empty')).toBeNull()
  configured = true
  refresh()
  await find('agent-open-coder')
  await find('agents-freeze-fleet')
  expect(open()).toBeEnabled()
  expect(create()).toBeVisible()
  expect(query('agents-error')).toBeNull()
  expect(callsTo(calls, 'GET', '/api/v1/agents')).toHaveLength(2)
  expect(callsTo(calls, 'GET', '/api/v1/agents/freezes')).toHaveLength(2)
  readOnly(calls)
})

it('keeps a working identity store usable without promising freeze or access', async () => {
  const { calls } = mount({ [locks]: absent })
  await find('agents-freezes-unavailable')
  expect(open()).toBeNull()
  expect(create()).toBeVisible()
  expect(get('agents-page')).toHaveTextContent(/identity only/i)
  fireEvent.click(get('agent-open-coder'))
  await find('agent-detail-status')
  expect(query('agent-freeze')).toBeNull()
  expect(get('agent-detail')).toHaveTextContent(/freeze.+unavailable/i)
  fireEvent.click(get('agent-open-etl-bot'))
  await find('agent-detail-frozen-reason')
  expect(query('agent-unfreeze')).toBeNull()
  readOnly(calls)
})

it('keeps a confirmed switch usable when the directory fails and omits empty targets', async () => {
  const { calls } = mount({ [list]: missing, [locks]: held })
  await find('agents-error')
  expect(create()).toBeNull()
  expect(get('agents-freeze-fleet')).toHaveTextContent('incident')
  fireEvent.click(open())
  const chooser = get('agents-kill-scope')
  expect(within(chooser).queryByRole('option', { name: 'one agent' })).toBeNull()
  expect(within(chooser).getByRole('option', { name: 'one database' })).toBeVisible()
  expect(get('agents-kill-confirm')).toBeDisabled()
  readOnly(calls)
})

it('keeps emergency narrowing possible on an interrupted control read without stale releases',
  async () => {
    let interrupted = false
    const { calls } = mount({ [locks]: () => interrupted ? before() : held() })
    await find('agents-freeze-release-fleet')
    interrupted = true
    refresh()
    await find('agents-freezes-error')
    expect(get('agents-page')).toHaveTextContent(/last known/i)
    expect(get('agents-page')).not.toHaveTextContent(/private connection details/i)
    expect(query('agents-freeze-release-fleet')).toBeNull()
    expect(open()).toHaveTextContent(/attempt/i)
    fireEvent.click(open())
    expect(get('agents-kill-dialog')).toHaveTextContent(/unconfirmed|unknown/i)
    expect(get('agents-kill-confirm')).toBeDisabled()
    readOnly(calls)
  })

it.each([401, 403, 404])('never uses a %i response as authorization', async status => {
  let blocked = false
  const denied = () => response(status, { error: 'internal sensitive details' })
  const { calls } = mount({ [list]: () => blocked ? denied() : active(),
    [locks]: () => blocked ? denied() : held() })
  await find('agent-open-coder')
  await find('agents-freeze-fleet')
  blocked = true
  refresh()
  await find('agents-error')
  expect(get('agents-page')).not.toHaveTextContent(/sensitive|incident|coder/)
  expect(open()).toBeNull()
  expect(create()).toBeNull()
  expect(query('agents-freeze-release-fleet')).toBeNull()
  readOnly(calls)
})

it('does not request or retain the admin user directory for an operator', async () => {
  const { calls, view } = mount({ [locks]: absent }, operator)
  await find('agent-open-coder')
  expect(get('agent-sponsor-coder')).toHaveTextContent('user #5')
  expect(callsTo(calls, 'GET', '/api/v1/users')).toHaveLength(0)
  expect(get('agents-page')).toHaveTextContent(/ask an admin/i)
  view.rerender(page(admin))
  await find('agent-create-form')
  expect(get('agent-sponsor-coder')).toHaveTextContent('oncall@x.test')
  view.rerender(page(operator))
  expect(create()).toBeNull()
  expect(get('agents-page')).not.toHaveTextContent('oncall@x.test')
  await find('agent-open-coder')
  expect(callsTo(calls, 'GET', '/api/v1/users')).toHaveLength(1)
  readOnly(calls)
})

it('shows sponsor IDs and an actionable explanation when the admin directory fails', async () => {
  const { calls } = mount({ [sponsors]: before })
  await find('agent-open-coder')
  expect(get('agent-sponsor-coder')).toHaveTextContent('user #5')
  expect(get('agents-page')).toHaveTextContent(/sponsor.+unavailable/i)
  expect(open()).toBeEnabled()
  expect(create()).toBeNull()
  readOnly(calls)
})

it.each([[], [null], [{ ...admin, disabled: true }], [{ ...admin, id: -1 }],
  [{ ...admin, role: 'viewer' }]])('requires an eligible sponsor before Create %#',
  async users => {
    const { calls } = mount({ [sponsors]: () => response(200, { users }) })
    await find('agent-open-coder')
    expect(create()).toBeNull()
    expect(get('agents-page')).toHaveTextContent(/sponsor/i)
    expect(open()).toBeEnabled()
    readOnly(calls)
  })

it.each([null, {}, { items: [null] }, { items: [coder, coder] },
  { items: ['bad'] }, { items: [{ ...coder, id: 'wrong' }] },
  { items: [coder], next_cursor: 3 }, { items: [], next_cursor: 'repeat' }])(
  'rejects incomplete or ambiguous identity data %# without manufacturing an empty list',
  async data => {
    const { calls } = mount({ [list]: () => response(200, data) })
    await find('agents-error')
    expect(query('agents-empty')).toBeNull()
    expect(query('agent-open-coder')).toBeNull()
    expect(create()).toBeNull()
    expect(open()).toBeEnabled()
    readOnly(calls)
  })

it.each([{}, { freezes: null }, { freezes: [null] }, { freezes: [fleet, fleet] },
  { freezes: [fleet], truncated: 'no' }, { freezes: [{ ...fleet, scope: 'unknown' }] },
  { freezes: [{ ...fleet, scope: 'database', target: '' }] }])(
  'does not treat incomplete freeze reads as reliable %#', async data => {
    const { calls } = mount({ [locks]: () => response(200, data) })
    await find('agents-freezes-error')
    expect(query('agents-freeze-release-fleet')).toBeNull()
    expect(get('agent-open-coder')).toBeEnabled()
    expect(open()).toHaveTextContent(/attempt/i)
    readOnly(calls)
  })

it('reports a cap even with no fleet or database freezes in the returned portion', async () => {
  const row = { ...fleet, scope: 'principal', target: coder.id }
  const { calls } = mount({ [locks]: () => response(200, { freezes: [row], truncated: true }) })
  expect(await find('agents-freezes-truncated')).toHaveTextContent('200')
  expect(query('agents-freeze-release-fleet')).toBeNull()
  expect(open()).toBeEnabled()
  readOnly(calls)
})

it('marks a partial directory and keeps its first page after failure loading more', async () => {
  const { calls } = mount({ [list]: ({ url }) => url.searchParams.has('cursor')
    ? before() : response(200, { items: [coder], next_cursor: 'next' }) })
  await find('agents-more')
  expect(get('agents-page')).toHaveTextContent(/more agents/i)
  fireEvent.click(get('agents-more'))
  await find('agents-error')
  expect(get('agents-page')).toHaveTextContent(/last known|incomplete/i)
  expect(get('agent-row-coder')).toHaveTextContent('coder')
  expect(query('agents-empty')).toBeNull()
  readOnly(calls)
})

it('ignores a late page when refresh has replaced the list', async () => {
  const delayed = Promise.withResolvers()
  let reload = false
  const { calls } = mount({ [list]: ({ url }) => url.searchParams.has('cursor')
    ? delayed.promise : response(200, reload ? { items: [frozenBot], next_cursor: '' }
      : { items: [coder], next_cursor: 'next' }) })
  fireEvent.click(await find('agents-more'))
  reload = true
  refresh()
  await find('agent-open-etl-bot')
  await act(async () => delayed.resolve(response(200, { items: [coder], next_cursor: '' })))
  expect(query('agent-open-coder')).toBeNull()
  expect(query('agents-more')).toBeNull()
  readOnly(calls)
})

it('shows stale rows without presenting actions after interrupted refresh', async () => {
  let down = false
  const { calls } = mount({ [list]: () => down ? before() : active() })
  await find('agent-open-coder')
  down = true
  refresh()
  await find('agents-error')
  expect(get('agents-page')).toHaveTextContent(/last known/i)
  expect(get('agent-open-coder')).toBeDisabled()
  expect(create()).toBeNull()
  expect(open()).toBeEnabled()
  readOnly(calls)
})

it('offers no privileged reads or controls to viewers', () => {
  const { calls } = mount({}, { ...operator, role: 'viewer' })
  expect(query('agents-page')).toBeNull()
  expect(calls).not.toHaveBeenCalled()
})

it('rejects a mismatched identity before opening its controls', async () => {
  const { calls } = mount({ [list + '/' + coder.id]: () => response(200, frozenBot) })
  fireEvent.click(await find('agent-open-coder'))
  expect(await find('agent-detail-error')).toHaveTextContent(/confirm this identity/i)
  expect(query('agent-unfreeze')).toBeNull()
  expect(query('agent-grants-section')).toBeNull()
  readOnly(calls)
})

it('prevents a late successful read from overriding a timeout', async () => {
  const pending = Promise.withResolvers()
  vi.useFakeTimers()
  const { calls } = mount({ [list]: () => pending.promise })
  await act(async () => { await vi.advanceTimersByTimeAsync(30000) })
  expect(get('agents-error')).toHaveTextContent(/timed out/i)
  expect(open()).toBeEnabled()
  await act(async () => pending.resolve(active()))
  expect(query('agent-open-coder')).toBeNull()
  readOnly(calls)
})
