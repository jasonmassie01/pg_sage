import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { PlanApproval } from './PlanApproval'
import { PLAN_HASH, coverageFor, jsonResponse, planStep, proposedPlan } from './planTestData'

// ux-03: the plan's approval controls call plan-03a's
// POST /api/v1/plans/{id}/approve {plan_hash, mode, up_to} with the hash
// the person was shown.

const approved = { ok: true, database: 'orders', plan_id: 7, status: 'approved' }

function mount(detail = proposedPlan(), extra = {}) {
  const onDecided = vi.fn()
  const onChanged = vi.fn()
  render(<PlanApproval detail={detail} database="orders" onDecided={onDecided}
    onChanged={onChanged} canReview {...extra} />)
  return { onDecided, onChanged, box: screen.getByTestId('plan-approval') }
}

function stubFetch(...answers) {
  const fetch = vi.fn()
  for (const a of answers) fetch.mockImplementationOnce(() => Promise.resolve(a))
  vi.stubGlobal('fetch', fetch)
  return fetch
}

afterEach(() => { vi.unstubAllGlobals() })

describe('PlanApproval', () => {
  it('Approve all sends the plan hash with mode all', async () => {
    const fetch = stubFetch(jsonResponse(approved))
    const { box, onDecided } = mount()
    await act(async () => {
      fireEvent.click(within(box).getByRole('button', { name: 'Approve all 3 stages' }))
    })
    await waitFor(() => expect(onDecided).toHaveBeenCalledTimes(1))
    const [url, init] = fetch.mock.calls[0]
    expect(url).toBe('/api/v1/plans/7/approve?database=orders')
    expect(init.method).toBe('POST')
    expect(JSON.parse(init.body)).toEqual({ plan_hash: PLAN_HASH, mode: 'all' })
  })

  it('Approve up to sends the chosen stage', async () => {
    const fetch = stubFetch(jsonResponse(approved))
    const { box, onDecided } = mount()
    const select = within(box).getByLabelText('Approve up to stage')
    expect([...select.options].map(o => o.value)).toEqual(['1', '2'])
    fireEvent.change(select, { target: { value: '2' } })
    await act(async () => {
      fireEvent.click(within(box).getByRole('button', { name: 'Approve up to stage 2' }))
    })
    await waitFor(() => expect(onDecided).toHaveBeenCalled())
    expect(JSON.parse(fetch.mock.calls[0][1].body))
      .toEqual({ plan_hash: PLAN_HASH, mode: 'up_to', up_to: 2 })
  })

  it('Step by step sends mode step', async () => {
    const fetch = stubFetch(jsonResponse(approved))
    const { box, onDecided } = mount()
    await act(async () => {
      fireEvent.click(within(box).getByRole('button', { name: 'Approve step by step' }))
    })
    await waitFor(() => expect(onDecided).toHaveBeenCalled())
    expect(JSON.parse(fetch.mock.calls[0][1].body)).toEqual({ plan_hash: PLAN_HASH,
      mode: 'step' })
  })

  it('does not offer up to a stage past a never-automatic step', () => {
    const steps = [1, 2, 3, 4].map(n => planStep(n * 10, n, `i${n}`))
    const detail = proposedPlan({ steps,
      coverage: coverageFor(steps, { 2: { needs_own_approval: true,
        reason: 'drops an object' } }) })
    const { box } = mount(detail)
    const select = within(box).getByLabelText('Approve up to stage')
    expect([...select.options].map(o => o.value)).toEqual(['1'])
    expect(box).toHaveTextContent('Stage 2 always needs its own approval: drops an object')
  })

  it('offers no up-to choice when stage 1 is never-automatic', () => {
    const steps = [1, 2].map(n => planStep(n * 10, n, `i${n}`))
    const detail = proposedPlan({ steps,
      coverage: coverageFor(steps, { 1: { needs_own_approval: true, reason: 'x' } }) })
    const { box } = mount(detail)
    expect(within(box).queryByLabelText('Approve up to stage')).toBeNull()
    expect(within(box).getByRole('button', { name: 'Approve eligible stages' })).toBeEnabled()
    expect(box).toHaveTextContent('Plan approval covers stage 2')
    expect(box).not.toHaveTextContent(/Approve all 2 stages/)
  })

  it('shows no approve buttons for a plan with zero stages', () => {
    mount(proposedPlan({ steps: [], coverage: [] }))
    const box = screen.getByTestId('plan-approval')
    expect(within(box).queryAllByRole('button')).toHaveLength(0)
    expect(box).toHaveTextContent('This plan has no steps')
  })

  it('shows no controls for a plan that is not awaiting approval', () => {
    const detail = proposedPlan({ plan: { status: 'running' } })
    render(<PlanApproval detail={detail} database="orders" onDecided={() => {}}
      onChanged={() => {}} />)
    expect(screen.queryByTestId('plan-approval')).toBeNull()
  })

  it('a 409 content_changed says the approval was voided and reloads the plan', async () => {
    stubFetch(jsonResponse({ error: 'the plan changed after it was shown; review it again',
      code: 'content_changed' }, 409))
    const { box, onChanged, onDecided } = mount()
    await act(async () => {
      fireEvent.click(within(box).getByRole('button', { name: 'Approve all 3 stages' }))
    })
    expect(await within(box).findByRole('alert'))
      .toHaveTextContent('This plan changed after approval; approval voided')
    expect(onChanged).toHaveBeenCalledTimes(1)
    expect(onDecided).not.toHaveBeenCalled()
  })

  it('a 500 keeps the controls enabled and shows the error', async () => {
    stubFetch(jsonResponse({ error: 'could not approve the plan' }, 500))
    const { box, onChanged, onDecided } = mount()
    const all = within(box).getByRole('button', { name: 'Approve all 3 stages' })
    await act(async () => { fireEvent.click(all) })
    expect(await within(box).findByRole('alert'))
      .toHaveTextContent('could not approve the plan (500)')
    expect(all).toBeEnabled()
    expect(within(box).getByRole('button', { name: 'Approve step by step' })).toBeEnabled()
    expect(onChanged).not.toHaveBeenCalled()
    expect(onDecided).not.toHaveBeenCalled()
  })

  it('a network failure keeps the controls enabled with the error', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')))
    const { box } = mount()
    const all = within(box).getByRole('button', { name: 'Approve all 3 stages' })
    await act(async () => { fireEvent.click(all) })
    expect(await within(box).findByRole('alert')).toHaveTextContent('Failed to fetch')
    expect(all).toBeEnabled()
  })

  it('approve clicked twice sends one request', async () => {
    let release
    const fetch = vi.fn(() => new Promise(r => { release = r }))
    vi.stubGlobal('fetch', fetch)
    const { box, onDecided } = mount()
    const all = within(box).getByRole('button', { name: 'Approve all 3 stages' })
    fireEvent.click(all)
    fireEvent.click(all)
    fireEvent.click(within(box).getByRole('button', { name: 'Approve step by step' }))
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(all).toBeDisabled()
    expect(all).toHaveAttribute('aria-busy', 'true')
    await act(async () => { release(jsonResponse(approved)) })
    await waitFor(() => expect(onDecided).toHaveBeenCalledTimes(1))
    expect(fetch).toHaveBeenCalledTimes(1)
  })

  it('a viewer sees why it cannot approve, and no buttons', () => {
    const { box } = mount(proposedPlan(), { canReview: false })
    expect(within(box).queryAllByRole('button')).toHaveLength(0)
    expect(box).toHaveTextContent('Operators and admins approve plans')
  })
})

