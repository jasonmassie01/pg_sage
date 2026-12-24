import { render, screen, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { DeepReview } from './DeepReview'

const maintenance = {
  state: 'resolved_since', observed_at: '2026-12-21T16:00:00Z',
  history_at: '2026-12-20T16:00:00Z', last_vacuum_at: '2026-12-21T14:00:00Z',
  threshold: 34, dead_rows: 0, automatic: true, active: false, waiting_for_lock: false,
}
function page(current, patch = {}) {
  const output = {
    topic: 'vacuum_debt', source: 'autovacuum.json', evidence: 'table/av/public.orders',
    state: 'rising', next: 'Check other rising tables.', current, ...patch,
  }
  const run = {
    state: 'concluded', run_id: 1, stages: [{ name: 'vacuum_debt', output, state: 'done' }],
    handoff: {
      database: 'sale', run_id: '1', change: 'held', owner: 'operator', task: 'inspect',
      heading: 'Inspect workload', detail: 'No proposal.', missing: 'Missing sample.',
    },
  }
  return <DeepReview run={run} database="sale" role="operator" />
}
const card = () => screen.getByRole('region', { name: 'Table maintenance' })

// Reports a recorded estimate only. The backend verifies table identity, epochs,
// admission under concurrency and actual signals on PostgreSQL 14 through 18.
it('qualifies one historical example without calling the whole database healthy', () => {
  render(page(maintenance))
  expect(card()).toBeVisible()
  expect(card()).toHaveTextContent('public.orders')
  expect(card()).toHaveTextContent(/vacuum recorded/i)
  expect(card()).toHaveTextContent(/0 estimated dead rows.*trigger 34/)
  expect(card()).toHaveTextContent('Check other rising tables.')
  expect(card()).not.toHaveTextContent(/all clear|healthy/i)
  expect(within(card()).queryByRole('button')).toBeNull()
})

it.each([
  ['active', true, false, /vacuum in progress/i],
  ['blocked', true, true, /waiting for a lock/i],
  ['current_pressure', false, false, /above the trigger/i],
  ['below_threshold', false, false, /cleanup unconfirmed/i],
])('names %s separately from cleanup', (state, active, waiting, expected) => {
  render(page({ ...maintenance, state, active, waiting_for_lock: waiting, automatic: false,
    dead_rows: state === 'below_threshold' ? 34 : 80 }, { next: '' }))
  expect(card()).toHaveTextContent(expected)
  expect(card()).toHaveTextContent(/routine autovacuum.*disabled/i)
  expect(card()).not.toHaveTextContent(/resolved/i)
})

it.each([
  { state: 'changed_epoch' }, { state: 'changed_identity' }, { state: 'private' },
  { state: 'unknown' }, { last_vacuum_at: null }, { last_vacuum_at: 'invalid' },
  { last_vacuum_at: '2026-12-18T15:00:00Z' }, { observed_at: null }, { dead_rows: 35 },
  { dead_rows: -1 }, { threshold: null }, { automatic: null },
])('blocks an unsupported all-clear when %j', patch => {
  render(page({ ...maintenance, ...patch }))
  expect(card()).toHaveTextContent(/unconfirmed/i)
  expect(card()).not.toHaveTextContent(/vacuum recorded|check other rising tables|private/i)
})

it('does not attribute a historical table to other evidence or infer a missing check', () => {
  const view = render(page(null))
  expect(screen.queryByRole('region', { name: 'Table maintenance' })).toBeNull()
  view.rerender(page(maintenance, { evidence: 'table/other' }))
  expect(screen.queryByRole('region', { name: 'Table maintenance' })).toBeNull()
  view.rerender(page(maintenance, { topic: 'index_retirement' }))
  expect(screen.queryByRole('region', { name: 'Table maintenance' })).toBeNull()
})
