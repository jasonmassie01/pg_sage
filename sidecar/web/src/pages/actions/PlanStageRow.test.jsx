import { fireEvent, render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { PlanStageRow } from './PlanStageRow'
import { planStep } from './planTestData'

// ux-03: one stage of a plan. No concurrent access tests here: the row
// sends nothing itself; PlanApproval.test.jsx owns the busy state.

function row(props) {
  render(<ul><PlanStageRow edges={[]} next={null} {...props} /></ul>)
  return screen.getByTestId(`plan-stage-${props.step.ordinal}`)
}

describe('PlanStageRow', () => {
  it('shows status, evidence links, exact SQL, effect, tier, gate and rollback', () => {
    const step = planStep(70, 1, 'idx_a', { evidence_ids: ['ev-1', 'ev 2'],
      expected_pct: 30, runtime: { state: 'kept', verdict: 'improved', action_log_id: 9 } })
    const el = row({ step, edges: [{ from: 1, to: 2 }, { from: 2, to: 3 }],
      next: [{ ordinal: 2, kind: 'action', rule: { covered: true, by: 'plan' } }],
      outcome: { action_id: 9, verdict: 'improved', tier: 'clone',
        measured: { metric: 'blocks_per_call', change_pct: -31 } } })
    expect(el).toHaveTextContent('Stage 1')
    expect(within(el).getByTestId('plan-stage-status-1')).toHaveTextContent('Verified: kept')
    const links = within(el).getAllByRole('link', { name: /^ev/ })
    expect(links.map(a => a.getAttribute('href')))
      .toEqual(['#/ledger?evidence=ev-1', '#/ledger?evidence=ev+2'])
    expect(within(el).getByTestId('plan-stage-sql-1').tagName).toBe('PRE')
    expect(within(el).getByTestId('plan-stage-sql-1'))
      .toHaveTextContent('CREATE INDEX CONCURRENTLY idx_a ON public.orders (customer_id)')
    expect(el).toHaveTextContent('Expected: blocks per call down 30%')
    expect(el).toHaveTextContent('Tested on a clone')
    expect(el).toHaveTextContent('Measured: blocks per call -31%')
    expect(el).toHaveTextContent('Decision: Improved')
    expect(el).toHaveTextContent(/Gate: Verify for up to 60 minutes/)
    expect(el).toHaveTextContent('Stage 2 has plan approval.')
    expect(el).not.toHaveTextContent(/automatic|also reverts/i)
    expect(within(el).getByTestId('plan-stage-rollback-1'))
      .toHaveTextContent('DROP INDEX CONCURRENTLY public.idx_a')
    expect(el).toHaveTextContent(
      'Pending work in stages 2, 3 cannot run if this change is reverted.')
  })

  it('renders SQL with </script> as text inside <pre>', () => {
    const sql = "SELECT '</script><script>window.hacked=1</script>'"
    const el = row({ step: planStep(70, 1, 'x', { proposed_sql: sql }) })
    const pre = within(el).getByTestId('plan-stage-sql-1')
    expect(pre.textContent).toBe(sql)
    expect(pre.querySelector('script')).toBeNull()
    expect(window.hacked).toBeUndefined()
  })

  it('says not measured yet before a ledger row exists, and no verdict', () => {
    const el = row({ step: planStep(70, 1, 'idx_a') })
    expect(el).toHaveTextContent('Measured: not measured yet')
    expect(el).not.toHaveTextContent('Verdict:')
    expect(el).toHaveTextContent('Tested on plans only')
    expect(el).not.toHaveTextContent('also reverts')
  })

  it('shows an operator stage as You run this, with no rollback button', () => {
    const step = planStep(80, 2, 'x', { kind: 'operator', action_type: undefined,
      proposed_sql: undefined, rollback_sql: undefined, metric: 'readback',
      expected_direction: 'none', expected_source: 'none',
      operator_command: 'gcloud sql instances patch db --database-flags=work_mem=64MB',
      operator_revert: 'gcloud sql instances patch db --database-flags=work_mem=4MB',
      landing: { setting: 'work_mem', value: '64MB' },
      runtime: { state: 'awaiting_operator' } })
    const el = row({ step })
    expect(el).toHaveTextContent('You run this')
    expect(within(el).getByTestId('plan-stage-command-2').tagName).toBe('PRE')
    expect(within(el).getByTestId('plan-stage-command-2'))
      .toHaveTextContent('gcloud sql instances patch db --database-flags=work_mem=64MB')
    expect(el).toHaveTextContent('Observed landing: waiting for work_mem to read 64MB')
    expect(el).toHaveTextContent('pg_sage cannot revert this stage')
    expect(within(el).queryAllByRole('button')).toHaveLength(0)
    expect(within(el).queryByTestId('plan-stage-sql-2')).toBeNull()
  })

  it('says an operator stage landed once it did', () => {
    const step = planStep(80, 2, 'x', { kind: 'operator', operator_command: 'set it',
      landing: { setting: 'work_mem', value: '64MB' },
      runtime: { state: 'judging', landed_at: '2026-11-16T10:00:00Z' } })
    expect(row({ step })).toHaveTextContent('Observed landing: work_mem reads 64MB')
  })

  it('offers Approve this stage only when asked, and calls back with the stage', () => {
    const step = planStep(71, 2, 'idx_b')
    const onApprove = vi.fn()
    const el = row({ step, onApproveStep: onApprove })
    fireEvent.click(within(el).getByRole('button', { name: 'Approve stage 2' }))
    expect(onApprove).toHaveBeenCalledWith(step)
    const quiet = row({ step: planStep(72, 3, 'idx_c') })
    expect(within(quiet).queryByRole('button')).toBeNull()
  })

  it('disables Approve this stage while a decision is in flight', () => {
    const el = row({ step: planStep(71, 2, 'idx_b'), onApproveStep: () => {}, busy: true })
    expect(within(el).getByRole('button', { name: 'Approve stage 2' })).toBeDisabled()
  })
})

describe('stage result and the evidence behind it', () => {
  it.each([['no_change', 'No change'], ['improved', 'Improved'], ['regressed', 'Regressed']])(
    'distinguishes a recorded %s from a missing percentage', (verdict, label) => {
      const runtime = { state: 'kept', verdict }
      const stage = row({ step: planStep(7, 1, 'idx', { runtime }) })
      expect(stage).toHaveTextContent(`Recorded result · ${label}`)
      expect(stage).toHaveTextContent('Size unavailable')
      expect(stage).not.toHaveTextContent(/not measured yet|Measured:.*0%/)
    })

  it.each([null, undefined, NaN, Infinity, '50'])(
    'retains evidence gaps for a malformed or missing change %j', change_pct => {
      const runtime = { state: 'kept', verdict: 'improved', action_log_id: 19 }
      const outcome = { action_id: 19, verdict: 'improved', measured: { change_pct },
        measured_reason: 'Baseline missing' }
      const stage = row({ step: planStep(7, 1, 'idx', { runtime }), outcome })
      expect(stage).toHaveTextContent('Recorded result · Improved')
      expect(stage).toHaveTextContent('Size unavailable · Baseline missing')
      expect(stage).not.toHaveTextContent(/not measured yet|NaN|Infinity/)
    })

  it('distinguishes exactly zero from a missing number', () => {
    const runtime = { state: 'kept', verdict: 'no_change', action_log_id: 19 }
    const outcome = { action_id: 19, verdict: 'no_change',
      measured: { change_pct: 0, metric: 'blocks_per_call' } }
    const stage = row({ step: planStep(7, 1, 'idx', { runtime }), outcome })
    expect(stage).toHaveTextContent('Measured: blocks per call 0%')
    expect(stage).toHaveTextContent('Decision: No change')
    expect(stage).not.toHaveTextContent(/Size unavailable|not measured yet/)
  })

  it('keeps an unreadable ledger distinct from a recorded decision', () => {
    const runtime = { state: 'kept', verdict: 'improved', action_log_id: 19 }
    const stage = row({ step: planStep(7, 1, 'idx', { runtime }), ledgerError: 'Offline' })
    expect(stage).toHaveTextContent('Measured: could not be read: Offline')
    expect(stage).toHaveTextContent('Decision: Improved')
    expect(stage).not.toHaveTextContent(/not measured yet/)
  })

  it('discloses a conflict and withholds the mismatched figure', () => {
    const runtime = { state: 'kept', verdict: 'improved', action_log_id: 19 }
    const outcome = { action_id: 19, verdict: 'regressed',
      measured: { change_pct: 99, metric: 'blocks_per_call' },
      plan_measurement: { readback: 'untrusted setting' } }
    const stage = row({ step: planStep(7, 1, 'idx', { runtime }), outcome })
    const warning = within(stage).getByRole('alert')
    expect(warning).toHaveTextContent(/plan.*Improved.*ledger.*Regressed/i)
    expect(warning).toHaveTextContent(/check.*before/i)
    expect(stage).not.toHaveTextContent(/99%|untrusted setting|Decision: Improved/)
  })

  it.each(['skipped', 'failed', 'reverted', 'kept'])(
    'does not imply that missing measurements for a %s stage will arrive', state => {
      const step = planStep(7, 1, 'idx', { runtime: { state } })
      expect(row({ step })).toHaveTextContent('No result recorded')
      expect(screen.getByTestId('plan-stage-1')).not.toHaveTextContent(/not measured yet/)
    })

  it('distinguishes a target measurement from a missing overall percentage', () => {
    const runtime = { state: 'kept', verdict: 'improved', action_log_id: 19 }
    const outcome = { action_id: 19, verdict: 'improved', plan_measurement: {
      targets: { 67: { metric: 'blocks_per_call', change_pct: -11 } } } }
    const stage = row({ step: planStep(7, 1, 'idx', { runtime }), outcome })
    expect(stage).toHaveTextContent('Query 67 · blocks_per_call -11%')
    expect(stage).toHaveTextContent('Recorded result · Improved')
    expect(stage).not.toHaveTextContent(/Size unavailable|not measured yet/)
  })
})

it.each(['constructor', '__proto__', 'new-version'])(
  'renders an unknown recorded verdict %s as unrecognized', verdict => {
    const step = planStep(7, 1, 'idx', { runtime: { state: 'kept', verdict } })
    const stage = row({ step })
    expect(stage).toHaveTextContent('Unrecognized result')
    expect(stage).not.toHaveTextContent(/not measured yet|Verified: kept|Improved/)
  })

it('keeps guardrail details when a good overall result masks harm to one query', () => {
  const runtime = { state: 'halted', verdict: 'regressed', action_log_id: 76 }
  const targets = { '901': { metric: 'blocks_per_call', change_pct: -35,
    breach: 'time_per_call', breach_pct: 24 } }
  const outcome = { action_id: 76, verdict: 'improved', plan_measurement: { targets },
    measured: { metric: 'blocks_per_call', change_pct: -89 } }
  const stage = row({ step: planStep(7, 1, 'idx', { runtime }), outcome })
  expect(stage).toHaveTextContent(/plan.*Regressed.*ledger.*Improved/i)
  expect(stage).toHaveTextContent(/Query 901.*-35%.*time_per_call.*\+24%/)
  expect(stage).not.toHaveTextContent(/89%|Decision: Improved/)
})

it('distinguishes a partial read containing a matching row from waiting on a verdict', () => {
  const runtime = { state: 'kept', verdict: 'regressed', action_log_id: 18 }
  const outcome = { action_id: 18, verdict: 'regressed', measured_reason: 'Sample unavailable' }
  const stage = row({ step: planStep(7, 1, 'idx', { runtime }), outcome,
    ledgerError: 'Could not refresh all rows' })
  expect(stage).toHaveTextContent('Recorded result · Regressed')
  expect(stage).toHaveTextContent('Size unavailable · Sample unavailable')
  expect(stage).not.toHaveTextContent(/not measured yet/)
})
