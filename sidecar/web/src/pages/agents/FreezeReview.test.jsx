import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { AgentsPage } from '../AgentsPage'
import { FreezeBanner } from './FreezeBanner'
import { releaseBody, releaseFreeze, unfreezeAgent } from './agentsApi'
import {
  admin, bodiesOf, botFreeze, callsTo, coder, frozenBot, iso, operator, response, stubAPI,
} from './testStub'

// HTTP fixtures isolate browser decisions. Server races are exercised in agentguard.
const keyA = 'a'.repeat(64)
const keyB = 'b'.repeat(64)
const fleet = { ...botFreeze, scope: 'fleet', target: '', review_key: keyA }
const status = '/api/v1/agents/freezes'
const release = '/api/v1/agents/kill/release'
const lift = '/api/v1/agents/' + frozenBot.id + '/unfreeze'
const find = id => screen.findByTestId(id)
const get = id => screen.getByTestId(id)
const query = id => screen.queryByTestId(id)
const type = (id, value) => fireEvent.change(get(id), { target: { value } })
const click = id => fireEvent.click(get(id))
const vote = { request_id: 9, requested_by: 'other admin', requested_at: iso(-4),
  expires_at: iso(5) }
const page = (rows, truncated = false) => response(200, { freezes: rows, truncated })
const stale = () => response(409, { code: 'review_changed', error: 'Freeze changed' })

function banner(freeze, fresh = true) {
  const data = { items: [freeze], truncated: false }
  return <FreezeBanner freezes={{ data, fresh }} isAdmin onChanged={vi.fn()} />
}

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it.each([null, undefined, '', '0'.repeat(63), 'b'.repeat(65), 'F'.repeat(64), 'g'.repeat(64),
  'a'.repeat(63) + ' ', keyA + '\n', 4, { key: keyA }])(
  'requires an exact review key even when a caller bypasses a form %#', async key => {
    const mock = stubAPI()
    const row = { ...fleet, review_key: key }
    expect(releaseBody(row, 'done')).toBeNull()
    await expect(releaseFreeze({ scope: 'all', reason: 'done', review_key: key }))
      .rejects.toThrow(/refresh/i)
    await expect(unfreezeAgent(frozenBot.id, 'done', key)).rejects.toThrow(/refresh/i)
    expect(mock).not.toHaveBeenCalled()
  })

it('shows the target and a recovery action when a fleet row has no proof', async () => {
  const mock = stubAPI({ ['GET ' + status]: () => page([{ ...fleet, review_key: undefined }]) })
  render(<AgentsPage user={admin} />)
  expect(await find('agents-freeze-fleet')).toHaveTextContent('fleet incident')
  expect(query('agents-freeze-release-fleet')).toBeNull()
  expect(await find('agents-freeze-refresh-fleet')).toHaveTextContent(/refresh freeze/i)
  expect(bodiesOf(mock, 'POST', release)).toEqual([])
})

it('invalidates the old draft even when the target, id and displayed time did not change', () => {
  const mock = stubAPI()
  const view = render(banner(fleet))
  type('agents-freeze-reason-fleet', 'old reason')
  expect(get('agents-freeze-release-fleet')).toBeEnabled()
  view.rerender(banner({ ...fleet, review_key: keyB, pending_release: vote }))
  expect(get('agents-freeze-pending-fleet')).toHaveTextContent('other admin')
  expect(get('agents-freeze-reason-fleet')).toHaveValue('')
  expect(get('agents-freeze-release-fleet')).toBeDisabled()
  expect(mock).not.toHaveBeenCalled()
})

it('expires the draft at the pending deadline without sending a vote', () => {
  vi.useFakeTimers()
  const mock = stubAPI()
  const pending_release = { ...vote, expires_at: new Date(Date.now() + 500).toISOString() }
  render(banner({ ...fleet, pending_release }))
  type('agents-freeze-reason-fleet', 'before expiry')
  expect(get('agents-freeze-release-fleet')).toBeEnabled()
  act(() => vi.advanceTimersByTime(500))
  expect(query('agents-freeze-release-fleet')).toBeNull()
  expect(get('agents-freeze-refresh-fleet')).toBeVisible()
  expect(mock).not.toHaveBeenCalled()
})

