import { render, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { jsonResponse, PLAN_HASH, proposedPlan } from './planTestData'
import { PlanView } from './PlanView'

// The stage description is read-only. The decision tests own races with another approval.
async function inspect(detail) {
  const writes = []
  vi.stubGlobal('fetch', vi.fn(async (url, init) => {
    if (init?.method === 'POST') writes.push(url)
    return jsonResponse(url.startsWith('/api/v1/outcomes') ? { rows: [] } : detail)
  }))
  render(<PlanView id="7" database="orders" canReview modeForDatabase={() => 'advisory'}
    pollMs={0} />)
  await screen.findByTestId('plan-view')
  expect(writes).toEqual([])
  return n => screen.getByTestId(`plan-stage-${n}`)
}

afterEach(() => vi.unstubAllGlobals())

it('follows the two parents of a join even when an ordinal runs backwards', async () => {
  const detail = proposedPlan({ plan: { edges: [{ from: 3, to: 1 }, { from: 2, to: 1 }] } })
  Object.assign(detail.plan.steps[2], { kind: 'operator', operator_command: 'Raise the limit' })
  detail.coverage[0].needs_own_approval = true
  const row = await inspect(detail)
  expect(row(1)).toHaveTextContent('Requires stages 2, 3 to be kept.')
  expect(row(1)).toHaveTextContent('Final stage.')
  expect(row(2)).toHaveTextContent('Stage 1 needs separate approval.')
  expect(row(2)).toHaveTextContent('also needs stage 3 (operator)')
  expect(row(2)).not.toHaveTextContent(/Stage 3 needs separate approval/i)
  expect(row(3)).toHaveTextContent('Stage 1 needs separate approval.')
  expect(row(3)).not.toHaveTextContent(/final stage|automatic/i)
})

it('separates a prior approval from a live plan grant and ignores a voided one', async () => {
  const detail = proposedPlan({ plan: { edges: [{ from: 1, to: 3 }, { from: 1, to: 2 }] } })
  detail.step_approvals = [
    { ordinal: 2, plan_hash: PLAN_HASH }, { ordinal: 3, plan_hash: PLAN_HASH, voided_at: 'then' },
  ]
  detail.coverage[2].needs_own_approval = true
  const row = await inspect(detail)
  expect(row(1)).toHaveTextContent('Stage 2 already has separate approval.')
  expect(row(1)).toHaveTextContent('Stage 3 needs separate approval.')
  expect(row(1)).not.toHaveTextContent(/plan approval|automatic/i)
  for (const n of [2, 3]) {
    expect(row(n)).toHaveTextContent('No other stage depends on this one.')
    expect(row(n)).not.toHaveTextContent(/final stage/i)
  }
})

it('distinguishes a read-only check, manual work and an already approved restricted step',
  async () => {
    const detail = proposedPlan()
    Object.assign(detail.plan.steps[0], { kind: 'check' })
    Object.assign(detail.plan.steps[1], { kind: 'operator', operator_command: 'Raise the limit' })
    Object.assign(detail.coverage[2], { covered: true, by: 'step', needs_own_approval: true })
    detail.plan.status = 'running'
    const row = await inspect(detail)
    expect(row(1)).toHaveTextContent('A failed or inconclusive check halts the plan.')
    expect(row(1)).toHaveTextContent('Stage 2 requires an operator.')
    expect(row(2)).toHaveTextContent('Stage 3 already has separate approval.')
    expect(row(2)).not.toHaveTextContent(/needs separate approval/i)
  })

it('shows no invented sequence for independent work', async () => {
  const row = await inspect(proposedPlan({ plan: { edges: null } }))
  for (const n of [1, 2, 3]) {
    expect(row(n)).toHaveTextContent('No other stage depends on this one.')
    expect(row(n)).not.toHaveTextContent(/final stage|next stage/i)
  }
})

it.each([
  ['self edge', [{ from: 1, to: 1 }]],
  ['foreign step', [{ from: 1, to: 4 }]],
  ['repeated edge', [{ from: 2, to: 3 }, { from: 2, to: 3 }]],
  ['cycle', [{ from: 3, to: 1 }, { from: 1, to: 2 }, { from: 2, to: 3 }]],
])('refuses to describe or approve inconsistent dependencies (%s)', async (_, edges) => {
  const row = await inspect(proposedPlan({ plan: { edges } }))
  expect(screen.getByRole('alert')).toHaveTextContent('Stage dependencies are inconsistent.')
  expect(screen.queryByRole('button', { name: /approve/i })).toBeNull()
  expect(row(1)).not.toHaveTextContent(/automatic|final stage|requires stage|pending work/i)
})

it('blocks a mismatched approval and keeps verified stage rules visible', async () => {
  const detail = proposedPlan()
  detail.coverage[1].step_id = 72
  Object.assign(detail.coverage[1], { covered: true, by: 'plan' })
  const row = await inspect(detail)
  expect(screen.getByRole('alert')).toHaveTextContent('Stage details or approval rules')
  expect(row(1)).not.toHaveTextContent('Stage 2 has plan approval.')
  expect(row(1)).toHaveTextContent('Approval rules for the next stage are unavailable.')
  expect(row(1)).toHaveTextContent('Verify for up to 60 minutes.')
})

it('distinguishes checking a setting from an unapproved database action', async () => {
  const detail = proposedPlan()
  Object.assign(detail.plan.steps[1], { kind: 'check', landing: { setting: 'jit', value: 'off' } })
  const row = await inspect(detail)
  expect(row(1)).toHaveTextContent('Stage 2 is a read-only check.')
  expect(row(2)).toHaveTextContent('Stage 3 has no approval yet.')
  expect(row(2)).toHaveTextContent('Requires jit to read off')
})

it('names a kept regression, a resumed failure and skipped work on a finished plan', async () => {
  const detail = proposedPlan()
  detail.plan.status = 'completed'
  const [a, b, c] = detail.plan.steps
  a.runtime = { state: 'kept', verdict: 'regressed' }
  b.runtime = { state: 'skipped', resumed_at: '2026-12-17T09:37:00Z', attempt: 1 }
  c.runtime = { state: 'skipped', state_reason: 'predecessor_skipped' }
  const row = await inspect(detail)
  const result = within(screen.getByTestId('plan-header')).getByTestId('plan-results')
  expect(result).toHaveTextContent('Kept despite regression · stage 1')
  expect(result).toHaveTextContent('Skipped · stages 2, 3')
  expect(result).toHaveTextContent('Resumed past · stage 2')
  expect(result).toHaveTextContent(/check .*database.*before retrying/i)
  expect(result).not.toHaveTextContent(/never started|all stages ran|verified improvement/i)
  expect(row(3)).toHaveTextContent(/a prerequisite was skipped/i)
})

it('separates kept outcomes, guarded reversal and missing evidence', async () => {
  const detail = proposedPlan()
  detail.plan.status = 'completed'
  const [a, b, c] = detail.plan.steps
  a.runtime = { state: 'kept', verdict: 'improved' }
  b.runtime = { state: 'reverted', verdict: 'regressed' }
  c.runtime = { state: 'kept', verdict: 'unverifiable' }
  await inspect(detail)
  const result = screen.getByTestId('plan-results')
  expect(result).toHaveTextContent('Kept with improvement · stage 1')
  expect(result).toHaveTextContent('Reverted · stage 2')
  expect(result).toHaveTextContent('Kept without a clear result · stage 3')
  expect(result).not.toHaveTextContent(/all stages ran|everything improved/i)
})

it('treats a kept check and an operator landing separately from improved SQL', async () => {
  const detail = proposedPlan()
  detail.plan.status = 'completed'
  const [a, b, c] = detail.plan.steps
  Object.assign(a, { kind: 'check', runtime: { state: 'kept', verdict: 'improved' } })
  Object.assign(b, { kind: 'operator', operator_command: 'Set the value',
    runtime: { state: 'kept' } })
  c.runtime = { state: 'kept', verdict: 'no_change' }
  await inspect(detail)
  const result = screen.getByTestId('plan-results')
  expect(result).toHaveTextContent('Check kept · stage 1')
  expect(result).toHaveTextContent('Operator step kept · stage 2')
  expect(result).toHaveTextContent('Kept with no change · stage 3')
  expect(result).not.toHaveTextContent(/improvement|ran successfully/i)
})

it.each(['', 'constructor', 'future'])('never approves an unrecognized state %j', async state => {
  const detail = proposedPlan()
  detail.plan.steps[1].runtime = { state }
  const row = await inspect(detail)
  expect(screen.queryByRole('button', { name: /approve/i })).toBeNull()
  expect(screen.getByRole('alert')).toHaveTextContent(/stage state/i)
  expect(row(2)).not.toHaveTextContent(/not started/i)
})

it('flags incomplete completion details without inventing the missing state', async () => {
  const detail = proposedPlan()
  detail.plan.status = 'completed'
  detail.plan.steps[0].runtime = { state: 'kept', verdict: 'inconclusive' }
  await inspect(detail)
  const result = screen.getByTestId('plan-results')
  expect(result).toHaveTextContent('Kept without a clear result · stage 1')
  expect(result).toHaveTextContent('Final state unclear · stages 2, 3')
  expect(result).toHaveTextContent(/check .*database/i)
})

it('surfaces only the recorded reason for the resumed stage, including an attempted change',
  async () => {
    const detail = proposedPlan()
    detail.plan.status = 'completed'
    const [a, b, c] = detail.plan.steps
    a.runtime = { state: 'kept', verdict: 'no_change', state_reason: 'other result' }
    b.runtime = { state: 'skipped', resumed_at: '2026-12-17T09:37:00Z', attempt: 1,
      state_reason: 'Resumed after the index lock failed' }
    c.runtime = { state: 'skipped', state_reason: 'predecessor_reverted' }
    const row = await inspect(detail)
    const result = screen.getByTestId('plan-results')
    expect(result).toHaveTextContent('Stage 2 record · Resumed after the index lock failed')
    expect(result).not.toHaveTextContent(/predecessor_reverted|other result/i)
    expect(row(3)).toHaveTextContent('A prerequisite was reverted.')
  })

it('keeps retry advice and the full reason available even for a very long error', async () => {
  const detail = proposedPlan()
  detail.plan.status = 'completed'
  const reason = 'x'.repeat(900) + 'details suppressed here'
  detail.plan.steps[0].runtime = { state: 'skipped', state_reason: reason,
    resumed_at: '2026-12-17T09:37:00Z' }
  const row = await inspect(detail)
  const result = screen.getByTestId('plan-results')
  expect(result).toHaveTextContent(/See stage 1 for the full reason/i)
  expect(result).not.toHaveTextContent('details suppressed here')
  expect(result).toHaveTextContent(/check.*before retrying/i)
  expect(row(1)).toHaveTextContent(reason)
})
