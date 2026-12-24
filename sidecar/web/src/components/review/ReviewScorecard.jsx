import { ErrorBanner } from '../ErrorBanner'
import { QueryState } from '../QueryState'
import { queryBlocked } from '../../lib/queryState'
import { scorecardMatches } from './scorecardScope'
import { scorecardDatabase } from '../../lib/scorecard'
import { Scorecard } from './Scorecard'

const card = { background: 'var(--bg-card)', border: '1px solid var(--border)' }
const muted = { color: 'var(--text-secondary)' }

function CurrentScorecard({ query, database, user, compact }) {
  if (queryBlocked(query)) return <QueryState query={query} />
  const data = query?.data
  if (query?.error || query?.stale || !scorecardMatches(data, database)) {
    return <ErrorBanner onRetry={query?.refetch}
      message="Review scorecard unavailable. Check the selected database and retry." />
  }

  // The store caps the review list. Preserve the available history, but do
  // not invite an approval on the strength of a subset.
  const limited = data.scorecard.truncated
  return <>
    {limited && <p role="status" className="text-sm">
      Only the newest reviews are shown. The totals by origin cover this subset.
    </p>}
    <Scorecard data={data} user={limited ? undefined : user} compact={compact}
      database={database} />
  </>
}

// A failed scorecard read leaves the surrounding grade or Value page intact.
export function ReviewScorecard({ query, database, user, compact = false }) {
  const db = scorecardDatabase(database)
  return (
    <section data-testid="review-scorecard" className="rounded p-4 space-y-3" style={card}
      aria-labelledby="scorecard-heading">
      <h2 id="scorecard-heading" className="text-sm font-medium" style={muted}>
        Review scorecard
      </h2>
      {db ? (
        <CurrentScorecard query={query} database={db} user={user} compact={compact} />
      ) : (
        <p className="text-sm">Select a database to see its review scorecard.</p>
      )}
    </section>
  )
}