it('refuses a stale vote, requires refresh and a new decision for a replacement', async () => {
  let row = fleet
  const mock = stubAPI({ ['GET ' + status]: () => page([row]), ['POST ' + release]: stale })
  render(<AgentsPage user={admin} />)
  await find('agents-freeze-reason-fleet')
  type('agents-freeze-reason-fleet', 'reviewed first incident')
  row = { ...fleet, review_key: keyB, reason: 'new incident' }
  click('agents-freeze-release-fleet')
  expect(await find('agents-freeze-error-fleet')).toHaveTextContent(/review_changed/)
  expect(query('agents-freeze-release-fleet')).toBeNull()
  expect(query('agents-freeze-result-fleet')).toBeNull()
  click('agents-freeze-refresh-fleet')
  expect(await find('agents-freeze-reason-fleet')).toHaveValue('')
  expect(get('agents-freeze-fleet')).toHaveTextContent('new incident')
  expect(get('agents-freeze-release-fleet')).toBeDisabled()
  expect(bodiesOf(mock, 'POST', release)).toEqual([
    { scope: 'all', reason: 'reviewed first incident', review_key: keyA },
  ])
  type('agents-freeze-reason-fleet', 'reviewed second incident')
  click('agents-freeze-release-fleet')
  await find('agents-freeze-error-fleet')
  expect(bodiesOf(mock, 'POST', release)[1]).toEqual({
    scope: 'all', reason: 'reviewed second incident', review_key: keyB,
  })
})

async function drawer(mock, user = admin) {
  render(<AgentsPage user={user} />)
  fireEvent.click(await find('agent-open-etl-bot'))
  await find('agent-unfreeze-note')
  return callsTo(mock, 'GET', status)
}

const principalRoute = (rows, truncated = false) => ({ url }) =>
  url.searchParams.size ? page(rows, truncated) : page([], true)

it.each([
  { rows: [] }, { rows: [fleet] }, { rows: [botFreeze, botFreeze] },
  { rows: [{ ...botFreeze, target: coder.id }] },
  { rows: [{ ...botFreeze, review_key: '' }] },
  { rows: [{ ...botFreeze, set_at: 'invalid' }] },
  { rows: [botFreeze], truncated: true },
  { rows: [{ ...botFreeze, pending_release: { ...vote, expires_at: iso(-2) } }] },
])('refuses missing, stale, truncated and unrelated principal records %#', async test => {
  const mock = stubAPI({ ['GET ' + status]: principalRoute(test.rows, test.truncated) })
  await drawer(mock)
  expect(await find('agent-unfreeze-refresh')).toBeVisible()
  expect(query('agent-unfreeze')).toBeNull()
  expect(bodiesOf(mock, 'POST', lift)).toEqual([])
})

it('requests the exact principal and leaves operators read-only', async () => {
  const mock = stubAPI()
  const reads = await drawer(mock, operator)
  expect(reads).toHaveLength(1)
  expect(query('agent-unfreeze')).toBeNull()
  expect(query('agent-unfreeze-reason')).toBeNull()
  expect(bodiesOf(mock, 'POST', lift)).toEqual([])
})

it('shows the exact principal, vote and issuer after a stale drawer refresh', async () => {
  let row = botFreeze
  const mock = stubAPI({
    ['GET ' + status]: args => principalRoute([row])(args),
    ['POST ' + lift]: stale,
  })
  await drawer(mock)
  const input = await find('agent-unfreeze-reason')
  const reads = callsTo(mock, 'GET', status)
  expect(reads[1][0]).toBe(status + '?scope=principal&target=' + frozenBot.id)
  expect(reads[1][1].cache).toBe('no-store')
  expect(input).toHaveAccessibleName(/etl-bot/)
  type('agent-unfreeze-reason', 'old evidence')
  row = { ...botFreeze, review_key: keyA, pending_release: vote, reason: 'new incident' }
  click('agent-unfreeze')
  expect(await find('agent-unfreeze-error')).toHaveTextContent('review_changed')
  expect(query('agent-unfreeze')).toBeNull()
  click('agent-unfreeze-refresh')
  expect(await find('agent-unfreeze-reason')).toHaveValue('')
  const evidence = get('agent-unfreeze-evidence')
  for (const expected of [frozenBot.id, 'etl-bot', 'oncall', 'new incident', 'other admin', '#9']) {
    expect(evidence).toHaveTextContent(expected)
  }
  expect(evidence).not.toHaveTextContent(keyA)
  expect(get('agent-unfreeze')).toBeDisabled()
  expect(bodiesOf(mock, 'POST', lift)).toEqual([{ reason: 'old evidence', review_key: keyB }])
  type('agent-unfreeze-reason', 'new evidence')
  click('agent-unfreeze')
  await waitFor(() => expect(bodiesOf(mock, 'POST', lift)[1]).toEqual({
    reason: 'new evidence', review_key: keyA,
  }))
})

