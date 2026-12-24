import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { stubFetch } from '../test/fetchStub'
import { gradedRun } from '../test/reviewFixtures'
import { ReviewPage } from './ReviewPage'

// Keep the real polling hook and API client. Both databases have run 8, so a run ID
// alone cannot protect a new selection from an old control or read receipt.
const orders = '/api/v1/databases/orders/review'
const east = '/api/v1/databases/east%20coast/review'
const pause = orders + '/runs/8/pause'
const viewed = orders + '/runs/12/viewed'
const admin = { id: 1, role: 'admin' }
const viewer = { id: 2, role: 'viewer' }
const advance = ms => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
const paths = method => fetch.mock.calls
  .filter(([, init]) => (init.method || 'GET') === method)
  .map(([path]) => path)

beforeEach(() => vi.useFakeTimers())
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

function review(db, user = admin, suffix = '') {
  const route = '/review?db=' + encodeURIComponent(db) + suffix
  return <ReviewPage route={route} database={db} user={user} />
}

function run(reason, state = 'queued') {
  return { run_id: 8, state, reason }
}

function routes(overrides) {
  stubFetch({
    [orders + '/scorecard']: { json: null },
    [east + '/scorecard']: { json: null },
    [orders + '/grade']: { json: { investigation: run('Orders evidence') } },
    ...overrides,
  })
}

it.each([200, 409, 403])(
  'keeps the new grade request alive when the previous pause settles with %i',
  async status => {
    const control = Promise.withResolvers()
    const next = Promise.withResolvers()
    routes({
      ['POST ' + pause]: () => control.promise,
      [east + '/grade']: () => next.promise,
    })
    const page = render(review('orders'))
    await advance(0)
    const button = screen.getByRole('button', { name: 'Pause investigation' })
    fireEvent.click(button)
    expect(button).toBeDisabled()
    expect(paths('POST')).toEqual([pause])

    page.rerender(review('east coast', viewer))
    expect(screen.queryByText('Orders evidence')).toBeNull()
    const [, request] = fetch.mock.calls.find(([path]) => path === east + '/grade')
    control.resolve({ status, json: status === 200 ? {} : { error: 'Old pause refused' } })
    await advance(0)
    expect(request.signal.aborted).toBe(false)
    expect(paths('GET').filter(path => path.endsWith('/grade')))
      .toEqual([orders + '/grade', east + '/grade'])

    next.resolve({ json: { investigation: run('East evidence') } })
    await advance(0)
    expect(screen.getByText('East evidence')).toBeVisible()
    expect(screen.queryByText(/Old pause refused|Investigation paused/)).toBeNull()
    expect(screen.queryByRole('button', { name: /investigation/i })).toBeNull()
    expect(screen.getByRole('link', { name: 'Investigation link' }))
      .toHaveAttribute('href', '#/review?db=east%20coast&run=8')
    expect(paths('POST')).toEqual([pause])
  },
)

it.each([200, 409])('refreshes a settled pause in the original view on %i', async status => {
  const before = run('Orders evidence')
  const after = run('Operator hold', 'waiting_operator')
  routes({
    [orders + '/grade']: [before, after].map(investigation => ({ json: { investigation } })),
    ['POST ' + pause]: { status, json: status === 200 ? {} : { error: 'Already paused' } },
  })
  render(review('orders'))
  await advance(0)
  fireEvent.click(screen.getByRole('button', { name: 'Pause investigation' }))
  await advance(0)
  expect(paths('POST')).toEqual([pause])
  expect(paths('GET').filter(path => path.endsWith('/grade')))
    .toEqual([orders + '/grade', orders + '/grade'])
  expect(screen.getByText('Operator hold')).toBeVisible()
  expect(screen.getByRole('button', { name: 'Resume investigation' })).toBeEnabled()
  const notice = status === 200 ? 'Investigation paused.' : 'Already paused (409)'
  expect(screen.getByText(notice)).toBeVisible()
})