// ux-12: the plan's approval row is the sticky action bar on phones, as an
// approval card's is; a viewer or an empty plan has no bar.
describe('PlanApproval action bar', () => {
  it('puts the approval buttons in the sticky action bar', () => {
    const { box } = mount()
    const bar = within(box).getByTestId('plan-approval-actions')
    expect(bar).toHaveClass('approval-action-bar')
    expect(within(bar).getByRole('button', { name: 'Approve all 3 stages' }))
      .toBeInTheDocument()
    expect(within(bar).getByRole('button', { name: 'Approve step by step' }))
      .toBeInTheDocument()
  })

  it('has no action bar for a viewer', () => {
    const { box } = mount(proposedPlan(), { canReview: false })
    expect(within(box).queryByTestId('plan-approval-actions')).toBeNull()
    expect(box.querySelector('.approval-action-bar')).toBeNull()
  })
})

it('posts only the eligible list when approval has a gap', async () => {
  const steps = [1, 2, 3].map(n => planStep(n * 10, n, `i${n}`))
  const detail = proposedPlan({ steps,
    coverage: coverageFor(steps, { 2: { needs_own_approval: true, reason: 'separate' } }) })
  const fetch = stubFetch(jsonResponse(approved))
  const { box, onDecided } = mount(detail)
  expect(box).toHaveTextContent('Plan approval covers stages 1, 3')
  expect(box).toHaveTextContent('Stage 2 always needs its own approval')
  const button = within(box).getByRole('button', { name: 'Approve eligible stages' })
  expect(button).toHaveAccessibleDescription(/covers stages 1, 3/)
  expect(fetch).not.toHaveBeenCalled()
  fireEvent.click(button)
  await waitFor(() => expect(onDecided).toHaveBeenCalledTimes(1))
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(JSON.parse(fetch.mock.calls[0][1].body)).toEqual({
    plan_hash: PLAN_HASH, mode: 'step', action_ordinals: [1, 3],
  })
})

