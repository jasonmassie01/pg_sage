import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { PlanView } from './PlanView'
import { jsonResponse, PLAN_HASH, proposedPlan, withStates } from './planTestData'

// Independent users and the timestamp race are covered against real PostgreSQL in
// e2e/senior-dba.cjs and changeplan. Exercise transitions here with polling disabled.
const all = 'Approve all 3 stages'
const rejected = () => withStates(proposedPlan(), 'rejected', {})
const refused = { code: 'not_pending', error: 'the plan is not awaiting approval in its status' }
const dialog = (database = 'orders', id = '7') =>
  <PlanView id={id} database={database} canReview pollMs={0} />
const approve = name => screen.findByRole('button', { name })

function submit(next, reply = refused, first = proposedPlan()) {
  const state = { current: first, writes: [], reads: [] }
  vi.stubGlobal('fetch', vi.fn(async (url, init = {}) => {
    if (init.method === 'POST') {
      state.writes.push([url, JSON.parse(init.body)])
      state.current = next
      if (reply instanceof Error) throw reply
      if (reply instanceof Response) return reply
      return jsonResponse(await reply, 409)
    }
    state.reads.push(url)
    return state.current instanceof Response ? state.current.clone() : jsonResponse(state.current)
  }))
  return Object.assign(state, render(dialog()))
}

function granted() {
  const base = proposedPlan()
  return {
    ...withStates(base, 'approved', {}),
    approvals: [{ id: 42, plan_id: 7, mode: 'step', plan_hash: PLAN_HASH }],
  }
}

afterEach(() => vi.unstubAllGlobals())

it.each(['rejected', 'cancelled', 'approved', 'running'])(
  'keeps the actual refusal after a refresh to %s, with no repeat post', async status => {
    const state = submit(withStates(proposedPlan(), status, {}))
    fireEvent.click(await approve(all))
    const label = status[0].toUpperCase() + status.slice(1)
    await waitFor(() => expect(screen.getByTestId('plan-header')).toHaveTextContent(label))
    expect(screen.getByRole('alert')).toHaveTextContent('not awaiting approval in its status (409)')
    expect(screen.getByRole('alert')).not.toHaveTextContent(/voided|retry/i)
    expect(screen.queryByRole('button', { name: /^Approve/ })).toBeNull()
    expect(state.writes).toEqual([['/api/v1/plans/7/approve?database=orders',
      { mode: 'all', plan_hash: PLAN_HASH }]])
    expect(state.reads).toHaveLength(2)
  })

it('retains a refused approval and a failed refresh as distinct facts', async () => {
  const state = submit(jsonResponse({ error: 'source timeout' }, 503))
  fireEvent.click(await approve(all))
  await screen.findByText(/source timeout/)
  expect(screen.getByTestId('plan-view')).toHaveTextContent(/not awaiting approval.*409/)
  expect(screen.queryByRole('button', { name: /^Approve/ })).toBeNull()
  expect(state.writes).toHaveLength(1)
})

it('preserves uncertainty if the command response was lost and the plan closed', async () => {
  const state = submit(rejected(), new TypeError('connection interrupted'))
  fireEvent.click(await approve(all))
  await waitFor(() => expect(screen.getByTestId('plan-header')).toHaveTextContent('Rejected'))
  expect(screen.getByRole('alert')).toHaveTextContent('Could not confirm the decision.')
  expect(screen.getByRole('alert')).toHaveTextContent('connection interrupted')
  expect(state.writes).toHaveLength(1)
})

it.each(['step_not_pending', 'not_approved', 'not_pending'])(
  'rechecks the plan immediately after a %s refusal of an individual stage', async code => {
    const reply = { code, error: 'the step has started or ended' }
    const state = submit(withStates(granted(), 'cancelled', {}), reply, granted())
    fireEvent.click(await approve('Approve stage 2'))
    await waitFor(() => expect(screen.getByTestId('plan-header')).toHaveTextContent('Cancelled'))
    expect(screen.getByRole('alert')).toHaveTextContent(/stage 2.*started or ended.*409/i)
    expect(screen.queryByRole('button', { name: /^Approve/ })).toBeNull()
    expect(state.writes).toEqual([['/api/v1/plans/7/steps/71/approve?database=orders',
      { plan_hash: PLAN_HASH }]])
    expect(state.reads).toHaveLength(2)
  })

it.each([['other', '7'], ['orders', '8']])(
  'clears the last failed stage when moving to %s plan %s', async (database, id) => {
    const reply = { code: 'step_not_pending', error: 'the step has started or ended' }
    const first = granted()
    const state = submit(first, reply, first)
    const button = await approve('Approve stage 2')
    await act(async () => { fireEvent.click(button) })
    expect(await screen.findByRole('alert')).toHaveTextContent('the step has started or ended')
    state.current = proposedPlan({ database, plan: { id: Number(id) } })
    state.rerender(dialog(database, id))
    await approve(all)
    expect(screen.getByTestId('plan-header')).toHaveTextContent(database + ' · Plan #' + id)
    expect(screen.queryByRole('alert')).toBeNull()
    expect(state.writes).toHaveLength(1)
  })

