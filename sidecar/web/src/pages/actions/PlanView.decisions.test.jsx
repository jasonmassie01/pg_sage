import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { PlanView } from './PlanView'
import { jsonResponse, PLAN_HASH, proposedPlan, withStates } from './planTestData'

const approve = 'Approve all 3 stages'
const reject = 'Reject plan'
const button = name => screen.getByRole('button', { name })

function deferred() {
  let resolve
  const promise = new Promise(done => { resolve = done })
  return { promise, resolve }
}

function show(detail, { mode = 'advisory', canReview = true, hold = false } = {}) {
  const posts = []
  const refresh = deferred()
  const result = deferred()
  vi.stubGlobal('fetch', vi.fn(async (url, opts) => {
    if (opts?.method === 'POST') {
      posts.push({ url, body: JSON.parse(opts.body) })
      return result.promise
    }
    if (hold && posts.length) return refresh.promise
    return jsonResponse(detail)
  }))
  render(<PlanView id="7" database="orders" canReview={canReview} pollMs={0}
    modeForDatabase={() => mode} />)
  return { posts, result, refresh }
}

afterEach(() => vi.unstubAllGlobals())

it.each([[approve, reject], [reject, approve]])(
  'locks competing decisions while sending %s and refreshing', async (chosen, competing) => {
    const { posts, result, refresh } = show(proposedPlan(), { hold: true })
    fireEvent.change(await screen.findByLabelText('Decision reason'), {
      target: { value: 'Change window closed' },
    })
    expect(button(competing)).toBeEnabled()
    fireEvent.click(button(chosen))
    expect(button(competing)).toBeDisabled()
    fireEvent.click(button(competing))
    expect(posts).toHaveLength(1)
    const action = chosen === approve ? 'approve' : 'reject'
    expect(posts[0].url).toBe('/api/v1/plans/7/' + action + '?database=orders')
    await act(async () => result.resolve(jsonResponse({ ok: true })))
    expect(button(competing)).toBeDisabled()
    const status = chosen === approve ? 'approved' : 'rejected'
    await act(async () => refresh.resolve(jsonResponse(withStates(proposedPlan(), status, {}))))
    expect(screen.queryByRole('button', { name: competing })).toBeNull()
    expect(posts).toHaveLength(1)
  })

function live() {
  const data = withStates(proposedPlan(), 'approved', {})
  data.approvals = [{ plan_id: 7, plan_hash: PLAN_HASH, mode: 'step' }]
  return data
}

it('disables cancellation during stage approval and releases the lock on a refusal', async () => {
  const { posts, result } = show(live())
  const cancel = await screen.findByRole('button', { name: 'Cancel plan' })
  fireEvent.click(button('Approve stage 2'))
  expect(cancel).toBeDisabled()
  expect(button('Approve stage 1')).toBeDisabled()
  expect(posts).toEqual([{ url: '/api/v1/plans/7/steps/71/approve?database=orders',
    body: { plan_hash: PLAN_HASH } }])
  await act(async () => result.resolve(jsonResponse({ error: 'window closed' }, 403)))
  expect(screen.getByRole('alert')).toHaveTextContent('window closed (403)')
  expect(cancel).toBeEnabled()
})

it('reports a failed approval without leaving the review locked', async () => {
  const { result } = show(proposedPlan())
  fireEvent.click(await screen.findByRole('button', { name: approve }))
  await act(async () => result.resolve(jsonResponse({ error: 'Permission denied' }, 403)))
  await waitFor(() => expect(button(approve)).toBeEnabled())
  expect(screen.getByRole('alert')).toHaveTextContent('Permission denied (403)')
})

function manual(status, state) {
  const data = withStates(live(), status, { 1: { state } })
  Object.assign(data.plan.steps[0], {
    kind: 'operator', action_type: null, proposed_sql: null, rollback_sql: null,
    operator_command: 'change memory in the provider console',
    operator_revert: 'restore the prior value',
  })
  return data
}

it.each([
  ['proposed', 'pending', {}],
  ['running', 'pending', {}],
  ['halted', 'awaiting_operator', {}],
  ['running', 'awaiting_operator', { mode: 'observation' }],
  ['running', 'awaiting_operator', { canReview: false }],
  ['completed', 'executed', {}],
])('labels operator instructions as reference on %s / %s (%j)', async (status, state, opts) => {
  const { posts } = show(manual(status, state), opts)
  const row = await screen.findByTestId('plan-stage-1')
  expect(row).toHaveTextContent('change memory in the provider console')
  expect(row).toHaveTextContent('restore the prior value')
  expect(row).toHaveTextContent(/reference only/i)
  expect(row).not.toHaveTextContent(/you run this|you to run it|to undo it, run/i)
  expect(posts).toHaveLength(0)
})

it('names the operator action only when it is waiting with a live approval', async () => {
  show(manual('running', 'awaiting_operator'))
  const row = await screen.findByTestId('plan-stage-1')
  expect(row).toHaveTextContent('You run this')
  expect(row).not.toHaveTextContent(/reference only/i)
})

it.each([
  ['coverage reason', d => { d.coverage[0].reason = {} }],
  ['guardrails', d => { d.plan.steps[0].guardrails = [null] }],
  ['step state', d => { d.plan.steps[0].runtime.state_reason = {} }],
  ['dependency', d => { d.plan.edges = [null] }],
  ['goal', d => { d.plan.goal = [] }],
  ['verification', d => { d.plan.steps[0].landing = { setting: {} } }],
])('fails closed on an unreadable %s', async (_, change) => {
  const data = proposedPlan()
  change(data)
  const { posts } = show(data)
  expect(await screen.findByRole('alert')).toHaveTextContent(/could not verify/i)
  expect(screen.queryByRole('button', { name: approve })).toBeNull()
  expect(posts).toHaveLength(0)
})

it('reconciles a lost response before a second decision can be made', async () => {
  const { result, refresh, posts } = show(proposedPlan(), { hold: true })
  fireEvent.click(await screen.findByRole('button', { name: approve }))
  await act(async () => result.resolve(Promise.reject(new TypeError('offline'))))
  expect(screen.getByRole('alert')).toHaveTextContent(/could not confirm.*offline/i)
  expect(button(approve)).toBeDisabled()
  expect(fetch.mock.calls.at(-1)[0]).toBe('/api/v1/plans/7?database=orders')
  await act(async () => refresh.resolve(jsonResponse(withStates(proposedPlan(), 'approved', {}))))
  expect(screen.queryByRole('button', { name: approve })).toBeNull()
  expect(posts).toHaveLength(1)
})