it('does not call plan approval a stage approval when all actions require their own', () => {
  const steps = [planStep(1, 1, 'i')]
  const detail = proposedPlan({ steps,
    coverage: coverageFor(steps, { 1: { needs_own_approval: true, reason: 'irreversible' } }) })
  const { box } = mount(detail)
  const button = within(box).getByRole('button', { name: 'Approve plan only' })
  expect(button).toHaveAccessibleDescription(/does not authorize any database action/i)
  expect(box).not.toHaveTextContent('Approve the stage')
  expect(box).toHaveTextContent('Stage 1 always needs its own approval')
})

it('names manual work independently and limits approval to automated stages', () => {
  const steps = [planStep(1, 1, 'i'), planStep(2, 2, 'op', { kind: 'operator' }),
    planStep(3, 3, 'check', { kind: 'check' })]
  const { box } = mount(proposedPlan({ steps }))
  expect(box).not.toHaveTextContent('Approve all 3 stages')
  const button = within(box).getByRole('button', { name: 'Approve eligible stages' })
  expect(button).toHaveAccessibleDescription(/covers stage 1.*operator.*stage 2/i)
  expect(box).toHaveTextContent(/checks can proceed/i)
})

it('never sends an expanding grant for a plan-only decision', async () => {
  const steps = [planStep(100, 1, 'held')]
  const detail = proposedPlan({ steps,
    coverage: coverageFor(steps, { 1: { needs_own_approval: true, reason: 'no model grant' } }) })
  const fetch = stubFetch(jsonResponse(approved))
  const { box, onDecided } = mount(detail)
  const approve = within(box).getByRole('button', { name: 'Approve plan only' })
  expect(within(box).getAllByRole('button')).toHaveLength(1)
  fireEvent.click(approve)
  await waitFor(() => expect(onDecided).toHaveBeenCalledTimes(1))
  expect(JSON.parse(fetch.mock.calls[0][1].body)).toEqual({ plan_hash: PLAN_HASH, mode: 'step' })
})

it('shows one real action, operator work and a distinct hold without duplicate choices', async () => {
  const steps = [planStep(101, 1, 'x', { action_type: 'analyze_table' }),
    planStep(102, 2, 'op', { kind: 'operator' }),
    planStep(103, 3, 'high', { action_type: 'alter_table' })]
  const detail = proposedPlan({ steps,
    coverage: coverageFor(steps, { 3: { needs_own_approval: true, reason: 'forward fix' } }) })
  const fetch = stubFetch(jsonResponse(approved))
  const { box, onDecided } = mount(detail)
  expect(box).toHaveTextContent('Stage 1 · Update query-planning statistics')
  expect(within(box).queryByLabelText('Approve up to stage')).toBeNull()
  const button = within(box).getByRole('button', { name: 'Approve eligible stages' })
  expect(button).toHaveAccessibleDescription(/covers stage 1.*operator.*stage 2/i)
  fireEvent.click(button)
  await waitFor(() => expect(onDecided).toHaveBeenCalledTimes(1))
  expect(JSON.parse(fetch.mock.calls[0][1].body)).toEqual({
    plan_hash: PLAN_HASH, mode: 'up_to', up_to: 1,
  })
})

it('offers shorter distinct action prefixes and skips intervening checks', async () => {
  const steps = [planStep(1, 1, 'first'), planStep(2, 2, 'check', { kind: 'check' }),
    planStep(3, 3, 'op', { kind: 'operator' }), planStep(4, 4, 'fourth'),
    planStep(5, 5, 'last')]
  const detail = proposedPlan({ steps,
    coverage: coverageFor(steps, { 5: { needs_own_approval: true } }) })
  const fetch = stubFetch(jsonResponse(approved))
  const { box, onDecided } = mount(detail)
  const select = within(box).getByLabelText('Approve up to stage')
  expect([...select.options].map(o => o.value)).toEqual(['1'])
  fireEvent.click(within(box).getByRole('button', { name: 'Approve eligible stages' }))
  await waitFor(() => expect(onDecided).toHaveBeenCalledTimes(1))
  expect(JSON.parse(fetch.mock.calls[0][1].body)).toEqual({
    plan_hash: PLAN_HASH, mode: 'up_to', up_to: 4,
  })
})

it('records a single action after an earlier hold without authorizing that hold', async () => {
  const steps = [planStep(1, 1, 'first'), planStep(2, 2, 'second')]
  const detail = proposedPlan({ steps,
    coverage: coverageFor(steps, { 1: { needs_own_approval: true } }) })
  const fetch = stubFetch(jsonResponse(approved))
  const { box, onDecided } = mount(detail)
  fireEvent.click(within(box).getByRole('button', { name: 'Approve eligible stages' }))
  await waitFor(() => expect(onDecided).toHaveBeenCalledTimes(1))
  expect(JSON.parse(fetch.mock.calls[0][1].body)).toEqual({
    plan_hash: PLAN_HASH, mode: 'step', action_ordinals: [2],
  })
})

