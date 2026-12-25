import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { ReviewPlan } from './ReviewEvidence'

// The walkthrough compares the plan's state on Review with View plan. Both
// pages use the plan page's words (PLAN_STATUS and the stage states), never
// the raw enums. No concurrent access tests: a pure render of one plan.

const pilot = { revision: 'v1' }
const base = { revision: 'v1', plan_id: 81, plan_hash: 'digest' }
const view = plan => render(<ReviewPlan plan={{ ...base, ...plan }} pilot={pilot}
  database="orders" />)

describe('ReviewPlan status', () => {
  it.each([
    [{ status: 'proposed', step_state: 'pending' }, 'Awaiting approval · Not started'],
    [{ status: 'approved', step_state: 'queued' }, 'Approved · Queued'],
    [{ status: 'running', step_state: 'awaiting_approval' },
      'Running · Waiting for its own approval'],
    [{ status: 'cancelled', step_state: 'reverted' }, 'Cancelled · Reverted'],
    [{ status: 'rejected', step_state: 'pending' }, 'Rejected'],
    [{ status: 'proposed', step_state: 'pending', expired: true }, 'Change expired'],
  ])('uses the plan page labels for %j', (plan, text) => {
    view(plan)
    expect(screen.getByText(text, { exact: true })).toBeInTheDocument()
    expect(screen.queryByText(/awaiting human approval|\bpending\b|\bqueued\b/)).toBeNull()
  })

  it('keeps an unknown status or stage visible rather than blank', () => {
    view({ status: 'paused_by_x', step_state: 'odd_state' })
    expect(screen.getByText('paused_by_x · odd_state', { exact: true })).toBeInTheDocument()
  })
})
