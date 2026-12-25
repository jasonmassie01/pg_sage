import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { PlanDecisions } from './PlanDecisions'
import { PLAN_HASH } from './planTestData'

// Cancelling a plan stops its waiting stages for good, so it asks first and
// names the plan and database. Reject keeps its required reason; Resume is
// not destructive and stays one click. No concurrent access tests: the
// in-flight guard is a ref shared by every decision of one plan.

let posts
beforeEach(() => {
  posts = []
  vi.stubGlobal('fetch', vi.fn(async (url, init = {}) => {
    posts.push({ url, body: JSON.parse(init.body) })
    return new Response('{}', { status: 200 })
  }))
})
afterEach(() => vi.unstubAllGlobals())

const updated = '2026-12-19T05:46:02.771324Z'
const detail = status => ({
  plan: { id: 7, status, steps: [], updated_at: updated, plan_hash: PLAN_HASH },
  plan_hash: PLAN_HASH,
})

function view(status = 'approved', refetch = vi.fn()) {
  render(<PlanDecisions detail={detail(status)} database="orders" refetch={refetch} />)
  return refetch
}

describe('Cancel plan', () => {
  it('asks for confirmation naming the plan, the database and the consequence', () => {
    view()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel plan' }))
    const dialog = screen.getByRole('dialog', { name: 'Cancel plan #7 on orders?' })
    expect(dialog).toHaveTextContent('cannot be resumed')
    expect(posts).toEqual([])
  })

  it('sends nothing when the dialog is dismissed', () => {
    const refetch = view()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel plan' }))
    fireEvent.click(screen.getByTestId('confirm-dialog-cancel'))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(posts).toEqual([])
    expect(refetch).not.toHaveBeenCalled()
  })

  it('posts the cancel with the reason exactly once after confirmation', async () => {
    const refetch = view()
    fireEvent.change(screen.getByLabelText('Decision reason'),
      { target: { value: ' wrong table ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Cancel plan' }))
    await act(async () => { fireEvent.click(screen.getByTestId('confirm-dialog-confirm')) })
    expect(posts).toEqual([{ url: '/api/v1/plans/7/cancel?database=orders',
      body: { reason: 'wrong table' } }])
    expect(refetch).toHaveBeenCalledTimes(1)
  })

  it('resumes a halted plan on one click', async () => {
    view('halted')
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Resume plan' }))
    })
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(posts).toEqual([{ url: '/api/v1/plans/7/resume?database=orders',
      body: { plan_hash: PLAN_HASH } }])
  })
})

const press = name => fireEvent.click(screen.getByRole('button', { name }))
const reason = () => screen.getByLabelText('Decision reason')
const editReason = () => fireEvent.change(reason(), { target: { value: 'Already addressed' } })

it.each([
  ['reject', 'proposed', 'Reject plan'],
  ['resume', 'halted', 'Resume plan'],
  ['cancel', 'approved', 'Cancel plan'],
])('binds %s to the displayed content and exact update time', async (path, status, label) => {
  const refresh = view(status)
  editReason()
  await act(async () => { press(label) })
  if (path === 'cancel') {
    await act(async () => { fireEvent.click(screen.getByTestId('confirm-dialog-confirm')) })
  }
  expect(posts).toHaveLength(1)
  expect(posts[0].url).toBe(`/api/v1/plans/7/${path}?database=orders`)
  const headers = new Headers(fetch.mock.calls[0][1].headers)
  expect(headers.get('X-Pg-Sage-Reviewed-Plan')).toBe(PLAN_HASH + '@' + updated)
  expect(headers.has('X-Pg-Sage-Reviewed-Steps')).toBe(false)
  expect(refresh).toHaveBeenCalledTimes(1)
})

it.each([null, '', 8, 'today', '2026-15-15T99:88:99Z', '0001-01-01T00:00:00Z',
  '2026-12-19T05:46:02.771324Z\nfoo', '2026-12-21T01:02:03.1234567899Z'])(
  'holds decisions for an unavailable revision %j', value => {
    const current = detail('halted')
    current.plan.updated_at = value
    render(<PlanDecisions detail={current} database="orders" refetch={vi.fn()} />)
    expect(screen.getByText(/refresh.*revision|revision.*refresh/i)).toBeVisible()
    expect(screen.getByRole('button', { name: 'Resume plan' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Cancel plan' })).toBeDisabled()
    expect(fetch).not.toHaveBeenCalled()
  })

it.each(['', undefined, 'foo', 'AB'.repeat(32), 'ab'.repeat(32)])(
  'cannot reject an unbound revision %j', hash => {
    const current = { ...detail('proposed'), plan_hash: hash }
    render(<PlanDecisions detail={current} database="orders" refetch={vi.fn()} />)
    editReason()
    expect(screen.getByRole('button', { name: 'Reject plan' })).toBeDisabled()
    expect(fetch).not.toHaveBeenCalled()
  })

it('does not carry a cancellation or its reason into a later revision of the same plan',
  async () => {
    const ui = current => <PlanDecisions detail={current} database="orders" refetch={vi.fn()} />
    const rendered = render(ui(detail('approved')))
    editReason()
    press('Cancel plan')
    expect(screen.getByRole('dialog')).toHaveTextContent('cannot be resumed')
    const later = detail('approved')
    later.plan.updated_at = '2026-12-19T05:46:02.771325Z'
    await act(async () => rendered.rerender(ui(later)))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(reason()).toHaveValue('')
    expect(fetch).not.toHaveBeenCalled()
  })

it('retains the refusal after the replacement plan arrives and never resends', async () => {
  fetch.mockResolvedValueOnce(new Response(JSON.stringify({ code: 'content_changed',
    error: 'plan has changed' }), { status: 409 }))
  const current = detail('halted')
  const newer = detail('halted')
  newer.plan.updated_at = '2026-12-19T05:46:02.771799+00:00'
  let rerender
  const ui = snapshot => <PlanDecisions detail={snapshot} database="orders"
    refetch={() => rerender(ui(newer))} />
  const mounted = render(ui(current))
  rerender = mounted.rerender
  await act(async () => { press('Resume plan') })
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(screen.getByRole('alert')).toHaveTextContent(/changed.*review/i)
  expect(screen.getByRole('button', { name: 'Resume plan' })).toBeEnabled()
})

it('blocks repeat decisions until a missing response has been reconciled', async () => {
  fetch.mockRejectedValueOnce(new Error('connection lost after submission'))
  const refresh = vi.fn()
  view('proposed', refresh)
  editReason()
  await act(async () => { press('Reject plan') })
  expect(screen.getByRole('alert')).toHaveTextContent(/could not confirm.*connection lost/i)
  expect(screen.getByRole('alert')).toHaveTextContent('Check the latest plan before retrying')
  expect(refresh).toHaveBeenCalledTimes(1)
  expect(fetch).toHaveBeenCalledTimes(1)
})

it('keeps the typed refusal message visible for denied access', async () => {
  fetch.mockResolvedValueOnce(new Response(JSON.stringify({ error: 'Permission denied' }),
    { status: 403 }))
  const refresh = view('halted')
  await act(async () => { press('Resume plan') })
  expect(screen.getByRole('alert')).toHaveTextContent('Permission denied (403)')
  expect(refresh).toHaveBeenCalledTimes(1)
  expect(fetch).toHaveBeenCalledTimes(1)
})
