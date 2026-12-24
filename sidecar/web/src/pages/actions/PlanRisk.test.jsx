import { render, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { PlanView } from './PlanView'
import { jsonResponse, planStep, proposedPlan } from './planTestData'

const low = planStep(70, 1, 'orders', { action_type: 'analyze_table',
  proposed_sql: 'ANALYZE public.orders', rollback_sql: '', action_risk: 'safe' })
const manual = planStep(71, 2, 'tune', { kind: 'operator', operator_command: 'Tune memory',
  proposed_sql: '', action_type: '', rollback_sql: '' })

async function open(steps, extra = {}) {
  const reply = proposedPlan({ steps, ...extra })
  vi.stubGlobal('fetch', vi.fn(async url => url.startsWith('/api/v1/outcomes')
    ? jsonResponse({ rows: [] }) : jsonResponse(reply)))
  render(<PlanView database={reply.database} id={reply.plan.id_text || '7'} canReview pollMs={0} />)
  return screen.findByTestId('plan-header')
}
afterEach(() => vi.unstubAllGlobals())

it('shows the highest SQL risk, each stage and manual work', async () => {
  const high = planStep(72, 3, 'i', { action_type: 'analyze_table', action_risk: 'high',
    proposed_sql: 'SELECT pg_terminate_backend(4242)', rollback_sql: '' })
  const header = await open([low, manual, high])
  expect(header).toHaveTextContent(/High risk/)
  expect(header).toHaveTextContent(/operator task/i)
  const row = n => screen.getByTestId('plan-stage-' + n)
  expect(row(1)).toHaveTextContent('Low risk')
  expect(row(2)).toHaveTextContent(/operator task/i)
  expect(row(2)).not.toHaveTextContent(/low risk|safe/i)
  expect(row(3)).toHaveTextContent('High risk')
  expect(row(3)).toHaveTextContent('SELECT pg_terminate_backend(4242)')
  expect(screen.getByTestId('plan-approval-actions')).toBeVisible()
  expect(fetch).toHaveBeenCalledTimes(1)
})

it('never labels a manual or check-only plan as low-risk work', async () => {
  const check = { ...manual, id: 70, ordinal: 1, kind: 'check', operator_command: '' }
  const header = await open([check, manual])
  expect(header).toHaveTextContent(/operator task/i)
  expect(header).not.toHaveTextContent(/low risk|safe/i)
  expect(screen.getByTestId('plan-stage-1')).toHaveTextContent(/check/i)
  expect(screen.getByTestId('plan-stage-1')).not.toHaveTextContent(/low risk|safe/i)
})

it('keeps older servers usable while warning that no tier was supplied', async () => {
  const header = await open([planStep(70, 1, 'legacy')])
  expect(header).toHaveTextContent('Risk unreported')
  expect(header).not.toHaveTextContent(/moderate risk|low risk/i)
  expect(screen.getByTestId('plan-approval-actions')).toBeVisible()
})

it.each(['', null, 1, 'unknown', '__proto__', {}, ['safe'], undefined])(
  'prevents approval when one risk is missing or invalid (%j)', async risk => {
    const next = planStep(71, 2, 'idx', { action_risk: risk })
    const head = await open([low, next])
    expect(head).not.toHaveTextContent(/low risk/i)
    expect(screen.getByRole('alert')).toHaveTextContent(/risk.*refresh/i)
    expect(screen.queryByTestId('plan-approval-actions')).toBeNull()
    expect(screen.getByTestId('plan-stage-sql-2')).toHaveTextContent(next.proposed_sql)
    expect(fetch).toHaveBeenCalledTimes(1)
  })

it('never lets a risk field on a manual step pass as a safe operation', async () => {
  const head = await open([low, { ...manual, action_risk: 'safe' }])
  expect(head).not.toHaveTextContent(/low risk/i)
  expect(screen.getByRole('alert')).toHaveTextContent(/risk.*refresh/i)
  expect(screen.queryByTestId('plan-approval-actions')).toBeNull()
})

const action = '9223372036854775807'
const plan = '9223372036854775777'
const alias = 'jobs & sales/é'
const done = { ...low, evidence_ids: ['schema/table/public.shared'],
  runtime: { state: 'kept', action_log_id: Number(action) } }
const context = { database: alias, plan: { id: Number(plan), id_text: plan, status: 'completed' } }

it('keeps the exact database, action, plan and evidence when opening a receipt', async () => {
  await open([{ ...done, action_log_id_text: action }], context)
  const row = within(screen.getByTestId('plan-stage-1'))
  const link = row.getByRole('link', { name: /public\.shared/ })
  expect(link).toHaveAttribute('href', '#/ledger?evidence=schema%2Ftable%2Fpublic.shared'
    + '&database=jobs+%26+sales%2F%C3%A9&action=' + action + '&plan=' + plan)
})

it('does not broaden a rounded or inconsistent action into a fleet evidence link', async () => {
  await open([done, { ...done, id: 71, ordinal: 2, action_log_id_text: '75' }], context)
  for (const i of [1, 2]) {
    const row = screen.getByTestId('plan-stage-' + i)
    expect(row).toHaveTextContent('public.shared')
    expect(row.querySelector('a[href^="#/ledger"]')).toBeNull()
  }
})

it.each([
  { expected_direction: undefined }, { expected_direction: 'worse' },
  { expected_direction: 'none', expected_pct: 10 }, { expected_source: undefined },
  { expected_source: '__proto__' }, { expected_source: ['clone'] },
  { expected_source: 'none', expected_pct: 1 }, { expected_pct: '40' },
  { expected_pct: 0 }, { expected_pct: -1 }, { expected_pct: 1000.001 },
  { metric: 'constructor' }, { metric: '' },
])('withholds an unreadable forecast and approval (%j)', async bad => {
  const head = await open([{ ...low, ...bad }])
  expect(head).not.toHaveTextContent(/blocks per call down|%/)
  expect(screen.getByRole('alert')).toHaveTextContent(/estimate.*refresh/i)
  expect(screen.queryByTestId('plan-approval-actions')).toBeNull()
  expect(screen.getByTestId('plan-stage-sql-1')).toHaveTextContent('ANALYZE public.orders')
})

it.each([0.01, 1000])('names the source of a reported prediction of %d%%', async pct => {
  const head = await open([{ ...low, expected_pct: pct, expected_direction: 'up',
    expected_source: 'canary' }])
  expect(head).toHaveTextContent('up ' + pct + '%')
  const stage = screen.getByTestId('plan-stage-1')
  expect(stage).toHaveTextContent(/plan cites.*Tested in production/i)
  expect(stage).toHaveTextContent('Measured: not measured yet')
  expect(screen.getByTestId('plan-approval-actions')).toBeVisible()
})

it('keeps unknown pre-production evidence separate from missing measurements', async () => {
  await open([{ ...low, expected_source: 'none' }])
  const row = screen.getByTestId('plan-stage-1')
  expect(row).toHaveTextContent('No pre-production test recorded')
  expect(row).toHaveTextContent('Measured: not measured yet')
  expect(row).not.toHaveTextContent(/Not tested before production|Tested on|Tested in/)
})

it.each([null, '', false, {}, 'SQL resolves to terminate_backend. Rebuild this plan.'])(
  'keeps the SQL and reason visible but never a misleading action or approval (%j)',
  async action_issue => {
    const s = { ...low, action_issue, action_risk: 'high',
      proposed_sql: 'SELECT pg_terminate_backend(4242)' }
    await open([s])
    expect(screen.getByRole('alert')).toHaveTextContent(/stage 1.*action.*SQL/i)
    expect(screen.getByTestId('plan-stage-1')).not.toHaveTextContent(/Analyze table|analyze_table/i)
    expect(screen.getByTestId('plan-stage-sql-1')).toHaveTextContent(s.proposed_sql)
    expect(screen.queryByTestId('plan-approval-actions')).toBeNull()
    expect(screen.getByRole('button', { name: 'Reject plan' })).toBeDisabled()
    if (typeof action_issue === 'string' && action_issue) {
      expect(screen.getByTestId('plan-stage-1')).toHaveTextContent('terminate_backend')
    }
    expect(fetch).toHaveBeenCalledTimes(1)
  })

it.each(['cancel_backend', 'terminate_backend'])(
  'refuses an unbound %s even with a legacy server', async action_type => {
    const s = { ...low, action_type, action_risk: 'high',
      proposed_sql: `SELECT pg_${action_type}(4221)` }
    await open([s])
    expect(screen.getByRole('alert')).toHaveTextContent(/stage 1.*session.*query.*incident/i)
    expect(screen.queryByTestId('plan-approval-actions')).toBeNull()
    expect(screen.getByTestId('plan-stage-sql-1')).toHaveTextContent(s.proposed_sql)
    expect(fetch).toHaveBeenCalledTimes(1)
  })
