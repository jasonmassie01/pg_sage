import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { scorecardFixture } from '../test/scorecardFixture'
import { ReviewPage } from './ReviewPage'
import { gradePayload, gradedRun } from '../test/reviewFixtures'

const api = vi.hoisted(() => ({ useAPI: vi.fn() }))
vi.mock('../hooks/useAPI', () => ({ useAPI: (...args) => api.useAPI(...args) }))

const requests = []
const page = who => <ReviewPage route="/review?db=orders" user={{ id: who, role: 'admin' }} />
const visibility = Object.getOwnPropertyDescriptor(document, 'visibilityState')

function answer(obj = {}, query = {}) {
  const data = gradePayload(obj)
  api.useAPI.mockReturnValue({ data, loading: false, error: null, refetch: vi.fn(), ...query })
}

function visible(state) {
  Object.defineProperty(document, 'visibilityState', { configurable: true, value: state })
  act(() => { document.dispatchEvent(new Event('visibilitychange')) })
}

beforeEach(() => {
  requests.length = 0
  vi.stubGlobal('fetch', vi.fn(async (url, init = {}) => {
    requests.push([url, init.method])
    return { ok: true, status: 200, json: async () => ({ first: true }) }
  }))
})
afterEach(() => {
  vi.unstubAllGlobals()
  if (visibility) Object.defineProperty(document, 'visibilityState', visibility)
  else delete document.visibilityState
})

describe('Grade receipt boundaries', () => {
  it.each([
    ['admin', {}, true],
    ['operator', {}, false],
    ['viewer', {}, false],
    ['admin', { pending_unavailable: true }, false],
    ['admin', { partial: true }, false],
  ])('reveals current decisions separately from scoring, %s %j', (role, override, show) => {
    api.useAPI.mockImplementation(url => ({
      data: url.endsWith('/scorecard') ? { ...scorecardFixture(), ...override } : gradePayload(),
      refetch: vi.fn(),
    }))
    render(<ReviewPage route="/advanced/checkup" database="orders" user={{ id: 8, role }} />)
    const link = screen.queryByRole('link', { name: 'Approve in the Inbox' })
    if (show) expect(link).toHaveAttribute('href', '#/?database=orders')
    else expect(link).toBeNull()
    expect(requests).toEqual([])
  })

  it('does not acknowledge hidden scoring on the check-up page', async () => {
    answer({ latest: gradedRun(23) })
    render(<ReviewPage route="/advanced/checkup" database="orders" user={{ id: 'sam' }} />)
    const summary = screen.getByText(/previous scoring/i)
    expect(summary.closest('details').open).toBe(false)
    expect(requests).toEqual([])
    fireEvent.click(summary)
    await waitFor(() => expect(requests).toEqual([
      ['/api/v1/databases/orders/review/runs/23/viewed', 'POST'],
    ]))
  })

  it('can only acknowledge the exact finished grade shown to the current person', async () => {
    const id = '9223372036854775807'
    answer({ latest: gradedRun(Number(id)), latest_id_text: id })
    const view = render(page('sam'))
    await waitFor(() => expect(requests).toEqual([
      ['/api/v1/databases/orders/review/runs/' + id + '/viewed', 'POST'],
    ]))
    expect(screen.getByTestId('grade-card')).toHaveTextContent('#' + id)
    view.rerender(page('kai'))
    await waitFor(() => expect(requests).toHaveLength(2))
    expect(requests[1]).toEqual(requests[0])
  })

  it.each([
    [{ latest: gradedRun(Number('9223372036854775807')) }],
    [{ latest_id_text: '105' }],
    [{ latest_id_text: '012' }],
    [{ latest: gradedRun(12, { database: 'other' }) }],
    [{ latest: gradedRun(12, { status: 'running' }) }],
    [{}, { error: 'stale' }],
    [{}, { loading: true }],
  ])('does not acknowledge stale or ambiguous data %#', (data, query) => {
    answer(data, query)
    render(page('sam'))
    expect(requests).toEqual([])
  })

  it('retains stale evidence without presenting controls until a successful refresh', () => {
    const params = { investigation: { run_id: 14, state: 'waiting_operator', stages: [] } }
    answer(params, { error: 'gone' })
    const view = render(page('sam'))
    expect(screen.getByText(/refresh before changing this investigation/i)).toBeVisible()
    expect(screen.getAllByTestId('query-stale')[0]).toHaveTextContent('gone')
    expect(screen.queryByRole('button', { name: 'Resume investigation' })).toBeNull()
    expect(requests).toEqual([])
    answer(params)
    view.rerender(page('sam'))
    expect(screen.getByRole('button', { name: 'Resume investigation' })).toBeVisible()
    expect(requests).toHaveLength(1)
  })

  it('waits for visibility and discards an older response across hidden-tab updates', () => {
    visible('hidden')
    answer()
    const view = render(page('sam'))
    expect(requests).toEqual([])
    answer({ latest: gradedRun(22) })
    view.rerender(page('sam'))
    visible('visible')
    visible('visible')
    expect(requests).toEqual([['/api/v1/databases/orders/review/runs/22/viewed', 'POST']])
  })
})
