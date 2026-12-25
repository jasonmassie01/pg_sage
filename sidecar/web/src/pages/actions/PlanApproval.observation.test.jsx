import { render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { PlanApproval } from './PlanApproval'
import { PlanView } from './PlanView'
import { PLAN_HASH, jsonResponse, proposedPlan, withStates } from './planTestData'

// In Observation mode the executor refuses every database change, so an
// approved stage cannot run. The Senior DBA walkthrough still lets a person
// record a decision there (scripts/senior-dba-demo/README.md, step 4), so the
// approval stays possible and says plainly what it does and does not do.
// No concurrent access tests: PlanApproval.test.jsx owns the in-flight guard.

const NOTE = /Approving records your decision only/

afterEach(() => vi.unstubAllGlobals())

describe('plan approval in Observation mode', () => {
  it('explains that approval records a decision and no stage changes the database', () => {
    render(<PlanApproval detail={proposedPlan()} database="orders" canReview observation
      onDecided={vi.fn()} onChanged={vi.fn()} />)
    const note = within(screen.getByTestId('plan-approval'))
      .getByTestId('plan-approval-observation')
    expect(note).toHaveTextContent(NOTE)
    expect(note).toHaveTextContent('Observation mode')
    expect(note).toHaveTextContent('fails without changing the database')
    expect(screen.getByRole('button', { name: 'Approve all 3 stages' })).toBeEnabled()
  })

  it('says nothing extra outside Observation mode or to a viewer', () => {
    const { rerender } = render(<PlanApproval detail={proposedPlan()} database="orders"
      canReview onDecided={vi.fn()} onChanged={vi.fn()} />)
    expect(screen.queryByText(NOTE)).toBeNull()
    rerender(<PlanApproval detail={proposedPlan()} database="orders" observation
      onDecided={vi.fn()} onChanged={vi.fn()} />)
    expect(screen.queryByText(NOTE)).toBeNull()
  })

  it.each([['observation', true], ['advisory', false], [null, false]])(
    'PlanView reads the mode of the plan database (%s)', async (mode, shown) => {
      vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(proposedPlan())))
      const modeForDatabase = vi.fn(db => (db === 'orders' ? mode : 'advisory'))
      render(<PlanView id="7" database="all" canReview pollMs={0}
        modeForDatabase={modeForDatabase} />)
      await screen.findByTestId('plan-approval')
      expect(Boolean(screen.queryByText(NOTE))).toBe(shown)
      expect(modeForDatabase).toHaveBeenCalledWith('orders')
    })

  // Reviewer P3: a stage approved on its own (step-by-step plan) in
  // Observation mode also fails in the executor, so it carries the same note.
  it.each([['observation', true], ['advisory', false]])(
    'a stage approval explains Observation mode (%s)', async (mode, shown) => {
      const base = proposedPlan()
      const stepMode = { ...withStates(base, 'approved', {}),
        approvals: [{ id: 42, plan_id: 7, mode: 'step', plan_hash: PLAN_HASH }],
        coverage: base.coverage.map(c => ({ ...c, covered: false })) }
      vi.stubGlobal('fetch', vi.fn(async url => (String(url).startsWith('/api/v1/plans/')
        ? jsonResponse(stepMode) : jsonResponse({}))))
      render(<PlanView id="7" database="orders" canReview pollMs={0}
        modeForDatabase={() => mode} />)
      const button = await screen.findByRole('button', { name: 'Approve stage 2' })
      expect(button).toBeEnabled()
      const stage = within(screen.getByTestId('plan-stage-2'))
      expect(Boolean(stage.queryByText(NOTE))).toBe(shown)
      expect(screen.queryByTestId('plan-approval')).toBeNull()
    })
})
