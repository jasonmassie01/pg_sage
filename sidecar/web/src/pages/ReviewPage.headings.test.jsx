import { render } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ReviewPage } from './ReviewPage'
import { gradePayload } from '../test/reviewFixtures'

// Screen-reader heading navigation: under the shell's h1, the Review page's
// headings never skip a level, on the latest review and on the investigation
// permalink. No concurrent access tests: one static render per view.

const api = vi.hoisted(() => ({ useAPI: vi.fn() }))
vi.mock('../hooks/useAPI', () => ({ useAPI: (...args) => api.useAPI(...args) }))
vi.mock('../hooks/useLiveEvents', () => ({ useLiveRefetch: vi.fn() }))
vi.mock('../hooks/useReviewScorecard', () => ({
  useReviewScorecard: () => ({ data: null, loading: false, error: null, refetch: vi.fn() }),
}))

const investigation = {
  run_id: 9, state: 'concluded', objective: 'query_regression',
  why_now: [{ kind: 'calendar', database: 'orders', run_id: 9 }],
  discovery: { query_id: '42', pilot: { revision: 'v1', advisory_only: true,
    status: 'proposed', decision: 'Add an index', proposal: { target: 'public.t', sql: 'x' },
    alternatives: ['locks'] } },
  plan: { revision: 'v1', plan_id: 1, plan_hash: 'h', status: 'proposed' },
  stages: [{ name: 'experiment', state: 'done', output: { cleaned: true, reason: 'r',
    proposal: { set: { sql: 's' } } } }],
  report: { analysis: { ranked: [], dropped: [{ candidate_id: 'c1', kind: 'vacuum_debt',
    target: 'public.t', reason: 'kept' }] }, decision: { message: 'Advice' } },
}

function levels(container) {
  return [...container.querySelectorAll('h1, h2, h3, h4, h5, h6')]
    .map(h => Number(h.tagName[1]))
}

function expectNoSkips(found) {
  expect(found.length).toBeGreaterThan(3)
  let previous = 1 // the shell's page title
  for (const level of found) {
    expect(level, `levels ${found.join(',')}`).toBeLessThanOrEqual(previous + 1)
    previous = level
  }
}

beforeEach(() => {
  vi.stubGlobal('fetch', vi.fn(async () => new Response('{}', { status: 200 })))
  api.useAPI.mockReset()
})

describe('Review heading levels', () => {
  it('do not skip on the latest review with an investigation', () => {
    api.useAPI.mockImplementation(() => ({ data: gradePayload({ investigation }),
      loading: false, error: null, refetch: vi.fn() }))
    const { container } = render(<ReviewPage route="/review?db=orders" database="orders" />)
    const found = levels(container)
    expect(found[0]).toBe(2)
    expectNoSkips(found)
  })

  it('do not skip on the investigation permalink', () => {
    api.useAPI.mockImplementation(() => ({ data: investigation, loading: false, error: null,
      refetch: vi.fn() }))
    const { container } = render(<ReviewPage route="/review?database=orders&run=9"
      database="orders" />)
    expectNoSkips(levels(container))
  })
})
