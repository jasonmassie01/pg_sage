import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { env } from 'node:process'
import wire from '../../test/planLedgerUnavailable.json'
import { PlanView } from './PlanView'
import { PLAN_HASH, jsonResponse, planStep, proposedPlan, withStates } from './planTestData'

// ux-03: the plan detail view at #/actions?tab=plans&plan=<id>. GETs are
// served from a list of answers per route (the last repeats), so each
// poll can move the plan on; POSTs are recorded. The plan stays on its
// first answer until a decision was posted (unless answers.always), so a
// poll cannot move it before the click.

function route(answers) {
  const calls = { posts: [], gets: [] }
  const next = { plan: 0, outcomes: 0 }
  const pick = (key, list) => {
    if (key === 'plan' && !answers.always && calls.posts.length === 0) return list[0]
    if (key === 'plan' && !answers.always && next.plan === 0) next.plan = 1
    return list[Math.min(next[key]++, list.length - 1)]
  }
  vi.stubGlobal('fetch', vi.fn(async (url, init = {}) => {
    if (init.method === 'POST') {
      calls.posts.push({ url, body: JSON.parse(init.body) })
      return jsonResponse(answers.post || { ok: true, status: 'approved' })
    }
    calls.gets.push(url)
    if (url.startsWith('/api/v1/outcomes')) {
      const got = pick('outcomes', answers.outcomes || [{ rows: [] }])
      return got instanceof Response ? got.clone() : jsonResponse(got)
    }
    const got = pick('plan', answers.plan)
    return got instanceof Response ? got : jsonResponse(got)
  }))
  return calls
}

function mount(props = {}) {
  render(<PlanView id="7" database="orders" canReview pollMs={20} {...props} />)
}

