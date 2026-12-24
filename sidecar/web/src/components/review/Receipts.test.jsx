import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { ReviewEvidence, ReviewPlan } from './ReviewEvidence'

const experiment = output => <ReviewEvidence run={{
  stages: [{ name: 'experiment', state: 'partial', output }],
}} />

// A summary of one response only. The backend exercises cancellation and concurrency.
it('distinguishes a preflight refusal from an uncertain clone or completed cleanup', () => {
  const proposal = { set: { sql: 'PRIVATE DRAFT' } }
  const { rerender } = render(experiment({ cleaned: false, clone_state: 'not_started',
    reason: 'Snapshot too old', proposal }))
  expect(screen.getByText(/clone experiment · not started/i)).toBeVisible()
  expect(screen.queryByText(/cleanup unconfirmed|cost unknown|PRIVATE DRAFT/i)).toBeNull()
  rerender(experiment({ clone_state: 'check_receipt', cleaned: false, proposal,
    receipt_id: Number('9223372036854775807'), receipt_id_text: '9223372036854775807' }))
  expect(screen.getByText(/cleanup unconfirmed/i)).toBeVisible()
  expect(screen.getByText(/receipt #9223372036854775807/i)).toBeInTheDocument()
  expect(screen.queryByText(/PRIVATE DRAFT/)).toBeNull()
  rerender(experiment({ clone_state: 'check_receipt', cleaned: true, proposal }))
  expect(screen.queryByText(/PRIVATE DRAFT/)).toBeNull()
  rerender(experiment({ clone_state: 'cleaned', cleaned: true, proposal }))
  expect(screen.getByText(/cleaned up/)).toBeVisible()
  expect(screen.getByText(/PRIVATE DRAFT/)).toBeInTheDocument()
})

it('shows the later action first, preserving an older verdict as historical', () => {
  const receipt = outcome => <ReviewPlan database="billing"
    brief={{ plan_id: '18', action_id: '9007199254740999' }}
    pilot={{ revision: 'a' }} plan={{
      plan_id: 18, revision: 'a', plan_hash: 'HASH', action_id: Number('9007199254740999'),
      step_state: 'kept', status: 'completed', verdict: 'improved', action_outcome: outcome,
      recovery: 'prior rule', rolled_back_at: '2026-12-19T11:42:00Z',
    }} />
  const { rerender, container } = render(receipt('rolled_back'))
  expect(container.firstChild.firstChild).toHaveTextContent(/reversal recorded/i)
  expect(screen.getByText(/earlier watch.*improved/i)).toBeInTheDocument()
  expect(screen.getByText('Action #9007199254740999')).toBeInTheDocument()
  rerender(receipt('rolling_back'))
  expect(container.firstChild.firstChild).toHaveTextContent(/reversal in progress/i)
  expect(screen.queryByText(/reversal recorded/i)).toBeNull()
  rerender(receipt('rollback_failed'))
  expect(container.firstChild.firstChild).toHaveTextContent(/reversal failed/i)
  expect(screen.queryByText(/reversal recorded/i)).toBeNull()
})

it('never rounds a historical receipt into a linkable identifier', () => {
  render(experiment({ cleaned: true, receipt_id: Number('9223372036854775807') }))
  expect(screen.queryByText(/9223372036854776000/)).toBeNull()
  expect(screen.getByText(/exact receipt number unavailable/i)).toBeInTheDocument()
})
