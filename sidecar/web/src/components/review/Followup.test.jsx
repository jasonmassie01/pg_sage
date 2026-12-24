import { fireEvent, render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { Handoff } from './Handoff'

const action = '9223372036854775806'
const query = '-9223372036854775808'
const peer = '9223372036854775807'
const db = 'orders + test'

function paired() {
  return {
    state: 'partial', detail: 'One query lacks a stable sample.',
    baseline_from: '2026-12-19T03:30:00Z', baseline_to: '2026-12-19T04:00:00Z',
    from: '2026-12-19T04:00:00Z', to: '2026-12-19T04:30:00Z',
    target: { before_ms: 6, after_ms: 0, before_calls: '190', after_calls: '280',
      before_samples: 25, after_samples: 27, change_pct: -100 },
    peers: { observed: 5, matched: 4, slower: 1, time_change_ms: -600, slower_ms: 45000,
      slowest: { query_id: peer, before_ms: 30, after_ms: 90, before_calls: '200',
        after_calls: '750', time_change_ms: 45000 } },
  }
}

function linked() {
  return {
    run_id: 9, state: 'concluded', discovery: { query_id: query, pilot: {
      database: db, revision: 'ok', proposal: { target: 'public.orders' } } },
    plan: { plan_id: 20, plan_hash: 'hash', revision: 'ok', action_id: Number(action),
      executed_at: '2026-12-19T04:00:00Z', action_outcome: 'success' },
    handoff: {
      database: db, run_id: '9', owner: 'operator', task: 'inspect', change: 'settled',
      detail: 'Inspect the slower peer.', heading: 'Check other queries',
      action_id: action, plan_id: '20', target: 'public.orders',
      comparison: { query_id: query, prior_ms: 2, recent_ms: 6, ratio: 3,
        prior_calls: '10', recent_calls: '80', time_change_ms: 320, volume_change_ms: 140,
        doubled: true, from: '2026-12-19T01:00:00Z', to: '2026-12-19T03:00:00Z' },
    },
    followup: { action_id: action, query_id: query, observation: paired() },
  }
}
const show = run => render(<Handoff run={run} database={db} role="viewer" />)
const result = () => screen.getByRole('region', { name: 'After the change' })

// The pure projection has no network traffic. API tests cover concurrent history
// and missing bindings. Switching records here checks that stale samples disappear.
describe('Follow-up evidence', () => {
  it('shows observed target, coverage gaps and a slower peer despite a negative net', () => {
    show(linked())
    expect(result()).toHaveTextContent(/6 ms → 0 ms/)
    expect(result()).toHaveTextContent('4 of 5')
    expect(result()).toHaveTextContent('1 slower')
    expect(result()).toHaveTextContent('30 ms → 90 ms')
    expect(result()).toHaveTextContent('+45 s')
    expect(result()).toHaveTextContent('−600 ms')
    expect(result()).toHaveTextContent('One query lacks')
    expect(result()).toHaveTextContent(/cannot establish cause/i)
    expect(result()).toHaveTextContent(/at least 30 seconds.+after a clean watch result/i)
    expect(result()).toHaveTextContent(/recovery rules remain separate/i)
    expect(within(result()).getByRole('link', { name: new RegExp(peer) })).toHaveAttribute(
      'href', '#/query?queryid=' + peer + '&database=orders+%2B+test')
    expect(result()).toHaveTextContent('25 → 27')
    expect(result()).toHaveTextContent('190 → 280')
    expect(screen.queryByRole('button', { name: /undo|approve/i })).toBeNull()
  })

  it('copies the measurements, exact IDs and limits with the handoff', async () => {
    const desc = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
    const writeText = vi.fn().mockResolvedValue()
    try {
      Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
      show(linked())
      fireEvent.click(screen.getByRole('button', { name: 'Copy handoff' }))
      expect(await screen.findByRole('status')).toHaveTextContent('Copied')
      const text = writeText.mock.calls[0][0]
      for (const term of [action, query, peer, '6 ms → 0 ms', '4 of 5', 'cannot establish cause']) {
        expect(text).toContain(term)
      }
    } finally {
      if (desc) Object.defineProperty(navigator, 'clipboard', desc)
      else delete navigator.clipboard
    }
  })

  it('keeps reversal separate with the original baseline and a scheduled finish', () => {
    const run = linked()
    run.followup.observation = { ...paired(), state: 'unavailable', target: null, peers: null,
      detail: 'Reversal interrupted the comparison.' }
    run.plan.rolled_back_at = '2026-12-19T04:10:00Z'
    run.plan.action_outcome = 'rolled_back'
    run.handoff.change = 'reverted'
    run.followup.recovery = { ...paired(), from: run.plan.rolled_back_at,
      to: '2026-12-19T04:40:00Z', state: 'waiting', target: null, peers: null,
      detail: 'Wait for a full window.' }
    show(run)
    expect(result()).toHaveTextContent('Reversal interrupted')
    expect(result()).toHaveTextContent(/After reversal/)
    expect(result()).toHaveTextContent('Wait for a full window')
    expect(result()).toHaveTextContent(/baseline/i)
    expect(result()).not.toHaveTextContent(/6 ms → 0 ms|recovery confirmed/i)
  })

  it('retains a specific history problem or target gap without inventing measurements', () => {
    const run = linked()
    delete run.followup.observation.target
    run.followup.observation.target_gap = 'Check for a reset.'
    const view = show(run)
    expect(result()).toHaveTextContent('Check for a reset')
    expect(result()).not.toHaveTextContent('6 ms → 0 ms')
    run.followup = { action_id: action, query_id: query, problem: 'History binding unavailable.' }
    view.rerender(<Handoff run={run} database={db} role="viewer" />)
    expect(result()).toHaveTextContent('History binding unavailable')
    expect(result()).not.toHaveTextContent(peer)
  })

  it.each([
    f => { f.query_id = '-9223372036854775807' },
    f => { f.action_id = peer },
    f => { f.observation.target.after_ms = -1 },
    f => { f.observation.peers.slowest.query_id = query },
    f => { f.observation.peers.matched = 6 },
    f => { f.observation.to = 'bad' },
    f => { f.observation.baseline_to = '2026-12-19T03:59:59Z' },
    f => { f.observation.state = 'waiting' },
  ])('blocks unbound or contradictory evidence %#', change => {
    const run = linked()
    change(run.followup)
    show(run)
    expect(result()).toHaveTextContent(/refresh/i)
    expect(result()).not.toHaveTextContent(/6 ms → 0 ms|30 ms → 90 ms/)
    expect(screen.getByRole('link', { name: /View plan/ })).toBeVisible()
  })
})