const tick = ms => act(async () => { await vi.advanceTimersByTimeAsync(ms) })

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe('PlanView', () => {
  it('renders the actual unavailable plan response from TestPlanWireUnavailable', async () => {
    const response = new Response(env.SAGE_TEST_PLAN_WIRE || JSON.stringify(wire),
      { status: 200, headers: { 'Content-Type': 'application/json' } })
    expect(await response.clone().json()).toEqual(wire)
    const plan = withStates(proposedPlan(), 'running', {
      1: { state: 'kept', verdict: 'improved', action_log_id: 501 },
    })
    const calls = route({ plan: [plan], outcomes: [response] })
    mount()
    const stage = await screen.findByTestId('plan-stage-1')
    await waitFor(() => expect(stage).toHaveTextContent('Measured: could not be read'))
    expect(stage).not.toHaveTextContent('not measured yet')
    expect(screen.getByTestId('plan-stage-2')).toHaveTextContent('Measured: not measured yet')
    expect(calls.gets).toContain('/api/v1/outcomes?database=orders&plan_id=7')
    expect(calls.posts).toEqual([])
  })

  it('shows the pilot watch and guarded recovery before a decision', async () => {
    const stage = planStep(70, 1, 'idx_a', { metric: 'time_per_call', expected_source: 'none',
      guardrails: [{ metric: 'blocks_per_call', max_regress_pct: 10 }],
      min_evidence: { min_calls: 30, min_samples: 30 }, on_unverifiable: 'halt_ask' })
    const base = proposedPlan({ steps: [stage], plan: {
      origin: 'generator', origin_ref: 'review-pilot:99', goal: 'Reduce mean duration',
      evidence_expires_at: '2099-12-17T15:12:00Z', created_by: 'review-pilot:' + 'ab'.repeat(32),
    } })
    const calls = route({ plan: [base] })
    mount()
    const row = await screen.findByTestId('plan-stage-1')
    expect(row).toHaveTextContent('Verify for up to 60 minutes.')
    expect(row).toHaveTextContent('A regression halts the plan.')
    expect(row).toHaveTextContent('Attempt guarded removal of the new index on regression.')
    expect(row).toHaveTextContent('an unverifiable result, or expiry')
    expect(row).toHaveTextContent('up to 10% regression')
    expect(row).toHaveTextContent('30 calls and 30 samples')
    expect(row).not.toHaveTextContent('completes once it is judged')
    expect(screen.getByRole('button', { name: 'Approve the stage' })).toBeEnabled()
    expect(calls.posts).toEqual([])
  })

  it('does not call an intermediate stage final when coverage is missing', async () => {
    route({ plan: [proposedPlan({ coverage: [] })] })
    mount()
    const row = await screen.findByTestId('plan-stage-1')
    expect(row).toHaveTextContent('Approval rules for the next stage are unavailable.')
    expect(row).not.toHaveTextContent('Final stage')
    expect(screen.getByTestId('plan-stage-3')).toHaveTextContent('Final stage')
  })

  it('shows exact signed query IDs in scope and stages without browser rounding', async () => {
    const exact = ['-9223372036854775807', '9223372036854775807', '101']
    const rounded = exact.map(Number)
    const base = proposedPlan()
    base.plan.scope = { queryids: rounded, queryids_text: exact }
    base.plan.steps[0].target_queryids = rounded
    base.plan.steps[0].target_queryids_text = exact
    route({ plan: [base] })
    mount()
    const header = await screen.findByTestId('plan-header')
    const stage = screen.getByTestId('plan-stage-1')
    expect(header).toHaveTextContent(exact.join(', '))
    expect(stage).toHaveTextContent(exact.join(', '))
    expect(header).not.toHaveTextContent(String(rounded[0]))
    expect(stage).not.toHaveTextContent(String(rounded[1]))
    expect(screen.getByText('Approve all 3 stages')).toBeEnabled()
  })

  it.each([undefined, [], ['wrong'], ['1'], ['9223372036854775808']])(
    'withholds approval if query identity cannot be rendered from %j', async text => {
      const base = proposedPlan()
      base.plan.scope = { queryids: [Number('9223372036854775807')], queryids_text: text }
      route({ plan: [base] })
      mount()
      expect(await screen.findByRole('alert')).toHaveTextContent('Exact query IDs unavailable')
      expect(screen.queryByText(/Approve all/)).toBeNull()
      expect(screen.getByRole('button', { name: 'Reject plan' })).toBeDisabled()
    },
  )

  it('renders the header and the ordered stages', async () => {
    const steps = [planStep(72, 3, 'idx_c'), planStep(70, 1, 'idx_a', { expected_pct: 30 }),
      planStep(71, 2, 'idx_b', { expected_pct: 10 })]
    route({ plan: [proposedPlan({ steps, plan: { origin: 'model', model: 'gpt-x',
      origin_ref: 'gen-run-5', pack_hash: 'sha256:abc123' } })] })
    mount()
    const head = await screen.findByTestId('plan-header')
    expect(head).toHaveTextContent('cut blocks per call on the order lookups')
    expect(head).toHaveTextContent('Scope: public.orders · query 101')
    expect(head).toHaveTextContent('Expected: stage 1 blocks per call down 30%; '
      + 'stage 2 blocks per call down 10%; stage 3 blocks per call down (size not estimated)')
    expect(head).toHaveTextContent('One approval can cover all 3 stages')
    expect(head).not.toHaveTextContent('Risk: every stage')
    expect(head).toHaveTextContent('Origin: a model (gpt-x), gen-run-5, by alice')
    expect(head).toHaveTextContent('Evidence pack sha256:abc123')
    expect(head).toHaveTextContent('Awaiting approval')
    const stages = within(screen.getByTestId('plan-stages')).getAllByTestId(/^plan-stage-\d+$/)
    expect(stages.map(s => s.dataset.testid)).toEqual(
      ['plan-stage-1', 'plan-stage-2', 'plan-stage-3'])
  })

  it('Approve all sends the hash, then the stages move to running and verified', async () => {
    const base = proposedPlan()
    const approved = withStates(base, 'approved', {})
    const running = withStates(base, 'running', { 1: { state: 'running' } })
    const verified = withStates(base, 'completed', {
      1: { state: 'kept', verdict: 'improved' }, 2: { state: 'kept', verdict: 'improved' },
      3: { state: 'kept', verdict: 'improved' } })
    // Keep each simulated server state until this client observes it. Advancing
    // every 20 ms could skip Running between React commits on a busy worker.
    const replies = [base, approved]
    const calls = route({ plan: replies })
    mount()
    const all = await screen.findByRole('button', { name: 'Approve all 3 stages' })
    await act(async () => { fireEvent.click(all) })
    expect(calls.posts).toEqual([{ url: '/api/v1/plans/7/approve?database=orders',
      body: { plan_hash: PLAN_HASH, mode: 'all' } }])
    await waitFor(() => expect(screen.getByTestId('plan-header'))
      .toHaveTextContent('Approved'), { timeout: 3000 })
    replies.push(running)
    await waitFor(() => expect(screen.getByTestId('plan-stage-status-1'))
      .toHaveTextContent('Running'), { timeout: 3000 })
    replies.push(verified)
    await waitFor(() => expect(screen.getByTestId('plan-stage-status-3'))
      .toHaveTextContent('Verified: kept'), { timeout: 3000 })
    expect(screen.getByTestId('plan-header')).toHaveTextContent('Completed')
    expect(screen.queryByTestId('plan-approval')).toBeNull()
    expect(calls.gets[0]).toBe('/api/v1/plans/7?database=orders')
  })

  it('shows This plan has no steps for a plan with zero stages', async () => {
    route({ plan: [proposedPlan({ steps: [], coverage: [] })] })
    mount()
    expect(await screen.findByText('This plan has no steps')).toBeInTheDocument()
    expect(screen.queryAllByRole('button', { name: /Approve/ })).toHaveLength(0)
  })

  it('shows the measured effect from the outcome ledger row of each stage', async () => {
    const done = withStates(proposedPlan(), 'running', {
      1: { state: 'kept', verdict: 'improved', action_log_id: 501 },
      2: { state: 'executed', action_log_id: 502 } })
    const calls = route({ plan: [done], outcomes: [{ rows: [
      { action_id: 501, verdict: 'improved', tier: 'canary',
        measured: { metric: 'blocks_per_call', change_pct: -42 } },
      { action_id: 999, verdict: 'regressed', measured: { metric: 'x', change_pct: 5 } },
    ] }] })
    mount()
    const one = await screen.findByTestId('plan-stage-1')
    await waitFor(() => expect(one).toHaveTextContent('Measured: blocks per call -42%'))
    expect(one).toHaveTextContent('Tested in production')
    expect(screen.getByTestId('plan-stage-2')).toHaveTextContent('Measured: not measured yet')
    expect(calls.gets.find(u => u.startsWith('/api/v1/outcomes')))
      .toBe('/api/v1/outcomes?database=orders&plan_id=7')
  })

  it('says the effect of a stage that ran is unreadable when the ledger fails', async () => {
    const done = withStates(proposedPlan(), 'running', {
      1: { state: 'kept', verdict: 'improved', action_log_id: 501 } })
    route({ plan: [done], outcomes: [jsonResponse({ error: 'ledger down' }, 500)] })
    mount()
    const one = await screen.findByTestId('plan-stage-1')
    await waitFor(() => expect(one).toHaveTextContent('Measured: could not be read'),
      { timeout: 3000 })
    expect(one).not.toHaveTextContent('not measured yet')
    expect(screen.getByTestId('plan-stage-2')).toHaveTextContent('Measured: not measured yet')
  })

  it('surfaces an HTTP 200 partial ledger error for this database', async () => {
    const done = withStates(proposedPlan(), 'running', {
      1: { state: 'kept', verdict: 'improved', action_log_id: 501 } })
    route({ plan: [done], outcomes: [{ rows: [], errors: [
      { database: 'orders', error: 'the ledger could not be read' }] }] })
    mount()
    const one = await screen.findByTestId('plan-stage-1')
    await waitFor(() => expect(one).toHaveTextContent('Measured: could not be read'))
    expect(one).not.toHaveTextContent('not measured yet')
  })

  it.each([
    ['proposed', 'Reject plan', 'reject', { reason: 'wrong table' }],
    ['approved', 'Cancel plan', 'cancel', { reason: 'wrong table' }],
    ['halted', 'Resume plan', 'resume', { plan_hash: PLAN_HASH }],
  ])('supports operator decisions on a %s plan', async (status, name, action, body) => {
    const calls = route({ plan: [withStates(proposedPlan(), status, {})] })
    mount()
    const btn = await screen.findByRole('button', { name })
    if (action !== 'resume') {
      fireEvent.change(screen.getByLabelText('Decision reason'), {
        target: { value: 'wrong table' } })
    }
    await act(async () => { fireEvent.click(btn) })
    // Cancel is terminal, so it asks first (PlanDecisions.test.jsx).
    if (action === 'cancel') {
      await act(async () => { fireEvent.click(screen.getByTestId('confirm-dialog-confirm')) })
    }
    expect(calls.posts).toEqual([{ url: '/api/v1/plans/7/' + action + '?database=orders', body }])
  })

  it('shows query-specific breaches and forbids resuming unknown effects', async () => {
    const plan = withStates(proposedPlan(), 'halted', {
      1: { state: 'halted', verdict: 'regressed', action_log_id: 501,
        state_reason: 'interrupted_unknown: reconcile' } })
    const targets = { '101': { metric: 'blocks_per_call', change_pct: -34,
      breach: 'time_per_call', breach_pct: 28 } }
    route({ plan: [plan], outcomes: [{ rows: [
      { action_id: 501, verdict: 'improved', plan_measurement: { targets } },
    ] }] })
    mount()
    const one = await screen.findByTestId('plan-stage-1')
    await waitFor(() => expect(one).toHaveTextContent('Query 101'))
    expect(one).toHaveTextContent('time_per_call +28%')
    expect(screen.queryByRole('button', { name: 'Resume plan' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Cancel plan' })).toBeEnabled()
  })

  it('reads no ledger while no stage has run', async () => {
    const calls = route({ plan: [proposedPlan()] })
    mount()
    await screen.findByTestId('plan-stage-1')
    expect(calls.gets.some(u => u.startsWith('/api/v1/outcomes'))).toBe(false)
  })

  it('says the approval was voided when the plan changed after approval', async () => {
    route({ plan: [proposedPlan({ approvals: [{ id: 41, plan_id: 7, mode: 'all',
      plan_hash: 'b'.repeat(64), decided_at: '2026-11-16T09:31:00Z',
      voided_at: '2026-11-16T09:32:00Z', void_reason: 'edited' }] })] })
    mount()
    expect(await screen.findByTestId('plan-voided'))
      .toHaveTextContent('This plan changed after approval; approval voided')
  })

  it('a 30-stage plan scrolls inside the view with stable stage numbers', async () => {
    const steps = Array.from({ length: 30 }, (_, i) => planStep(100 + i, i + 1, `i${i + 1}`))
    vi.useFakeTimers()
    const revised = proposedPlan({ steps: [...steps].reverse(), plan: { goal: 'Reordered' } })
    const calls = route({ always: true, plan: [proposedPlan({ steps }), revised] })
    mount()
    await tick(0)
    const list = screen.getByTestId('plan-stages')
    expect(calls.gets).toHaveLength(1)
    expect(screen.getByTestId('plan-header')).not.toHaveTextContent('Reordered')
    expect(list.style.overflowY).toBe('auto')
    expect(list.style.maxHeight).not.toBe('')
    const numbers = () => within(list).getAllByTestId(/^plan-stage-\d+$/)
      .map(s => s.dataset.testid)
    const want = steps.map(s => `plan-stage-${s.ordinal}`)
    expect(numbers()).toEqual(want)
    // Drive the full 80 ms and prove a reversed response reached the screen.
    for (let poll = 1; poll <= 4; poll++) {
      await tick(20)
      expect(calls.gets).toHaveLength(1 + poll)
      expect(screen.getByTestId('plan-header')).toHaveTextContent('Reordered')
      expect(numbers()).toEqual(want)
    }
  })

  it('goes proposed, approved, running, then halted on stage 3 of 5', async () => {
    const steps = [1, 2, 3, 4, 5].map(n => planStep(n * 10, n, `i${n}`))
    const base = proposedPlan({ steps })
    const halted = withStates(base, 'halted', {
      1: { state: 'kept', verdict: 'improved' }, 2: { state: 'kept', verdict: 'no_change' },
      3: { state: 'reverted', verdict: 'regressed',
        state_reason: 'blocks per call rose 40%' } })
    route({ plan: [base, withStates(base, 'approved', {}),
      withStates(base, 'running', { 1: { state: 'running' } }), halted] })
    mount()
    const button = await screen.findByRole('button', { name: 'Approve all 5 stages' })
    await act(async () => { fireEvent.click(button) })
    const halt = await screen.findByTestId('plan-halted', {}, { timeout: 2000 })
    expect(halt).toHaveTextContent('Halted at stage 3: blocks per call rose 40%')
    expect(halt).toHaveTextContent('Reverted: stage 3')
    expect(halt).toHaveTextContent('Kept: stages 1, 2')
    expect(halt).toHaveTextContent('Never started: stages 4, 5')
    expect(screen.getByTestId('plan-stage-status-4')).toHaveTextContent('Not started')
  })

  it('shows the read error with a retry, and no controls', async () => {
    route({ plan: [jsonResponse({ error: 'plan not found' }, 404)] })
    mount()
    expect(await screen.findByText(/plan not found/)).toBeInTheDocument()
    expect(screen.queryByTestId('plan-approval')).toBeNull()
  })

  it('a step-by-step plan offers each uncovered stage its own approval', async () => {
    const base = proposedPlan()
    const stepMode = { ...withStates(base, 'approved', {}),
      approvals: [{ id: 42, plan_id: 7, mode: 'step', plan_hash: PLAN_HASH }],
      coverage: base.coverage.map(c => ({ ...c,
        reason: 'the plan is approved step by step: approve this step to run it' })) }
    const calls = route({ plan: [stepMode] })
    mount()
    const button = await screen.findByRole('button', { name: 'Approve stage 2' })
    await act(async () => { fireEvent.click(button) })
    expect(calls.posts).toEqual([{ url: '/api/v1/plans/7/steps/71/approve?database=orders',
      body: { plan_hash: PLAN_HASH } }])
  })
})

it('withdraws a conflicting improvement from the finished summary', async () => {
  const plan = withStates(proposedPlan(), 'completed', {
    1: { state: 'kept', verdict: 'improved', action_log_id: 501 },
    2: { state: 'kept', verdict: 'no_change', action_log_id: 502 },
    3: { state: 'skipped' },
  })
  const calls = route({ plan: [plan], outcomes: [{ rows: [
    { action_id: 501, verdict: 'regressed', measured: { metric: 'time_per_call', change_pct: 81 } },
    { action_id: 502, verdict: 'no_change', measured: { metric: 'time_per_call', change_pct: 0 } },
  ] }] })
  mount({ pollMs: 0 })
  const summary = await screen.findByTestId('plan-results')
  await waitFor(() => expect(summary).toHaveTextContent(/conflicting results.*stage 1/i))
  expect(summary).not.toHaveTextContent('Kept with improvement')
  expect(summary).toHaveTextContent('Kept with no change · stage 2')
  expect(screen.getByTestId('plan-stage-status-1')).not.toHaveTextContent('Verified')
  expect(screen.getByTestId('plan-stage-2')).toHaveTextContent('Measured: time per call 0%')
  expect(calls.posts).toEqual([])
})

it('keeps confirmed reversals visible even when the two results differ', async () => {
  const plan = withStates(proposedPlan(), 'completed', {
    1: { state: 'reverted', verdict: 'regressed', action_log_id: 501 },
    2: { state: 'skipped', verdict: 'expired', action_log_id: 502 },
    3: { state: 'skipped' },
  })
  const calls = route({ plan: [plan], outcomes: [{ rows: [
    { action_id: 501, verdict: 'improved' },
    { action_id: 502, verdict: 'improved' },
  ] }] })
  mount({ pollMs: 0 })
  const summary = await screen.findByTestId('plan-results')
  await waitFor(() => expect(summary).toHaveTextContent(/conflicting results.*stages 1, 2/i))
  expect(summary).toHaveTextContent('Reverted · stage 1')
  expect(summary).toHaveTextContent('Skipped · stages 2, 3')
  expect(summary).toHaveTextContent(/failed attempt/)
  expect(calls.posts).toEqual([])
})
