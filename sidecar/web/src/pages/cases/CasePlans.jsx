import { reviewHref } from '../../lib/review'
import { linkedPlans } from './casePresentation'
import { planHref } from '../actions/plans'

// CasePlans links a case to the plans its findings are steps of (ux-03):
// "Part of plan: <goal>" opens the plan's review in Changes. The case
// payload's plans are [{id, goal}]; an entry without a positive integer id
// is skipped.

export function CasePlans({ plans, database, regression = false }) {
  const list = linkedPlans(plans)
  if (list.length === 0) {
    // Deep Review can propose an index for this query under a separate finding.
    // Link to the database, never infer a plan or its authority from a query ID.
    if (!regression || typeof database !== 'string' || !database.trim() || database === 'all') {
      return null
    }
    return <a href={reviewHref(database)} className="inline-block mt-2 underline text-sm"
      style={{ color: 'var(--accent)' }}>Review {database} for related plans</a>
  }
  return <ul className="mt-2 text-sm space-y-1" data-testid="case-plans">
    {list.map(p => <li key={p.id}>
      <a href={planHref(p.id, database)} className="underline"
        style={{ color: 'var(--accent)' }}>Part of plan: {p.goal || `plan ${p.id}`}</a>
    </li>)}
  </ul>
}
