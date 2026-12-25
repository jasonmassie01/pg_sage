// Scorecard payload (review-05b): review-05a's Go handler golden, GET
// /api/v1/databases/{db}/review/scorecard as
// TestReviewScorecardRouteDB_NumbersGateAndGolden builds it. It is read from
// internal/api/testdata/review_scorecard.golden.json itself, so the mock
// cannot drift from the route. The golden masks ids and times; the mock
// fills them in.

import golden from '../../../internal/api/testdata/review_scorecard.golden.json'
  with { type: 'json' }

// reviewScorecard is the golden with real ids and times, and the G-M1 row
// in the given verdict.
export function reviewScorecard(verdict = 'pending_approval', database = 'primary') {
  const base = structuredClone(golden)
  base.scorecard.database = database
  base.scorecard.per_review.forEach(({ run }, i) => {
    Object.assign(run, { id: i + 1, database, finished_at: '2026-11-16T09:00:00Z' })
  })
  const gate = base.gate.map((row, i) => ({
    ...row, id: 7 + i, tick: '2026-11-16T10:00:00Z', evaluated_at: '2026-11-16T10:00:05Z',
    scope: { ...row.scope, database: row.scope.database ? database : '' },
    ...(row.rule === 'G-M1' ? { verdict } : {}),
    ...(row.rule === 'G-M1' && verdict === 'granted' ? {
      approved_by: 'shift-lead', approved_at: '2026-11-16T10:01:00Z',
    } : {}),
  }))
  return { ...base, gate }
}
