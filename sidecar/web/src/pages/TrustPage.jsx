import { useRef, useState } from 'react'
import { Term } from '../components/Term'
import { useAPI } from '../hooks/useAPI'
import { LoadingSpinner } from '../components/LoadingSpinner'
import { QueryState } from '../components/QueryState'
import { queryBlocked, queryStale } from '../lib/queryState'
import { PermissionControl } from './autonomy/PermissionControl'
import { AutonomyStart, Enforced } from './autonomy/AutonomyStart'
import { snapshot } from './autonomy/firstDay'
import { TrustTable } from './trust/TrustTable'
import { ModelLift } from './trust/ModelLift'
import { TuningCalibration } from './trust/TuningCalibration'
import { formatTime } from '../lib/time'
import { summarizes } from '../lib/fleetScope'
import { TrustSummary } from './trust/TrustSummary'
import { WaitingPromotions } from './autonomy/WaitingPromotions'

// One trust system (roadmap 1.2): database x family x class. Each class
// pg_sage runs on its own initiative has one level per database, earned
// from verified outcomes and approved by an admin. trust.level is the
// ceiling and the trust ramp the minimum observation before a promotion
// is proposed; neither grants anything on its own.

const card = { background: 'var(--bg-card)', borderColor: 'var(--border)' }
const muted = { color: 'var(--text-secondary)' }
const strong = { color: 'var(--text-primary)' }

async function postAutonomy(path, database, body) {
  const res = await fetch(
    `/api/v1/sre/autonomy/${path}?database=${encodeURIComponent(database)}`,
    {
      method: 'POST', credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    })
  if (!res.ok) {
    let message = `${res.status}`
    try {
      const data = await res.json()
      message = data.error || message
    } catch {
      // keep the status as the message
    }
    throw new Error(message)
  }
}

const approve = (database, id, note) => postAutonomy(`proposals/${id}/approve`, database,
  { note: note || 'approved on the Autonomy page' })

const reject = (database, id, note) => postAutonomy(`proposals/${id}/reject`, database,
  { note: note || 'rejected on the Autonomy page' })

// earned-07: re-approve a self-initiated level capped by a PostgreSQL major
// upgrade (admin only, like a promotion).
const revalidate = (database, family, cls) => postAutonomy('revalidate', database,
  { family, class: cls, note: 're-approved on the Autonomy page' })

// In the "all" scope of a fleet of FLEET_SUMMARY_FROM or more the page
// shows level counts per class instead of one ledger per database (ux-10b).
export function TrustPage({ database, user, onSelectDatabase, onHistory }) {
  const query = database && database !== 'all'
    ? `?database=${encodeURIComponent(database)}` : ''
  const trust = useAPI(`/api/v1/trust${query}`, 30000)
  const [actionError, setActionError] = useState(null)

  if (queryBlocked(trust)) {
    return <QueryState query={trust} skeleton={<LoadingSpinner />} />
  }

  // Every decision re-reads the ledger, a refused one too: a second admin's
  // approval of a decided proposal shows the server's conflict and the row
  // as it now is (ux-06b).
  const act = fn => async (...args) => {
    setActionError(null)
    try {
      await fn(...args)
    } catch (err) {
      setActionError(err.message)
    } finally {
      trust.refetch?.()
    }
  }
  return (
    <QueryState query={trust}><section className="space-y-4" data-testid="trust-page">
      {actionError && (
        <div role="alert" className="text-sm" style={{ color: 'var(--red)' }}>
          {actionError}
        </div>
      )}
      {!query && <p>Choose one database to see what pg_sage may do.</p>}
      {query && !queryStale(trust) && trust.data?.permission_supported === true
        && trust.data.databases?.length === 1 && trust.data.databases[0]?.database === database
        && <PermissionControl database={database} user={user} onChanged={trust.refetch} />}
      <TrustContents key={query} trust={trust} role={user?.role} database={database}
        onHistory={onHistory} onSelectDatabase={onSelectDatabase}
        onApprove={act(approve)} onReject={act(reject)} onRevalidate={act(revalidate)} />
      <ScaleGuide meaning={trust.data?.meaning} />
      <ModelLift database={database} />
      <TuningCalibration database={database} />
    </section></QueryState>
  )
}

