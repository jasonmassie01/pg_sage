import { fireEvent, render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { ReviewScorecard } from './ReviewScorecard'
import { scorecardFixture } from '../../test/scorecardFixture'

// Start with the real single-database handler response. A different tab can
// switch scopes while an earlier fetch is completing. The component receives
// only the current query, so simulate both completion orders on one mount.
function response() {
  return scorecardFixture()
}

function card(data, options = {}) {
  const { compact = false, database = 'orders', role = 'admin', ...query } = options
  return <ReviewScorecard database={database} user={{ role }} compact={compact}
    query={{ data, loading: false, error: null, refetch: vi.fn(), ...query }} />
}

function expectUnavailable() {
  const section = within(screen.getByTestId('review-scorecard'))
  expect(section.getByRole('alert')).toHaveTextContent(/scorecard unavailable/i)
  expect(section.queryByRole('link')).toBeNull()
  expect(section.queryByRole('table')).toBeNull()
  expect(section.queryByTestId('gate-card')).toBeNull()
  expect(section.queryByTestId('scorecard-reviews')).toBeNull()
  expect(section.queryByText('No reviews yet')).toBeNull()
  expect(section.queryByText(/foreign-data/)).toBeNull()
}

const unverified = [
  ['ambiguous status', d => { d.pending_unavailable = 'false' }],
  ['invalid total', d => { d.scorecard.by_origin.model.proposed = -1 }],
  ['impossible approval count', d => { d.scorecard.by_origin.generator.accepted = 51 }],
  ['different accepted total', d => { d.scorecard.by_origin.generator.accepted = 49 }],
  ['extra origin', d => { d.scorecard.by_origin.unexpected = d.scorecard.by_origin.model }],
  ['invalid row count', d => { d.scorecard.per_review[0].by_origin.model.decided = 0 }],
  ['missing origin counts', d => { delete d.scorecard.per_review[0].by_origin }],
  ['missing ID', d => { delete d.scorecard.per_review[0].run.id }],
  ['rounded ID', d => { d.scorecard.per_review[0].run.id = 2 ** 53 }],
  ['conflicting ID', d => { d.scorecard.per_review[0].run.id_text = '99' }],
  ['duplicate run', d => { d.scorecard.per_review[1].run.id = d.scorecard.per_review[0].run.id }],
  ['unfinished run', d => { d.scorecard.per_review[0].run.status = 'running' }],
  ['duplicate actions', d => { d.gate[0].scope.actions = ['vacuum', 'vacuum'] }],
  ['different decisions', d => { d.gate[0].evidence.model_reverts.n = 51 }],
  ['pending below evidence minimum', d => { d.gate[0].evidence.reviews.k = 49 }],
  ['bad gate threshold', d => { d.gate[0].thresholds.max_revert_pct = -1 }],
  ['retracted pending row', d => { d.gate[0].revoked_at = '2026-11-16T10:01:00Z' }],
  ['grant with no proof', d => { d.gate[0].verdict = 'granted' }],
  ['grant with no approver', d => {
    Object.assign(d.gate[0], { verdict: 'granted', approved_at: '2026-11-16T10:01:00Z' })
  }],
  ['grant with invalid date', d => {
    Object.assign(d.gate[0], { verdict: 'granted', approved_by: 'shift-lead', approved_at: '?' })
  }],
  ['impossible ratio', d => { d.gate[0].evidence.model_only_accepted.k = 51 }],
  ['unsafe review count', d => { d.gate[0].evidence.reviews.n = 2 ** 53 }],
  ['approved pending row', d => { d.gate[0].approved_at = '2026-11-16T08:02:00Z' }],
  ['out of range threshold', d => { d.thresholds.min_reviews = 10001 }],
  ['empty database identity', d => { d.scorecard.database = '' }],
  ['malformed subset indication', d => { d.scorecard.truncated = 'false' }],
  ['malformed origin', d => { d.scorecard.by_origin.model = null }],
  ['missing aggregate counts', d => { delete d.scorecard.by_origin }],
  ['invalid thresholds', d => { d.thresholds.min_reviews = 0 }],
  ['partial errors', d => { d.errors = ['foreign-data'] }],
  ['wrong aggregate', d => { d.scorecard.database = 'foreign-data' }],
  ['missing aggregate identity', d => { delete d.scorecard.database }],
  ['wrong last review', d => { d.scorecard.per_review.at(-1).run.database = 'foreign-data' }],
  ['unidentified run', d => { delete d.scorecard.per_review[9].run.database }],
  ['missing run', d => { delete d.scorecard.per_review[0].run }],
  ['missing row', d => { d.scorecard.per_review[0] = null }],
  ['missing rows', d => { delete d.scorecard.per_review }],
  ['different count', d => { d.scorecard.reviews += 1 }],
  ['zero rows but fifty claimed', d => { d.scorecard.per_review = [] }],
  ['missing count', d => { delete d.scorecard.reviews }],
  ['partial', d => { d.partial = true }],
  ['partial scorecard', d => { d.scorecard.partial = true }],
  ['wrong G-M1 scope', d => { d.gate[0].scope.database = 'foreign-data' }],
  ['wrong G-M2 scope', d => { d.gate[1].scope.database = 'foreign-data' }],
  ['no gate array', d => { delete d.gate }],
  ['unidentified gate', d => { delete d.gate[0].scope }],
  ['missing gate row', d => { d.gate[1] = null }],
  ['wrong model on G-M1', d => { d.gate[0].evidence.model = 'foreign-data' }],
  ['wrong model on G-M2', d => { d.gate[1].model = 'foreign-data' }],
  ['missing model', d => { delete d.gate[0].model }],
  ['missing gate evidence', d => { delete d.gate[0].evidence }],
  ['missing gate ratio', d => { delete d.gate[0].evidence.model_improved }],
  ['invalid gate ratio', d => { d.gate[0].evidence.model_reverts.k = 100 }],
  ['malformed reason', d => { d.gate[1].reason = {} }],
  ['malformed grant', d => {
    d.gate[0].verdict = 'granted'
    d.gate[0].approved_by = { value: 'foreign-data' }
  }],
  ['gate with wrong rule', d => { d.gate[1].rule = 'G-M3' }],
  ['gate with wrong status', d => { d.gate[1].verdict = 'pending_approval' }],
  ['unqualified gate with actions', d => { d.gate[1].scope.database = '' }],
  ['two latest decisions', d => { d.gate.push(d.gate[0]) }],
  ['missing action', d => { d.gate[0].scope.actions = [] }],
  ['blank action', d => { d.gate[0].scope.actions = [' '] }],
  ['wrong action type', d => { d.gate[0].scope.actions = [42] }],
  ['pending without a scope', d => { d.gate[0].scope = { database: '', actions: null } }],
  ['grant without a scope', d => {
    d.gate[0].verdict = 'granted'
    d.gate[0].scope = { database: '', actions: null }
  }],
]

describe.each([false, true])('Review scorecard in compact mode %s', compact => {
  it.each(unverified)('withholds the whole card for %s', (_, corrupt) => {
    const data = response()
    corrupt(data)
    render(card(data, { compact }))
    expectUnavailable()
  })

  it('drops a mismatched result immediately and can refresh the selected database', () => {
    const refetch = vi.fn()
    const view = render(card(response(), { compact }))
    expect(screen.getByRole('link', { name: 'Approve in the Inbox' }))
      .toHaveAttribute('href', '#/?database=orders')
    view.rerender(card(response(), { compact, database: 'orders db', refetch }))
    expectUnavailable()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(refetch).toHaveBeenCalledTimes(1)
    view.rerender(card(null, { compact, loading: true }))
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.queryByRole('link')).toBeNull()
    view.rerender(card(response(), { compact, role: 'viewer' }))
    expect(screen.getByTestId('scorecard-reviews')).toHaveTextContent('50 reviews')
    expect(screen.queryByRole('link', { name: /approve/i })).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('does not reintroduce an old result that arrives after a valid reply', () => {
    const view = render(card(response(), { compact }))
    const late = response()
    late.scorecard.per_review[1].run.database = 'ORDERS'
    view.rerender(card(late, { compact, error: 'foreign-data', stale: true }))
    expectUnavailable()
  })
})

it.each([null, undefined, {}, [], { scorecard: null }])(
  'an empty response is not a zero-review scorecard (%#)', data => {
    render(card(data))
    expectUnavailable()
  },
)

it.each(['not_eligible', 'revoked'])('shows a legitimate unqualified %s evaluation', verdict => {
  const data = response()
  data.gate[0].verdict = verdict
  data.gate[0].reason = 'The model has not qualified.'
  for (const row of data.gate) row.scope = { database: '', actions: null }
  render(card(data))
  expect(screen.getByTestId('gate-reason')).toHaveTextContent('The model has not qualified.')
  expect(screen.queryByRole('link')).toBeNull()
  expect(screen.getByTestId('scorecard-row-model')).toHaveTextContent('45 of 50')
})

it('checks the model against its own evidence across a model change', () => {
  const data = response()
  data.gate[1].model = data.gate[1].evidence.model = 'previous-model'
  render(card(data))
  expect(screen.getByTestId('gate-m2')).toHaveTextContent('the model pass stays on')
  expect(screen.getByTestId('gate-verdict')).toHaveTextContent("Waiting for an admin's approval")
})

it('accepts an empty first read with no evaluated gate', () => {
  const data = response()
  data.scorecard = { database: 'orders', reviews: 0, per_review: [], by_origin: {} }
  data.gate = []
  render(card(data))
  expect(screen.getByText('No reviews yet')).toBeInTheDocument()
  expect(screen.getByTestId('gate-line')).toHaveTextContent('0 of 50 reviews')
  expect(screen.queryByRole('link')).toBeNull()
})

it('allows a named database with no independently qualifying actions', () => {
  const data = response()
  data.gate[0].verdict = 'not_eligible'
  for (const row of data.gate) row.scope.actions = []
  render(card(data))
  expect(screen.getByTestId('gate-verdict')).toHaveTextContent('Not eligible')
  expect(screen.queryByRole('link')).toBeNull()
})

it('allows partial individual runs and separates the gate window from the review window', () => {
  const data = response()
  const [first] = data.scorecard.per_review
  data.scorecard = { database: 'orders', reviews: 1, per_review: [first],
    by_origin: structuredClone(first.by_origin), model_only_accepted: first.model_only_accepted }
  data.scorecard.per_review[0].run.status = 'partial'
  render(card(data))
  expect(screen.getByTestId('scorecard-reviews')).toHaveTextContent('1 review')
  expect(screen.getByTestId('gate-line')).toHaveTextContent('50 of 50 reviews')
})

it('names a bounded sample and suppresses the approval shortcut', () => {
  const data = response()
  data.scorecard.truncated = true
  render(card(data))
  expect(screen.getByRole('status')).toHaveTextContent(/newest reviews/i)
  expect(screen.getByTestId('scorecard-reviews')).toHaveTextContent('50 reviews')
  expect(screen.queryByRole('link', { name: /approve/i })).toBeNull()
})

it('withholds decisions on a failed refresh without losing Retry', () => {
  const refetch = vi.fn()
  render(card(response(), { stale: true, error: 'Refresh failed', refetch }))
  expectUnavailable()
  fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
  expect(refetch).toHaveBeenCalledTimes(1)
})

it('preserves the transport failure when no response is available', () => {
  const refetch = vi.fn()
  render(card(null, { errorStatus: 500, error: 'Scorecard read timed out', refetch }))
  expect(screen.getByRole('alert')).toHaveTextContent('Scorecard read timed out')
  fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
  expect(refetch).toHaveBeenCalledTimes(1)
  expect(screen.queryByRole('link')).toBeNull()
})

it('keeps two adjacent bigint reviews distinct and rejects a replay', () => {
  const data = response()
  const [first, second] = data.scorecard.per_review
  Object.assign(first.run, { id: 2 ** 53, id_text: '9007199254740992' })
  Object.assign(second.run, { id: 2 ** 53, id_text: '9007199254740993' })
  const view = render(card(data))
  expect(screen.getByTestId('scorecard-reviews')).toHaveTextContent('50 reviews')
  second.run.id_text = first.run.id_text
  view.rerender(card(data))
  expectUnavailable()
})

it.each(['admin', 'viewer'])('distinguishes pending history from live approval for %s', role => {
  const historical = { ...response(), pending_unavailable: true }
  const view = render(card(historical, { role }))
  expect(screen.getByTestId('gate-verdict')).toHaveTextContent(/approval unavailable/i)
  expect(screen.queryByText(/waiting for an admin/i)).toBeNull()
  expect(screen.queryByRole('link', { name: /approve/i })).toBeNull()
  expect(screen.getByTestId('scorecard-row-model')).toHaveTextContent('45 of 50')
  view.rerender(card(response(), { role }))
  expect(screen.getByTestId('gate-verdict')).toHaveTextContent(/waiting for an admin/i)
  expect(screen.queryAllByRole('link', { name: /approve/i })).toHaveLength(role === 'admin' ? 1 : 0)
})

it('renders a backed grant with the recorded approver and no approval affordance', () => {
  const data = response()
  Object.assign(data.gate[0], {
    verdict: 'granted', approved_by: 'shift-lead', approved_at: '2026-11-16T10:01:00.012345Z',
  })
  render(card(data))
  expect(screen.getByTestId('gate-verdict')).toHaveTextContent('Granted by an admin (shift-lead)')
  expect(screen.queryByRole('link', { name: /approve/i })).toBeNull()
})
