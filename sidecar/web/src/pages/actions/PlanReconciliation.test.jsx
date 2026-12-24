import { cleanup, render, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { PlanView } from './PlanView'
import { jsonResponse, proposedPlan, withStates } from './planTestData'

const earlier = 'This step did not run. Reconcile the earlier attempt for finding 11, ' +
  'then cancel this plan.'
function stop(reason, queue = 71) {
  return { state: 'halted', state_reason: `interrupted_unknown: ${reason}`, queue_id: queue }
}
async function open(steps, { canReview = true, database = 'orders' } = {}) {
  const detail = withStates(proposedPlan({ database, plan: { edges: [] } }), 'halted', steps)
  const fetch = vi.fn(async () => jsonResponse(detail))
  vi.stubGlobal('fetch', fetch)
  render(<PlanView id="7" database="orders" canReview={canReview} pollMs={0} />)
  await screen.findByTestId('plan-header')
  return fetch
}
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

it.each([true, false])('records a withheld attempt and the owner of recovery (%s)',
  async canReview => {
    const fetch = await open({ 1: stop(earlier) }, { canReview })
    const card = within(screen.getByTestId('plan-halted'))
    expect(card.getByText(/This step did not run/)).toHaveTextContent('finding 11')
    expect(screen.getByTestId('plan-halted')).not.toHaveTextContent('interrupted_unknown')
    expect(card.getByText(/Queue #71/i)).toHaveTextContent(/stage 1/i)
    expect(card.getByText(/database owner/i)).toHaveTextContent(/do not retry/i)
    expect(card.getByRole('link', { name: /Ledger for orders/ }))
      .toHaveAttribute('href', '#/ledger?database=orders')
    expect(screen.queryByRole('button', { name: 'Resume plan' })).toBeNull()
    expect(Boolean(screen.queryByRole('button', { name: 'Cancel plan' }))).toBe(canReview)
    expect(fetch.mock.calls.map(call => call[0])).toEqual(['/api/v1/plans/7?database=orders'])
  })

it('shows every uncertain stage and preserves a lost outcome without inventing a queue ID',
  async () => {
    await open({ 1: stop(earlier), 2: stop('acknowledgement lost', 2 ** 53) })
    const card = screen.getByTestId('plan-halted')
    expect(card).toHaveTextContent(/stage 1 .+queue #71/i)
    expect(card).toHaveTextContent(/stage 2 .+queue reference unavailable/i)
    expect(card).toHaveTextContent('acknowledgement lost')
    expect(card).toHaveTextContent(/absence.*does not prove/i)
    expect(card).not.toHaveTextContent('9007199254740992')
    expect(card).not.toHaveTextContent('Halted at stage')
    expect(screen.queryByRole('button', { name: 'Resume plan' })).toBeNull()
  })

it('keeps ordinary failures distinct from a lost outcome', async () => {
  await open({ 1: { state: 'failed', state_reason: 'permission denied' } })
  expect(screen.getByTestId('plan-halted')).toHaveTextContent('permission denied')
  expect(screen.queryByTestId('plan-reconciliation')).toBeNull()
  expect(screen.getByRole('button', { name: 'Resume plan' })).toBeEnabled()
})

it('does not link a mismatched database into a recovery workflow', async () => {
  await open({ 1: stop(earlier) }, { database: 'billing' })
  expect(screen.queryByTestId('plan-reconciliation')).toBeNull()
  expect(screen.getByTestId('plan-header')).toHaveTextContent(/could not verify/i)
  expect(screen.queryByText(/finding 11/)).toBeNull()
})
