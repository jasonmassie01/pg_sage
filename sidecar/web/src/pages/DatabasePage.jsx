import { savedUpgradeLink } from '../lib/upgradeHistory'
import { lazy, Suspense, useMemo } from 'react'
import { CopyHandoff } from '../components/CopyHandoff'
import { useAPI } from '../hooks/useAPI'
import { LoadingSpinner } from '../components/LoadingSpinner'
import { QueryState } from '../components/QueryState'
import { EmptyState } from '../components/EmptyState'
import { DatabaseSummary } from './databases/DatabaseSummary'
import { EvidencePacks } from './database/EvidencePacks'
import { RecoverabilityPanel } from '../components/RecoverabilityPanel'
import { GovernedBy } from './settings/GovernedBy'
import { Skeleton } from '../components/Skeleton'

// recharts is only needed by the health chart, so it loads in its own chunk
// and the first paint does not download it (dashboard-09). The chart moved
// here from Snapshot & metrics (ux-11).
const FleetHealthChart = lazy(() => import('../components/FleetHealthChart')
  .then(m => ({ default: m.FleetHealthChart })))

const MAX_INLINE_CHARS = 500000

// renderSnapshot returns the indented text to show, or the reason it cannot
// be shown. It is derived from the snapshot, so a later, smaller snapshot
// replaces an earlier error.
function renderSnapshot(snapshot) {
  let text
  try {
    text = JSON.stringify(snapshot, null, 2)
    if (text.length > MAX_INLINE_CHARS) {
      return {
        raw: JSON.stringify(snapshot),
        error: `Snapshot is too large to display (${text.length} chars)`,
      }
    }
  } catch (err) {
    // JSON.stringify throws TypeError on a cycle or a BigInt, and RangeError
    // when the text would pass the engine's string limit; others are bugs.
    if (err instanceof TypeError) return { text: null, error: err.message }
    if (err instanceof RangeError) {
      return { text: null, error: 'Snapshot is too large to display' }
    }
    throw err
  }
  return { text, error: null }
}

function SnapshotView({ snapshot }) {
  const { text: rendered, error, raw } = useMemo(() => renderSnapshot(snapshot), [snapshot])
  if (error) {
    return (
      <div className="space-y-2" data-testid="snapshot-error">
        <div className="text-sm p-3 rounded"
          style={{
            background: '#3b1111',
            border: '1px solid var(--red)',
            color: 'var(--red)',
          }}>
          Unable to render snapshot: {error}
        </div>
        <CopyHandoff text={raw} label="Copy raw response" />
      </div>
    )
  }
  return (
    <pre className="text-xs overflow-auto"
      style={{ color: 'var(--text-secondary)' }}>
      {rendered}
    </pre>
  )
}

// The shell already polls inventory. A remount drops any expanded evidence,
// prior HTTP responses and pending UI state when an alias is republished.
export function DatabasePage({ database, user, databaseId, fleetQuery }) {
  const db = database && database !== 'all' ? database : null
  const rows = fleetQuery?.data?.databases
  const matches = Array.isArray(rows) ? rows.filter(row => row?.name === db) : []
  const registration = matches[0]
  const id = registration?.database_id || registration?.id
  if (db && fleetQuery && (fleetQuery.loading || fleetQuery.error || matches.length !== 1 ||
    (databaseId && id !== databaseId))) {
    return (
      <p role="status" className="text-sm">
        {fleetQuery.loading ? `Checking the registration for ${db}…`
          : `Cannot verify ${db} in this fleet. Refresh the inventory before inspecting it.`}
        {!fleetQuery.loading && fleetQuery.refetch && (
          <button className="ml-2 underline" onClick={() => fleetQuery.refetch()}>Retry</button>
        )}
      </p>
    )
  }
  const identity = JSON.stringify([db, id, databaseId, registration?.registration_key,
    user?.id, user?.email, user?.role, user?.auth_mode])
  return <DatabaseContent key={identity} db={db} user={user}
    databaseId={databaseId || id} fleetQuery={fleetQuery} />
}

function DatabaseContent({ db, user, databaseId, fleetQuery }) {
  const url = db ? `/api/v1/snapshots/latest?database=${encodeURIComponent(db)}` : null
  const snapshot = useAPI(url, 0)
  if (!db) return <EmptyState message="Select a database from the picker above" />
  return (
    <div className="space-y-6">
      <DatabaseSummary database={db} fleetQuery={fleetQuery} />
      <div className="flex flex-wrap items-center gap-x-5 text-sm">
        <a href={'#/advanced/upgrade?database=' + encodeURIComponent(db)}
          className="underline inline-flex items-center min-h-11">Plan an upgrade</a>
        <a href={savedUpgradeLink(db)}
          className="underline inline-flex items-center min-h-11">Saved upgrade checklists</a>
      </div>
      <GovernedBy databaseId={databaseId} />
      <Suspense fallback={<Skeleton height={192} data-testid="fleet-health-chart-loading" />}>
        <FleetHealthChart database={db} />
      </Suspense>
      <RecoverabilityPanel database={db} />
      <EvidencePacks database={db} user={user} />
      <QueryState query={snapshot} skeleton={<LoadingSpinner />}>
        {data => <RawSnapshot database={db} data={data} />}
      </QueryState>
    </div>
  )
}

function RawSnapshot({ database, data }) {
  if (data?.database != null && data.database !== database) {
    return <p role="alert" data-testid="snapshot-error">
      Snapshot unavailable. It identifies a different database.
    </p>
  }
  return (
    <details data-testid="raw-snapshot" className="rounded p-4"
      style={{ background: 'var(--bg-card)', border: '1px solid var(--border)' }}>
      <summary className="text-sm font-medium cursor-pointer"
        style={{ color: 'var(--text-secondary)' }}>
        Raw snapshot
      </summary>
      <div className="mt-3">
        {data?.snapshot ? <SnapshotView snapshot={data.snapshot} />
          : <EmptyState message="No snapshot data available yet" />}
      </div>
    </details>
  )
}