function prior(ordinal, patch = {}) {
  return { ordinal, step_id: 69 + ordinal, plan_id: 7, plan_hash: PLAN_HASH,
    approver_user_id: 29, via: 'cli', ...patch }
}

it('names independent approvals before release and sends exactly the visible set', async () => {
  const detail = proposedPlan({ step_approvals: [
    prior(3), prior(2, { voided_at: '2026-10-10T10:00:00Z' }),
    prior(2, { plan_hash: 'superseded' }), prior(1),
  ] })
  const fetch = stubFetch(jsonResponse(approved))
  const { box, onDecided } = mount(detail)
  const alert = within(box).getByRole('note')
  expect(alert).toHaveTextContent(/stages 1, 3.*already.*approved/i)
  expect(alert).toHaveTextContent(/can proceed.*even.*step by step/i)
  expect(alert).not.toHaveTextContent(/stage 2/)
  const button = within(box).getByRole('button', { name: 'Approve step by step' })
  expect(button).toHaveAccessibleDescription(/already.*approved/i)
  fireEvent.click(button)
  await waitFor(() => expect(onDecided).toHaveBeenCalledTimes(1))
  const init = fetch.mock.calls[0][1]
  expect(init.headers['X-Pg-Sage-Reviewed-Steps']).toBe('1,3')
  expect(JSON.parse(init.body)).toEqual({ plan_hash: PLAN_HASH, mode: 'step' })
})

it.each(['approvals_changed', 'not_pending', 'invalid_action_ordinals'])(
  'reloads an out-of-date decision without claiming a prior approval was voided (%s)', async code => {
    const fetch = stubFetch(jsonResponse({ code, error: 'Review the updated approvals.' }, 409))
    const { box, onChanged, onDecided } = mount()
    fireEvent.click(within(box).getByRole('button', { name: 'Approve all 3 stages' }))
    await waitFor(() => expect(onChanged).toHaveBeenCalledTimes(1))
    expect(onDecided).not.toHaveBeenCalled()
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(fetch.mock.calls[0][1].headers['X-Pg-Sage-Reviewed-Steps']).toBe('none')
    expect(within(box).getByRole('alert')).toHaveTextContent(/review.*approval/i)
    expect(box).not.toHaveTextContent('approval voided')
  })

it('puts the exact destination next to the plan decision after a long scroll', () => {
  const { box } = mount(proposedPlan({ database: 'Blue #2',
    plan: { id: '9223372036854775400' } }))
  expect(box).toHaveTextContent('Blue #2 · Plan #9223372036854775400')
})

it('shows already approved work even when everything else needs an independent decision', () => {
  const steps = [planStep(70, 1, 'held')]
  const detail = proposedPlan({ steps, step_approvals: [prior(1)],
    coverage: coverageFor(steps, { 1: { needs_own_approval: true, reason: 'restart' } }) })
  const { box } = mount(detail)
  expect(box).toHaveTextContent(/stage 1.*already.*approved/i)
  expect(box).not.toHaveTextContent('Stage 1 always needs its own approval')
  expect(box).not.toHaveTextContent('Plan approval does not authorize any database action')
  expect(within(box).getByRole('button', { name: 'Approve plan only' }))
    .toHaveAccessibleDescription(/can proceed/i)
})

const unreadable = [false, [null], [prior(0)], [prior(4)], [prior(1), prior(1)], [prior('1')]]
it.each(unreadable.map(value => [value]))(
  'withholds approval if the independent decision list cannot be read (%j)', step_approvals => {
    const { box } = mount(proposedPlan({ step_approvals }))
    expect(within(box).getByRole('alert')).toHaveTextContent(/approval.*refresh/i)
    expect(within(box).queryByRole('button')).toBeNull()
  })

it('keeps the covered statement and available reversal beside a mixed decision', () => {
  const steps = [planStep(1, 1, 'idx_mixed'), planStep(2, 2, 'hold')]
  const { box } = mount(proposedPlan({ steps,
    coverage: coverageFor(steps, { 2: { needs_own_approval: true } }) }))
  expect(box).toHaveTextContent('CREATE INDEX CONCURRENTLY idx_mixed ON public.orders')
  expect(box).toHaveTextContent('DROP INDEX CONCURRENTLY public.idx_mixed')
  expect(box).not.toHaveTextContent('CREATE INDEX CONCURRENTLY hold')
  expect(box).not.toHaveTextContent(/guaranteed to (stop|undo)/i)
})
