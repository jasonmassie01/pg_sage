import { render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ReviewPage } from './ReviewPage'
import { gradePayload, gradedRun, reviewResponse, templatedReport } from '../test/reviewFixtures'
import { reviewRunID } from '../lib/review'

// No user actions in these tests. Receipts and multiple users have separate
// coverage in ReviewReceipts and the real PostgreSQL browser journey.
const api = vi.hoisted(() => ({ useAPI: vi.fn() }))
vi.mock('../hooks/useAPI', () => api)
const page = <ReviewPage database="orders" route="#/review" user={{ id: 3, role: 'viewer' }} />
const report = extra => templatedReport({ plan_id: '77', ...extra })

function answer(extra = {}) {
  api.useAPI.mockImplementation(url => reviewResponse(url, {
    data: gradePayload({ report: report(), viewed_at: '2026-11-16T08:02:00Z', ...extra }),
    loading: false, error: null, refetch: vi.fn(), updatedAt: 2,
  }))
}

beforeEach(() => answer())
afterEach(() => vi.restoreAllMocks())

it.each(['p-77', 0, -1, '', '0007', '1?db=else', 1.25, ['7'], {}, true,
  Number.MAX_SAFE_INTEGER + 1, '9223372036854775808'])(
  'rejects an invalid plan identifier %# but keeps this report', plan => {
    answer({ report: report({ plan_id: plan }) })
    render(page)
    expect(screen.getByRole('alert')).toHaveTextContent(/identifier is invalid/)
    expect(screen.getAllByTestId('report-finding')).toHaveLength(2)
    expect(screen.queryByRole('link', { name: 'Review the plan' })).toBeNull()
  },
)

it.each([undefined, null])('permits an absent plan identifier %#', plan => {
  answer({ report: report({ plan_id: plan }) })
  render(page)
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.getAllByTestId('report-finding')).toHaveLength(2)
  expect(screen.queryByRole('link', { name: 'Review the plan' })).toBeNull()
})

it.each([
  { run_id: 14 }, { run_id: 0 }, { run_id: undefined }, { run_id: '13' },
  { run_id: [12] }, { run_id_text: '13' }, { run_id_text: 12 }, { database: 'payments' },
])('hides the entire mismatched report %# while preserving the grade', fields => {
  answer({ report: report(fields) })
  render(page)
  expect(screen.getByRole('alert')).toHaveTextContent(/Refresh the report/)
  expect(screen.queryByTestId('review-report')).toBeNull()
  expect(screen.queryByRole('link', { name: 'Review the plan' })).toBeNull()
  expect(screen.getByTestId('grade-card')).toHaveTextContent('#12')
})

it.each([null, gradedRun(8, { database: 'payroll' }), gradedRun(8, { database: '' })])(
  'does not mistake missing or mismatched history for a first grade %#', previous => {
    answer({ previous })
    render(page)
    expect(screen.getByRole('alert')).toHaveTextContent(/Refresh the comparison/)
    expect(screen.queryByTestId('review-delta')).toBeNull()
    expect(screen.getAllByTestId('report-finding')).toHaveLength(2)
  },
)

it('allows an explicit first grade without inventing a second run', () => {
  answer({ previous: null, delta: { first_run: true } })
  render(page)
  expect(screen.getByTestId('review-delta')).toHaveTextContent('First grade')
  expect(screen.queryByRole('alert')).toBeNull()
})

it('keeps adjacent large identifiers distinct across a refresh', () => {
  const id = '9007199254740993'
  const same = { latest: gradedRun(Number(id)), latest_id_text: id }
  const payload = { run_id: Number(id), run_id_text: id, plan_id: '9223372036854775807' }
  answer({ ...same, report: report(payload) })
  const { rerender } = render(page)
  expect(screen.getByTestId('review-report')).toHaveAttribute('data-run', id)
  expect(screen.getByRole('link', { name: 'Review the plan' })).toHaveAttribute('href',
    '#/changes?tab=plans&plan=9223372036854775807&database=orders')
  for (const value of ['9007199254740992', undefined, '', '13']) {
    answer({ ...same, report: report({ ...payload, run_id_text: value }) })
    rerender(<ReviewPage database="orders" route="#/review" user={{ id: 3, role: 'viewer' }} />)
    expect(screen.queryByTestId('review-report')).toBeNull()
    expect(screen.getByTestId('grade-card')).toHaveTextContent('#' + id)
    expect(screen.getByRole('alert')).toHaveTextContent(/Refresh the report/)
  }
})

it.each([null, undefined, {}, { run_id: ['7'] }, { run_id_text: 2 }, { run_id: ' 2 ' },
  { run_id: '12', run_id_text: '13' }, { run_id: 12, run_id_text: '11' }])(
  'does not turn a malformed or contradictory identifier into a run %#', input => {
    expect(reviewRunID(input)).toBeNull()
  },
)

it.each([
  { latest: gradedRun(0) },
  { latest: gradedRun(2 ** 53) },
  { latest_id_text: '13' },
  { latest_id_text: '012' },
  { latest: gradedRun(12, { status: 'running' }) },
])('withholds a grade without a verifiable finished run %#', fields => {
  answer(fields)
  render(page)
  expect(screen.getByRole('alert')).toHaveTextContent(/Refresh the grade/)
  for (const id of ['grade-card', 'review-delta', 'review-report', 'review-scorecard']) {
    expect(screen.queryByTestId(id)).toBeNull()
  }
  expect(screen.queryByRole('link', { name: 'Review the plan' })).toBeNull()
})

it.each([
  { previous: gradedRun(12) },
  { previous: gradedRun(7, { status: 'running' }) },
  { previous: gradedRun(-4) },
  { previous: gradedRun(2 ** 53) },
  { previous_id_text: '15' },
  { previous: null, previous_id_text: '12', delta: { first_run: true } },
])('rejects a duplicate or unverified previous run only %#', fields => {
  answer(fields)
  render(page)
  expect(screen.getByRole('alert')).toHaveTextContent(/Refresh the comparison/)
  expect(screen.queryByTestId('review-delta')).toBeNull()
  expect(screen.getByTestId('grade-card')).toHaveTextContent('#12')
  expect(screen.getAllByTestId('report-finding')).toHaveLength(2)
})

it('compares adjacent bigints even when they become the same JavaScript number', () => {
  const key = '9007199254740993'
  const fields = {
    latest: gradedRun(Number(key)), latest_id_text: key,
    previous: gradedRun(Number(key)), previous_id_text: '9007199254740992',
    report: report({ run_id: Number(key), run_id_text: key }),
  }
  answer(fields)
  const view = render(page)
  expect(screen.getByTestId('review-delta')).toBeVisible()
  expect(screen.queryByRole('alert')).toBeNull()
  answer({ ...fields, previous_id_text: key })
  view.rerender(<ReviewPage database="orders" route="#/review" user={{ id: 3, role: 'viewer' }} />)
  expect(screen.queryByTestId('review-delta')).toBeNull()
  expect(screen.getByTestId('review-report')).toHaveAttribute('data-run', key)
})
