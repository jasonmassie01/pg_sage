import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { DeepReview } from './DeepReview'
import { summary } from './handoffText'

const database = 'preview'
const comparison = {
  query_id: '-42', prior_ms: 1, recent_ms: 3, prior_calls: '12', recent_calls: '50',
  ratio: 3, doubled: true, time_change_ms: 100, volume_change_ms: 38,
  from: '2026-12-19T00:00:00Z', to: '2026-12-19T02:00:00Z',
  check: 'Check the historical plan.',
}
const handoff = {
  owner: 'pg_sage', task: 'observe', change: 'monitoring', run_id: '91', database,
  plan_id: '101', target: 'public.jobs', heading: 'Wait for the results',
  detail: 'No action due while pg_sage watches.', comparison, action_id: '110',
  check_label: 'Watch deadline', check_at: '2026-12-19T02:17:00Z',
  columns: ['tenant', 'ts'],
}
const pilot = {
  revision: 'bound', database, status: 'proposed', advisory_only: true,
  proposal: { target: 'public.jobs', sql: 'UNCONFIRMED SQL' },
}
const run = {
  run_id: 91, state: 'concluded', handoff,
  discovery: { query_id: '-42', pilot },
  plan: { plan_id: 101, plan_hash: 'digest', revision: 'bound', action_id: 110,
    status: 'running', step_state: 'executed' },
}
const card = () => screen.getByRole('region', { name: 'Next step' })

// Read-only rendering. Async clipboard/replacement are tested in Handoff.test.jsx.
it('identifies pre-change numbers and leaves automatic work with the service', () => {
  render(<DeepReview database={database} run={run} role="operator" />)
  expect(card()).toHaveTextContent(/before the change/i)
  expect(card()).toHaveTextContent(/automatic/i)
  expect(card()).toHaveTextContent('Watch deadline')
  expect(card()).toHaveTextContent('tenant, ts')
  expect(card()).not.toHaveTextContent(comparison.check)
  const copied = summary(handoff)
  expect(copied).toContain('tenant, ts')
  expect(copied).toContain('Action #110')
  expect(copied).not.toContain('UNCONFIRMED SQL')
  expect(copied).not.toContain(comparison.check)
})

it('only shows the reconcile instruction on an unconfirmed plan revision', () => {
  const bad = {
    ...run, plan: { ...run.plan, revision: 'old' },
    handoff: { ...handoff, plan_id: undefined, action_id: undefined, target: undefined,
      columns: undefined, owner: 'operator', change: 'unknown', task: 'inspect',
      heading: 'Reconcile the change record', detail: 'Inspect the scoped plan.' },
  }
  render(<DeepReview database={database} run={bad} role="admin" />)
  expect(card()).toHaveTextContent('Reconcile')
  expect(screen.queryByText('UNCONFIRMED SQL')).toBeNull()
  expect(screen.queryByRole('link', { name: /view plan/i })).toBeNull()
})

it('does not show advice from a stale database in expandable details', () => {
  const stale = {
    ...run, plan: null,
    discovery: { ...run.discovery, pilot: { ...pilot, database: 'old_database' } },
    handoff: { ...handoff, plan_id: undefined, action_id: undefined, target: undefined,
      columns: undefined, owner: 'operator', task: 'inspect', change: 'held',
      heading: 'Inspect missing evidence' },
  }
  render(<DeepReview database={database} run={stale} role="operator" />)
  expect(screen.queryByText('UNCONFIRMED SQL')).toBeNull()
  expect(screen.queryByText('No changes submitted.')).toBeNull()
})

it('does not print a rounded mean that contradicts the threshold', () => {
  const below = { ...comparison, ratio: 1.99999, recent_ms: 1.99999, doubled: false }
  const held = {
    ...run, plan: null, discovery: { query_id: '-42', ratio: below.ratio },
    handoff: { ...handoff, plan_id: undefined, action_id: undefined, target: undefined,
      columns: undefined, owner: 'none', task: 'none', change: 'held',
      comparison: below, heading: 'No action due' },
  }
  render(<DeepReview database={database} run={held} />)
  expect(card()).toHaveTextContent('1.99999 ms')
  expect(screen.queryByText(/2\.00× baseline/)).toBeNull()
  expect(card()).not.toHaveTextContent(comparison.check)
})
