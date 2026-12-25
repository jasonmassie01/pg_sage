import { render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { PlanView } from './PlanView'
import { jsonResponse, proposedPlan, reviewProposal } from './planTestData'
import { formatTime } from '../../lib/time'

// W-04: the plan page never said when a review plan's approval closes, so a
// walkthrough that came back later found it voided. GET /api/v1/plans/{id}
// carries plan.evidence_expires_at for a review plan. No concurrent access
// tests: one plan read per render.

const pilot = { origin: 'generator', origin_ref: 'review-pilot:8' }
const FUTURE = '2099-12-17T15:12:00Z'

afterEach(() => vi.unstubAllGlobals())

async function header(plan, status = 'proposed') {
  const detail = plan.origin_ref
    ? reviewProposal({ ...plan, status }) : proposedPlan({ plan: { ...plan, status } })
  vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(detail)))
  render(<PlanView id="7" database="orders" pollMs={0} />)
  return screen.findByTestId('plan-header')
}

describe('plan approval window', () => {
  it('says when a pending review plan approval closes', async () => {
    const head = await header({ ...pilot, evidence_expires_at: FUTURE })
    expect(head).toHaveTextContent(`Approval closes ${formatTime(FUTURE)} at the latest`)
    expect(head).toHaveTextContent(/issue clears/i)
    expect(head).toHaveTextContent(/checks the evidence again/i)
    expect(head.querySelector('time')).toHaveAttribute('datetime', FUTURE)
  })

  it.each([
    ['the field is absent', pilot, 'proposed'],
    ['the plan is no longer pending', { ...pilot, evidence_expires_at: FUTURE }, 'approved'],
    ['the plan is not a review plan', { evidence_expires_at: FUTURE }, 'proposed'],
    ['the time is unreadable', { ...pilot, evidence_expires_at: 'soon' }, 'proposed'],
  ])('renders nothing when %s', async (_, plan, status) => {
    const head = await header(plan, status)
    expect(head).not.toHaveTextContent(/Approval clos/)
  })
})
