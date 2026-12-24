import { queryDetailHref } from '../../lib/workload'

// QueryPageLink opens the workload explorer's page of the query a case's
// evidence names (market-01): its history, plan and related cases.
export function QueryPageLink({ queryid, database }) {
  const href = queryDetailHref(queryid, database)
  if (!href) return null
  return (
    <a href={href} data-testid="case-query-link"
      className="inline-block mt-2 text-xs underline" style={{ color: 'var(--accent)' }}>
      Open the query page (history and plan)
    </a>
  )
}
