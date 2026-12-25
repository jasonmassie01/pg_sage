import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { Handoff } from './Handoff'

// The on-screen explanatory copy depends only on these saved comparisons.
// Signed IDs, simultaneous history and SQL are covered at the API boundary.
function page(count, recent, ratio) {
  const handoff = {
    database: 'books', run_id: '2', task: 'none', change: 'held', owner: 'none',
    heading: 'No action due', detail: 'Below threshold',
    comparison: {
      prior_calls: '100', recent_calls: count, query_id: '123', ratio, doubled: ratio >= 2,
      prior_ms: 2, recent_ms: recent, volume_change_ms: (Number(count) - 100) * 2,
      time_change_ms: Number(count) * (recent - 2),
      from: '2026-12-21T00:00:00Z', to: '2026-12-21T02:00:00Z',
    },
  }
  const run = { handoff, run_id: 2, discovery: { query_id: '123' } }
  return <Handoff database="books" role="viewer" run={run} />
}

it('separates a large volume change from a real per-call regression', () => {
  const view = render(page('800', 3, 1.5))
  expect(screen.getByText(/8× as many calls/)).toBeVisible()
  expect(screen.getByText(/Below 2× per call/)).toBeVisible()
  view.rerender(page('50', 4, 2))
  expect(screen.getByText(/50% fewer calls/)).toBeVisible()
  expect(screen.getByText('Per-call regression')).toBeVisible()
  view.rerender(page('199', 3.9999, 1.99995))
  expect(screen.queryByText(/as many calls/)).toBeNull()
})

it('names a recorded zero without rounding a tiny positive duration down', () => {
  const view = render(page('100', 0, 0))
  expect(screen.getByText(/zero recorded/i)).toBeVisible()
  view.rerender(page('100', 0.00008, 0.00004))
  expect(screen.queryByText(/zero recorded/i)).toBeNull()
  expect(screen.getByText(/0.00008 ms/)).toBeVisible()
})

it('explicitly names an unrecorded watch deadline without guessing the time', () => {
  const bare = page('300', 4, 2)
  const { run } = bare.props
  Object.assign(run.handoff, { owner: 'pg_sage', task: 'observe', change: 'monitoring',
    action_id: '16', plan_id: '5', target: 'public.orders' })
  run.plan = { plan_id: 5, status: 'running', step_state: 'judging', revision: 'bound',
    plan_hash: 'x', action_id: 16 }
  run.discovery.pilot = { database: 'books', revision: 'bound',
    proposal: { target: 'public.orders' } }
  render(bare)
  expect(screen.getByText(/deadline unavailable/i)).toBeVisible()
  expect(screen.queryByText(/60 minutes/i)).toBeNull()
})
