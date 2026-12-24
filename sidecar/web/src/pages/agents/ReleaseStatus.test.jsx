import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { AgentsPage } from '../AgentsPage'
import { freezeItems, releaseBody, releaseMessage, unfreezeMessage } from './agentsApi'
import { admin, bodiesOf, callsTo, frozenBot, iso, response, stubAPI } from './testStub'

// Only synthetic POSTs. Two browser contexts exercise the quorum separately.
const request = { applied: false, pending: true, request_id: 14, requested_by: 'oncall', quorum: 2 }
const fleet = { id: 7, scope: 'fleet', target: '', reason: 'incident', set_by: 'oncall',
  set_at: iso(-5), after_kill: true, review_key: 'f'.repeat(64) }
const releasePath = '/api/v1/agents/kill/release'
const freezePath = '/api/v1/agents/freezes'
const bot = '/api/v1/agents/' + frozenBot.id
const get = id => screen.getByTestId(id)
const type = (id, value) => fireEvent.change(get(id), { target: { value } })

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('distinguishes fleet release from lifting an agent freeze', () => {
  const msg = releaseMessage(request)
  expect(msg).toContain('A different admin')
  expect(msg).not.toMatch(/sponsor/i)
  expect(msg).toMatch(/individual agent freezes stay in place/i)
  expect(unfreezeMessage(request)).toMatch(/sponsor cannot be the second/i)
})

it.each([null, {}, { applied: 'false' }, { applied: false, pending: false },
  { ...request, applied: true }, { ...request, request_id: -1 }, { pending: true },
  { applied: true, pending: 'false' }, { applied: true, clusters: [null] }])(
  'does not claim release or unfreeze on an incomplete response %#', value => {
    expect(releaseMessage(value)).toMatch(/unconfirmed.+refresh/i)
    expect(unfreezeMessage(value)).toMatch(/unconfirmed.+refresh/i)
  })

it.each([{ scope: 'constructor' }, { scope: 'database', target: '' },
  { scope: 'database', target: '  ' }, { scope: 'fleet', target: 'orders' }])(
  'does not widen a malformed release request %#', row => {
    expect(freezeItems({ freezes: [row] })).toEqual([])
    expect(releaseBody(row, 'finished')).toBeNull()
  })

it('shows an ambiguous release as unconfirmed and avoids retrying the write', async () => {
  const calls = stubAPI({
    ['GET ' + freezePath]: () => response(200, { freezes: [fleet], truncated: false }),
    ['POST ' + releasePath]: () => response(202, {}),
  })
  render(<AgentsPage user={admin} />)
  await screen.findByTestId('agents-freeze-fleet')
  type('agents-freeze-reason-fleet', 'resolved')
  fireEvent.click(get('agents-freeze-release-fleet'))
  expect(await screen.findByTestId('agents-freeze-error-fleet')).toHaveTextContent(/unconfirmed/i)
  expect(screen.queryByTestId('agents-freeze-result-fleet')).toBeNull()
  fireEvent.click(get('agents-refresh'))
  await screen.findByTestId('agents-kill-open')
  expect(callsTo(calls, 'GET', freezePath)).toHaveLength(2)
  expect(bodiesOf(calls, 'POST', releasePath)).toEqual([
    { scope: 'all', reason: 'resolved', review_key: fleet.review_key },
  ])
})

it('clears earlier pending guidance on an inconclusive second response', async () => {
  let pending = true
  const calls = stubAPI({
    ['POST ' + bot + '/unfreeze']: () => response(202, pending ? request : { applied: false }),
  })
  render(<AgentsPage user={admin} />)
  fireEvent.click(await screen.findByTestId('agent-open-etl-bot'))
  await screen.findByTestId('agent-unfreeze')
  type('agent-unfreeze-reason', 'resolved')
  fireEvent.click(get('agent-unfreeze'))
  expect(await screen.findByTestId('agent-unfreeze-result')).toHaveTextContent('#14')
  pending = false
  type('agent-unfreeze-reason', 'recheck')
  fireEvent.click(get('agent-unfreeze'))
  expect(await screen.findByTestId('agent-unfreeze-error')).toHaveTextContent(/unconfirmed/i)
  expect(screen.queryByTestId('agent-unfreeze-result')).toBeNull()
  expect(get('agent-detail-status')).toHaveTextContent('frozen')
  expect(bodiesOf(calls, 'POST', bot + '/unfreeze')).toHaveLength(2)
})