it.each([null, {}, { code: 'not_pending', error: 123 }])(
  'shows the HTTP refusal without making up a reason for %j', async reply => {
    const state = submit(rejected(), reply)
    fireEvent.click(await approve(all))
    expect(await screen.findByRole('alert')).toHaveTextContent('Request failed (409)')
    expect(screen.getByRole('alert')).not.toHaveTextContent(/voided/)
    expect(state.writes).toHaveLength(1)
  })

it('a 409 with an unreadable body still refreshes and stops offering approval', async () => {
  const state = submit(rejected(), new Response('invalid [', { status: 409 }))
  fireEvent.click(await approve(all))
  await waitFor(() => expect(screen.getByTestId('plan-header')).toHaveTextContent('Rejected'))
  expect(screen.getByRole('alert')).toHaveTextContent('Request failed (409)')
  expect(screen.queryByRole('button', { name: /^Approve/ })).toBeNull()
  expect(state.reads).toHaveLength(2)
  expect(state.writes).toHaveLength(1)
})

it('shows an updated grant refusal and a reason to inspect it before another click', async () => {
  const code = 'approvals_changed'
  const state = submit(proposedPlan(), { code, error: 'separate approvals changed' })
  fireEvent.click(await approve(all))
  const text = await screen.findByRole('alert')
  expect(text).toHaveTextContent('separate approvals changed (409)')
  expect(text).toHaveTextContent(/review.*updated approvals/i)
  expect(text).not.toHaveTextContent(/voided|rejected/)
  await waitFor(() => expect(screen.getByRole('button', { name: all })).toBeEnabled())
  expect(state.reads).toHaveLength(2)
  expect(state.writes).toHaveLength(1)
})

it('drops an earlier warning when an operator returns under a different scope', async () => {
  const state = submit(rejected())
  fireEvent.click(await approve(all))
  await screen.findByText(/not awaiting approval in its status/)
  state.current = proposedPlan({ database: 'next' })
  state.rerender(dialog('next'))
  await approve(all)
  expect(screen.getByTestId('plan-header')).toHaveTextContent('next · Plan #7')
  expect(screen.queryByRole('alert')).toBeNull()
  expect(state.writes).toHaveLength(1)
})

it('keeps the competing refusal if a rejection is refused and the next read fails', async () => {
  const state = submit(jsonResponse({ error: 'source timeout' }, 503))
  fireEvent.change(await screen.findByLabelText('Decision reason'), {
    target: { value: 'Wrong window' },
  })
  fireEvent.click(await approve('Reject plan'))
  await screen.findByText(/source timeout/)
  expect(screen.getByTestId('plan-view')).toHaveTextContent(/not awaiting approval.*409/)
  expect(screen.queryByRole('button', { name: 'Reject plan' })).toBeNull()
  expect(state.writes).toEqual([['/api/v1/plans/7/reject?database=orders',
    { reason: 'Wrong window' }]])
})

it.each([all, 'Approve stage 2'])(
  'ignores a late %s response once the operator opens another database', async name => {
    let complete
    const delayed = new Promise(done => { complete = done })
    const state = submit(rejected(), delayed, name === all ? proposedPlan() : granted())
    fireEvent.click(await approve(name))
    state.current = proposedPlan({ database: 'next' })
    state.rerender(dialog('next'))
    const next = await approve(all)
    expect(screen.getByTestId('plan-header')).toHaveTextContent('next · Plan #7')
    await act(async () => { complete(refused) })
    expect(next).toBeEnabled()
    expect(screen.getByTestId('plan-header')).toHaveTextContent('next · Plan #7')
    expect(screen.queryByRole('alert')).toBeNull()
    expect(state.writes).toHaveLength(1)
    expect(state.reads).toEqual([
      '/api/v1/plans/7?database=orders', '/api/v1/plans/7?database=next',
    ])
  })

it('removes a failed stage notice on losing review access', async () => {
  const first = granted()
  const state = submit(first, refused, first)
  fireEvent.click(await approve('Approve stage 2'))
  expect(await screen.findByRole('alert')).toHaveTextContent('not awaiting approval')
  state.rerender(<PlanView id="7" database="orders" canReview={false} pollMs={0} />)
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.queryByRole('button', { name: /^Approve/ })).toBeNull()
  expect(state.writes).toHaveLength(1)
})

it('labels an uncertain stage decision and reads once before showing the new state', async () => {
  const closed = withStates(granted(), 'cancelled', {})
  const state = submit(closed, new TypeError('stage reply lost'), granted())
  fireEvent.click(await approve('Approve stage 2'))
  await waitFor(() => expect(screen.getByTestId('plan-header')).toHaveTextContent('Cancelled'))
  const alert = screen.getByRole('alert')
  expect(alert).toHaveTextContent(/stage 2.*could not confirm.*stage reply lost/i)
  expect(alert).not.toHaveTextContent(/refused|voided/i)
  expect(screen.queryByRole('button', { name: /^Approve/ })).toBeNull()
  expect(state.reads).toHaveLength(2)
  expect(state.writes).toHaveLength(1)
})
