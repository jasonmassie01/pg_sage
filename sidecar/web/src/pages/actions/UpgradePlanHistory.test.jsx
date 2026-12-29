import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { PlanView } from './PlanView'
import { jsonResponse, planStep, proposedPlan } from './planTestData'

// The separate Go fixtures exercise the server transition and its event.
// This isolated renderer never sends a decision or connects to a database.
const sql = 'ANALYZE public.orders'

function mount(status, origin = 'generator', originRef = 'post_upgrade:orders:190002') {
  const step = planStep(70, 1, '', { action_type: 'analyze_table', proposed_sql: sql,
    expected_source: 'none', rollback_sql: '', metric: 'time_per_call' })
  const detail = proposedPlan({ steps: [step], plan: {
    origin, origin_ref: originRef, status, goal: 'Refresh planner statistics after upgrade',
  } })
  const handler = vi.fn(async () => jsonResponse(detail))
  vi.stubGlobal('fetch', handler)
  render(<PlanView id="7" database="orders" canReview pollMs={0} />)
  return handler
}

afterEach(() => vi.unstubAllGlobals())

it('keeps old upgrade SQL in history and gives a next step instead of approval', async () => {
  const requests = mount('voided')
  const banner = await screen.findByTestId('plan-voided')
  expect(banner).toHaveTextContent(/check the upgraded database again/i)
  expect(screen.queryByTestId('plan-approval')).toBeNull()
  const earlier = screen.getByTestId('plan-stage-sql-1')
  expect(earlier).not.toBeVisible()
  fireEvent.click(screen.getByText('View original stages'))
  expect(earlier).toBeVisible()
  expect(earlier).toHaveTextContent(sql)
  expect(screen.queryByRole('button', { name: /approve/i })).toBeNull()
  expect(requests.mock.calls.every(([, options]) => options?.method !== 'POST')).toBe(true)
})

it.each([
  ['proposed', 'generator', 'post_upgrade:orders:190002'],
  ['voided', 'person', 'post_upgrade:orders:190002'],
  ['voided', 'generator', 'post_upgrade:other:190002'],
  ['voided', 'generator', null],
])('keeps ordinary stages visible for %s, %s, %s', async (state, source, ref) => {
  mount(state, source, ref)
  expect(await screen.findByTestId('plan-stage-sql-1')).toBeVisible()
  expect(screen.queryByText('View original stages')).toBeNull()
})
