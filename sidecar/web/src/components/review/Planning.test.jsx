import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { Handoff } from './Handoff'
import { volume } from './handoffText'

const query = '-1023'
const estimate = {
  revision: 'bound', state: 'verified', planned: 6, missed: 0,
  cost_reduction_pct: 37.25, size_bytes: '8388608', reason: 'PRIVATE',
}
const target = 'public.orders'
const pilot = {
  database: 'main', query_id: query, run_id: 3, advisory_only: true, status: 'proposed',
  revision: 'bound', proposal: { target },
}

function page(planner = estimate, delta = {}, task = 'review') {
  const run = {
    discovery: { query_id: query, pilot: { ...pilot, ...delta }, planner },
    run_id: 3, state: 'concluded',
    plan: { revision: 'bound', plan_hash: 'PRIVATE', plan_id: 1, status: 'proposed' },
    handoff: {
      owner: 'operator', task, change: 'pending', run_id: '3', database: 'main',
      heading: 'Review index', detail: 'Approval required.', target, plan_id: '1',
      comparison: {
        query_id: query, prior_ms: 1, recent_ms: 2.5, prior_calls: '2400', recent_calls: '100',
        ratio: 2.5, doubled: true, time_change_ms: 150, volume_change_ms: -2300,
        from: '2026-12-19T00:00:00Z', to: '2026-12-19T02:00:00Z',
      },
    },
  }
  return <Handoff database="main" run={run} role="viewer" />
}

const card = () => screen.getByRole('region', { name: 'Next step' })

// Read-only presentation. Concurrent approvals and real SQL are covered in the
// coordinator. A changed estimate cannot change the approval button or permissions.
it('shows weighted planner cost separately from actual added workload time', () => {
  render(page())
  expect(screen.getByText(/37.25% lower estimated planner cost/)).toBeVisible()
  expect(card()).toHaveTextContent(/6 planned queries/)
  expect(card()).toHaveTextContent('8 MiB')
  expect(card()).toHaveTextContent(/runtime.*unproven/i)
  expect(card()).not.toHaveTextContent('PRIVATE')
  expect(screen.getByText(/\+150 ms at recent volume/)).toBeVisible()
  expect(screen.getByText(/95.8% fewer calls/)).toBeVisible()
  expect(screen.queryByRole('button', { name: /approve/i })).toBeNull()
})

it('keeps partial counts and omits a benefit even if a percentage was saved', () => {
  const view = render(page({ ...estimate, state: 'unverified', missed: 2 }))
  expect(card()).toHaveTextContent(/6 planned.*2 unplanned/)
  expect(card()).not.toHaveTextContent('37.25')
  view.rerender(page(null))
  expect(screen.getByText(/no verified planner estimate/i)).toBeVisible()
  expect(card()).not.toHaveTextContent('MiB')
})

it.each([
  [{ revision: 'stale' }], [{ missed: 1 }], [{ planned: 0 }], [{ planned: '3' }],
  [{ cost_reduction_pct: -2 }], [{ cost_reduction_pct: 100.1 }], [{ size_bytes: '1.1' }],
  [{ size_bytes: '0' }], [{ size_bytes: 9007199254740992 }], [{ state: 'unknown' }],
  [{}, { query_id: '-1024' }], [{}, { run_id: 4 }], [{}, { advisory_only: false }],
  [{}, { status: 'observe' }], [{}, {}, 'refresh'],
])('withholds a malformed, stale or unrelated estimate %j', (delta, p, task) => {
  render(page({ ...estimate, ...delta }, p, task))
  expect(card()).not.toHaveTextContent(/37.25|MiB|PRIVATE/)
})

it.each([
  ['2400', '100', '95.8% fewer calls'],
  ['1000', '141', '85.9% fewer calls'],
  ['9223372036854775807', '10', '>99.9% fewer calls'],
  ['9223372036854775807', '4611686018427387904', ''],
  ['9223372036854775806', '4611686018427387903', '50% fewer calls'],
])('uses exact counts near boundaries %s → %s', (prior, recent, label) => {
  expect(volume({ prior_calls: prior, recent_calls: recent })).toBe(label)
})


it('identifies an aggregate at fixed volume and keeps volume effects separate', () => {
  const base = page()
  const view = render(base)
  expect(screen.getByText(/total from slower calls.*\+150 ms/i)).toBeVisible()
  expect(screen.getByText(/total from call count.*−2.3 s/i)).toBeVisible()
  expect(card()).not.toHaveTextContent(/per-call impact/i)
  const flat = page()
  Object.assign(flat.props.run.handoff.comparison, {
    ratio: 1, doubled: false, recent_ms: 1, time_change_ms: 0,
  })
  view.rerender(flat)
  expect(card()).not.toHaveTextContent(/total from slower/i)
  expect(screen.getByText(/total from call count.*−2.3 s/i)).toBeVisible()
})

it('offers the current review first when a pinned approval needs refreshing', () => {
  const stale = page(estimate, {}, 'refresh')
  stale.props.run.handoff.change = 'held'
  render(stale)
  expect(screen.getByRole('link', { name: 'Check latest evidence' }))
    .toHaveAttribute('href', '#/review?db=main')
  expect(screen.getByRole('link', { name: 'View plan #1' }))
    .not.toHaveClass('handoff-link')
})

it('identifies the reported failure time and avoids the time of a different stage', () => {
  const review = page(estimate, {}, 'inspect')
  const run = review.props.run
  delete run.plan
  delete run.handoff.plan_id
  run.state = 'failed'
  run.stages = [{ name: 'failure', state: 'failed', finished_at: '2026-12-18T11:00:00Z' }]
  const view = render(review)
  expect(screen.getByText(/failure recorded.*2026-12-18/i)).toBeVisible()
  run.stages[0].name = 'model'
  view.rerender(<Handoff database="main" run={run} />)
  expect(card()).not.toHaveTextContent(/failure recorded/i)
})
