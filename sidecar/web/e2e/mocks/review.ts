// Review page payload (review-01b): the Go route's golden response, GET
// /api/v1/databases/{db}/review/grade as
// TestReviewRoutes_GoldenPayloadOfTheReviewPage builds it. It is read from
// internal/api/testdata/review_grade_golden.json itself, so the mock cannot
// drift from the route (regenerate the golden with
// SAGE_UPDATE_RESTORE_DRILL_GOLDEN=1).

import golden from '../../../internal/api/testdata/review_grade_golden.json' with { type: 'json' }

// Both runs come from the requested database. Preserve the original golden.
export function reviewGrade(database = 'primary') {
  const copy = structuredClone(golden)
  copy.latest.database = database
  copy.previous.database = database
  return { ...copy, running: null, viewed_at: null }
}

// Synthetic extension. Go's grade-only RunReport has no plan reference.
export function reviewWithModelPass(
  database = 'primary', plan: string | number = '9007199254740993',
) {
  const base = reviewGrade(database)
  return {
    ...base,
    report: {
      ...base.report,
      model_pass: { status: 'done', model: 'local-llama' },
      links: [{ a: 'schema.unindexed_fk', b: 'workload_stability.query_regression',
        relation: 'the slow join reads the unindexed key' }],
      hypotheses: [{ title: 'Partition orders by month', kind: 'partition',
        target: 'public.orders', rationale: '<img src=x onerror=alert(1)>' }],
      sections: [{ dimension: 'schema', text: 'Two foreign keys have no index.' }],
      plan_id: plan,
    },
  }
}
