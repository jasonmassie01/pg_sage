import { render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { PlanStageRow } from './PlanStageRow'
import { planStep } from './planTestData'

// The outcome ledger lists executed changes that cite an evidence id. A stage
// that has not run has no such change, so a ledger link would always open an
// empty page. No concurrent access tests: a pure render of one stage.

function row(runtime) {
  const step = planStep(70, 1, 'idx_a', { evidence_ids: ['schema/table/public.orders'],
    runtime })
  render(<ul><PlanStageRow step={step} edges={[]} next={null} /></ul>)
  return screen.getByTestId('plan-stage-1')
}

describe('PlanStageRow evidence', () => {
  it.each([undefined, { state: 'pending' }, { state: 'queued' }])(
    'shows the evidence of a stage that has not run without a ledger link (%j)', runtime => {
      const el = row(runtime)
      expect(el).toHaveTextContent('public.orders')
      expect(within(el).queryByRole('link', { name: /public\.orders/ })).toBeNull()
      expect(el.querySelector('a[href^="#/ledger"]')).toBeNull()
    })

  it('links the evidence of a stage that ran to the changes citing it', () => {
    const el = row({ state: 'kept', action_log_id: 9 })
    const link = within(el).getByRole('link', { name: /public\.orders/ })
    expect(link).toHaveAttribute('href', '#/ledger?evidence=schema%2Ftable%2Fpublic.orders')
  })
})