it('never retries a failed read receipt under the next signed-in user', async () => {
  const receipt = Promise.withResolvers()
  routes({
    [orders + '/grade']: { json: { latest: gradedRun() } },
    ['POST ' + viewed]: [() => receipt.promise, { status: 204 }],
    [east + '/grade']: { json: { investigation: run('East evidence') } },
  })
  const first = render(review('orders'))
  await advance(0)
  expect(paths('POST')).toEqual([viewed])
  first.unmount()
  render(review('east coast', viewer))
  await advance(0)
  expect(screen.getByText('East evidence')).toBeVisible()

  receipt.resolve({ status: 503, json: { error: 'Receipt unavailable' } })
  await advance(0)
  await advance(1001)
  expect(paths('POST')).toEqual([viewed])
  expect(screen.getByText('East evidence')).toBeVisible()
})

it('keeps a linked investigation scoped when the earlier database answers last', async () => {
  const old = Promise.withResolvers()
  const record = '/runs/8'
  stubFetch({
    [orders + record]: () => old.promise,
    [east + record]: { json: run('East evidence', 'waiting_operator') },
  })
  const page = render(review('orders', admin, '&run=8'))
  const [, first] = fetch.mock.calls[0]
  page.rerender(review('east coast', viewer, '&run=8'))
  await advance(0)
  expect(first.signal.aborted).toBe(true)
  expect(screen.getByText('East evidence')).toBeVisible()
  old.resolve({ json: run('Orders evidence') })
  await advance(0)
  expect(screen.getByText('East evidence')).toBeVisible()
  expect(screen.queryByText('Orders evidence')).toBeNull()
  expect(screen.queryByRole('button', { name: /investigation/i })).toBeNull()
  expect(screen.getByRole('link', { name: 'Latest review' }))
    .toHaveAttribute('href', '#/review?db=east%20coast')
  expect(paths('GET')).toEqual([orders + record, east + record])
  expect(paths('POST')).toEqual([])
})

it.each([204, 503])('shares an in-flight receipt across a return and handles %i once',
  async status => {
    const receipt = Promise.withResolvers()
    routes({
      [orders + '/grade']: { json: { latest: gradedRun() } },
      [east + '/grade']: { json: { investigation: run('East evidence') } },
      ['POST ' + viewed]: [() => receipt.promise, { status: 204 }],
    })
    const page = render(review('orders'))
    await advance(0)
    page.rerender(review('east coast'))
    await advance(0)
    expect(screen.getByText('East evidence')).toBeVisible()
    page.rerender(review('orders'))
    await advance(0)
    expect(screen.getByTestId('grade-card')).toHaveTextContent('#12')
    expect(paths('POST')).toEqual([viewed])
    receipt.resolve({ status })
    await advance(0)
    await advance(1001)
    await advance(2000)
    expect(paths('POST')).toEqual(status === 204 ? [viewed] : [viewed, viewed])
  })

it('retires a failed attempt when switching databases before its retry', async () => {
  routes({
    [orders + '/grade']: { json: { latest: gradedRun() } },
    [east + '/grade']: { json: { investigation: run('East evidence') } },
    ['POST ' + viewed]: [{ status: 503 }, { status: 204 }],
  })
  const page = render(review('orders'))
  await advance(0)
  page.rerender(review('east coast'))
  await advance(1001)
  expect(screen.getByText('East evidence')).toBeVisible()
  expect(paths('POST')).toEqual([viewed])
  page.rerender(review('orders'))
  await advance(1001)
  expect(screen.getByTestId('grade-card')).toHaveTextContent('#12')
  expect(paths('POST')).toEqual([viewed, viewed])
})

it('defers the retry while hidden and never repeats it on later focus', async () => {
  const state = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
  try {
    routes({
      [orders + '/grade']: { json: { latest: gradedRun() } },
      ['POST ' + viewed]: [{ status: 503 }, { status: 204 }],
    })
    render(review('orders'))
    await advance(0)
    state.mockReturnValue('hidden')
    await advance(1100)
    expect(paths('POST')).toEqual([viewed])
    state.mockReturnValue('visible')
    act(() => document.dispatchEvent(new Event('visibilitychange')))
    await advance(0)
    act(() => document.dispatchEvent(new Event('visibilitychange')))
    await advance(1100)
    expect(paths('POST')).toEqual([viewed, viewed])
  } finally {
    state.mockRestore()
  }
})