it('requires a different review after a stale refresh repeats the rejected key', async () => {
  let row = fleet
  const mock = stubAPI({ ['GET ' + status]: () => page([row]), ['POST ' + release]: stale })
  render(<AgentsPage user={admin} />)
  await find('agents-freeze-reason-fleet')
  type('agents-freeze-reason-fleet', 'reviewed original')
  click('agents-freeze-release-fleet')
  await find('agents-freeze-error-fleet')
  click('agents-freeze-refresh-fleet')
  expect(await screen.findByText(/still shows the previous freeze/i)).toBeVisible()
  expect(query('agents-freeze-release-fleet')).toBeNull()
  row = { ...fleet, review_key: keyB, reason: 'replacement' }
  click('agents-freeze-refresh-fleet')
  expect(await find('agents-freeze-reason-fleet')).toHaveValue('')
  expect(bodiesOf(mock, 'POST', release)).toHaveLength(1)
})

it('rechecks the deadline when a suspended tab returns before its timer fires', () => {
  vi.useFakeTimers()
  const mock = stubAPI()
  render(banner({ ...fleet, pending_release: vote }))
  type('agents-freeze-reason-fleet', 'before expiry')
  vi.setSystemTime(new Date(Date.parse(vote.expires_at) + 5))
  fireEvent(document, new Event('visibilitychange'))
  expect(query('agents-freeze-release-fleet')).toBeNull()
  expect(get('agents-freeze-pending-fleet')).toHaveTextContent(/expired/i)
  expect(mock).not.toHaveBeenCalled()
})

it('sends nothing when a deadline passes before the browser can rerender', async () => {
  vi.useFakeTimers()
  const mock = stubAPI()
  render(banner({ ...fleet, pending_release: vote }))
  type('agents-freeze-reason-fleet', 'before expiry')
  vi.setSystemTime(new Date(Date.parse(vote.expires_at) + 5))
  await act(async () => click('agents-freeze-release-fleet'))
  expect(query('agents-freeze-release-fleet')).toBeNull()
  expect(mock).not.toHaveBeenCalled()
})

it('prevents two clicks and discards a late result for a replaced row', async () => {
  let settle
  const delayed = new Promise(resolve => { settle = resolve })
  const mock = stubAPI({ ['POST ' + release]: () => delayed })
  const view = render(banner(fleet))
  type('agents-freeze-reason-fleet', 'ready for vote')
  click('agents-freeze-release-fleet')
  click('agents-freeze-release-fleet')
  expect(bodiesOf(mock, 'POST', release)).toHaveLength(1)
  view.rerender(banner({ ...fleet, review_key: keyB }))
  await act(async () => settle(response(202, { pending: true, request_id: 5,
    requested_by: 'old administrator' })))
  expect(query('agents-freeze-result-fleet')).toBeNull()
  expect(get('agents-freeze-reason-fleet')).toHaveValue('')
  expect(get('agents-freeze-release-fleet')).toBeDisabled()
})

it('refreshes a failed targeted read without sending a vote', async () => {
  let missing = true
  const mock = stubAPI({ ['GET ' + status]: args =>
    principalRoute(missing ? [] : [botFreeze])(args) })
  await drawer(mock)
  await find('agent-unfreeze-refresh')
  missing = false
  click('agent-unfreeze-refresh')
  expect(await find('agent-unfreeze-reason')).toHaveValue('')
  expect(get('agent-unfreeze')).toBeDisabled()
  expect(bodiesOf(mock, 'POST', lift)).toEqual([])
})

it.each([
  { ...vote, request_id: -1 },
  { ...vote, requested_at: '' },
  { ...vote, requested_at: vote.expires_at },
  { ...vote, expires_at: '2099-02-30T11:00:00Z' },
  { ...vote, expires_at: '2099' },
])('blocks malformed pending evidence %#', async pending_release => {
  const row = { ...botFreeze, pending_release }
  const mock = stubAPI({ ['GET ' + status]: principalRoute([row]) })
  await drawer(mock)
  expect(await find('agent-unfreeze-refresh')).toBeVisible()
  expect(query('agent-unfreeze')).toBeNull()
  expect(bodiesOf(mock, 'POST', lift)).toEqual([])
})