function TrustContents({ trust, role, database, onSelectDatabase, onHistory, onApprove,
  onReject, onRevalidate }) {
  const waiting = useRef(null)
  const server = trust.data?.databases
  const databases = Array.isArray(server) ? server.filter(view => view?.database).map(view =>
    ({ ...view, rows: Array.isArray(view.rows) ? view.rows.filter(Boolean) : [] })) : []
  const stale = queryStale(trust)
  const isAdmin = !stale && role === 'admin'
  const canReview = role === 'admin' || role === 'operator'
  if (database && database !== 'all' && server?.length &&
    (server.length !== 1 || databases[0]?.database !== database)) {
    return <p role="alert">The response does not match the selected database.{' '}
      <button type="button" className="underline" onClick={() => trust.refetch?.()}>Retry</button>
    </p>
  }
  if (!databases.length) return <div data-testid="trust-empty" className="text-sm" style={muted}>
    No database has a trust ledger yet. Each ledger starts with the database’s executor.
  </div>
  if (summarizes(database, databases.length)) return <>
    <Enforced value={trust.data.enforced} />
    <TrustSummary views={databases} onSelectDatabase={onSelectDatabase} />
  </>
  const data = snapshot(databases)
  const showWaiting = data.counts.pending > 0 || (!stale && (!data.incomplete || !data.counts.all))
  const jump = () => {
    waiting.current.focus()
    waiting.current.scrollIntoView?.({ block: 'start' })
  }
  return <>
    <AutonomyStart data={data} views={databases} stale={stale} enforced={trust.data.enforced}
      canReview={canReview} onWaiting={jump} onHistory={onHistory}>
      {(visible, compact) => visible.map(view => (
        <DatabaseTrust key={view.database} view={view} isAdmin={isAdmin}
          compact={compact} onRevalidate={onRevalidate} />
      ))}
    </AutonomyStart>
    {showWaiting && <section ref={waiting} className="autonomy-focus"
      aria-label="Waiting promotions" tabIndex={-1}>
      <WaitingPromotions databases={databases} isAdmin={isAdmin}
        canReject={canReview && !stale} onApprove={onApprove} onReject={onReject} />
    </section>}
  </>
}

function ScaleGuide({ meaning }) {
  return <details className="text-sm" style={muted}>
    <summary className="cursor-pointer py-2">How permissions work</summary>
    <p className="mb-2" data-testid="autonomy-scale">
      One scale per class. A class is a type of change, such as creating an index.
      A promotion raises the level for that class on one database.
      A change can still be held by policy. Open Explain on the issue to see why.
    </p>
    <p>{meaning}</p>
  </details>
}

function DatabaseTrust({ view, isAdmin, onRevalidate, compact }) {
  const rows = view.rows || []
  return (
    <div className="rounded border p-3 space-y-3 [overflow-wrap:anywhere]" style={card}
      data-testid={`trust-db-${view.database}`}>
      <div className="flex flex-wrap items-baseline gap-3">
        <h3 className="text-sm font-semibold" style={strong}>{view.database}</h3>
        <Floor floor={view.floor} />
      </div>
      <Grandfathered database={view.database} record={view.grandfathered} />
      {rows.length === 0 && (
        <div data-testid={`trust-no-classes-${view.database}`} className="text-xs"
          style={muted}>
          No action classes yet: the ledger lists every class once this
          database&apos;s executor starts.
        </div>
      )}
      {['self_initiated', 'incident'].map(kind => (
        <TrustTable key={kind} database={view.database} kind={kind} compact={compact}
          rows={rows.filter(r => r.kind === kind)} isAdmin={isAdmin}
          onRevalidate={onRevalidate} shadow={view.shadow || []} />
      ))}
    </div>
  )
}

function Floor({ floor }) {
  if (!floor?.known) {
    return <span className="text-xs" style={muted}>Observation start unknown</span>
  }
  return (
    <span className="text-xs" style={muted}>
      Observed {floor.observed} (<Term id="minimum-evidence">minimum evidence</Term>:
      L2 after {floor.required_l2}, L3
      after {floor.required_l3})
    </span>
  )
}

function Grandfathered({ database, record }) {
  if (!record) return null
  const seeded = record.seeded || []
  return (
    <div data-testid={`trust-grandfathered-${database}`} className="text-xs" style={muted}>
      The trust ledger took over on {formatTime(record.migrated_at)}.
      {seeded.length === 0
        ? ' Nothing ran unattended under the time ramp, so nothing was grandfathered.'
        : ' Kept from the time ramp (grandfathered, demotes like any level): '
          + seeded.map(s => `${s.family}/${s.class} ${s.level}`).join(', ')}
    </div>
  )
}
