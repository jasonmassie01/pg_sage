import { ArrowRight } from 'lucide-react'
import { useAPI } from '../../hooks/useAPI'
import { DatabaseGrade } from './DatabaseGrade'
import './inspection.css'
import {
  DASH, budgetState, connectionLabel, formatRun, haLabel, healthLabel, healthReasons,
  knownCounts, stopLabel, trustState,
} from './runtimeStatus'

const card = { background: 'var(--bg-card)', border: '1px solid var(--border)' }
const muted = { color: 'var(--text-secondary)' }

// In the app the inventory comes from the picker. Standalone renders still
// make a single request and report an absent or unreachable runtime.
export function DatabaseSummary({ database, fleetQuery }) {
  const initial = useAPI(fleetQuery ? null : '/api/v1/databases', 0)
  const fleet = fleetQuery || initial
  const rows = fleet.data?.databases
  const runtime = Array.isArray(rows) && rows.find(row => row?.name === database)
  return (
    <section className="db-inspection rounded-lg p-4 space-y-3"
      style={card} data-testid="db-summary">
      <h2 className="text-lg font-semibold">Database: {database}</h2>
      {fleet.loading && <p className="text-sm" style={muted}>Loading runtime status...</p>}
      {fleet.error && (
        <p className="text-sm" data-testid="summary-runtime-error" style={{ color: 'var(--red)' }}>
          Runtime status unavailable: {fleet.error}
        </p>
      )}
      {Array.isArray(rows) && !runtime && (
        <p className="text-sm" data-testid="summary-not-running" style={{ color: 'var(--yellow)' }}>
          {connectionLabel(undefined, true)}: this sidecar reports no runtime for {database}.
        </p>
      )}
      {runtime && <RuntimeLine runtime={runtime} />}
      <div className="inspect-scores grid gap-3 md:grid-cols-2 md:gap-6">
        {runtime && <DatabaseHealth runtime={runtime} />}
        <DatabaseGrade database={database} />
      </div>
      <details className="pt-2 text-sm" style={{ borderTop: '1px solid var(--border)' }}>
        <summary className="cursor-pointer" style={muted}>Runtime details and look-alikes</summary>
        {runtime && <>
          <RuntimeFacts runtime={runtime} />
          <p className="text-xs pb-3" style={muted}>
            Health starts at 100. Each critical issue costs 25 points and each warning costs 5.
            Stale collection caps health at 25. A disconnect or runtime error scores zero.
          </p>
        </>}
        <LookAlikes database={database} />
      </details>
    </section>
  )
}

function RuntimeLine({ runtime }) {
  const { status } = runtime
  const ha = haLabel(status)
  return (
    <div className="inspect-runtime flex flex-wrap gap-x-4 gap-y-1 text-sm" style={muted}>
      <span data-testid="summary-connection">
        {connectionLabel(runtime)}{ha ? ` · ${ha}` : ''}
      </span>
      <span data-testid="summary-trust">Effective trust: {trustState(status).effective}</span>
      <span data-testid="summary-stop" style={runtime.emergency_stopped
        ? { color: 'var(--red)' } : muted}>Emergency stop: {stopLabel(runtime)}</span>
    </div>
  )
}

// A finding count in the runtime may group differently in Issues. Missing
// counts and unavailable coverage are different from a verified zero.
function counts(status) {
  const { findings_open: open, findings_critical: critical } = status
  if (!knownCounts(status)) return 'Issue counts unavailable'
  const label = open === 1 ? '1 open issue' : `${open} open issues`
  return `${label} · ${critical} critical`
}

function DatabaseHealth({ runtime }) {
  const status = runtime.status || {}
  const score = healthLabel(status)
  const reasons = healthReasons(status).map(reason => /^\d+ warnings?$/.test(reason)
    ? `${reason} (−5 points per warning)` : reason)
  const info = status.findings_info
  if (Number.isSafeInteger(info) && info > 0 && info <= status.findings_open) {
    reasons.push(`${info} informational`)
  }
  const stale = !status.connected || status.collection_freshness !== 'fresh'
  return (
    <div className="min-w-0 space-y-1 text-sm" data-testid="summary-health">
      <div className="flex flex-wrap items-center justify-between gap-x-2">
        <strong className="text-base">Health {score !== DASH ? `${score}/100` : 'unavailable'}</strong>
        <a href={`#/issues?database=${encodeURIComponent(runtime.name)}`}
          className="inline-flex items-center gap-1 min-h-9 underline underline-offset-4"
          style={{ color: 'var(--accent)' }} aria-label={`View issues for ${runtime.name}`}>
          View issues <ArrowRight aria-hidden="true" size={15} />
        </a>
      </div>
      <div>
        <p>Connection, data freshness and issue severity.</p>
        <p className="mt-1" style={status.findings_critical > 0
          ? { color: 'var(--red)' } : undefined}>
          {stale && 'Last known: '}{counts(status)}
        </p>
        {reasons.length > 0 && <p className="mt-1 text-xs" style={muted}>
          {reasons.join(' · ')}
        </p>}
      </div>
    </div>
  )
}

function Fact({ label, testId, children, color }) {
  return (
    <div>
      <dt className="text-xs uppercase tracking-wider" style={muted}>{label}</dt>
      <dd className="text-sm mt-1" data-testid={testId}
        style={{ color: color || 'var(--text-primary)' }}>{children}</dd>
    </div>
  )
}

function RuntimeFacts({ runtime }) {
  const status = runtime.status || {}
  const budget = budgetState(runtime)
  return (
    <dl className="grid gap-3 py-3 sm:grid-cols-2 lg:grid-cols-4">
      <Fact label="Platform / Postgres" testId="summary-version">
        {status.platform || 'Postgres'}{status.pg_version ? ` / ${status.pg_version}` : ''}
      </Fact>
      <Fact label="Last collector run" testId="summary-collector">
        {formatRun(status.collector_last_run)}
      </Fact>
      <Fact label="Last analyzer run" testId="summary-analyzer">
        {formatRun(status.analyzer_last_run)}
      </Fact>
      <Fact label="LLM budget (tokens today)" testId="summary-budget"
        color={budget.exhausted ? 'var(--red)' : undefined}>
        {budget.label}{budget.exhausted ? ' · exhausted' : ''}
      </Fact>
    </dl>
  )
}

// validLookAlikes is the list, [] for a null one, or null when the body
// does not have the documented shape.
function validLookAlikes(data, database) {
  if (data?.database != null && data.database !== database) return null
  if (!data || typeof data !== 'object' || Array.isArray(data)) return null
  if (data.lookalikes === null) return []
  if (!Array.isArray(data.lookalikes)) return null
  const ok = data.lookalikes.every(item => typeof item?.database === 'string' &&
    item.database && Number.isFinite(item.similarity))
  return ok ? data.lookalikes : null
}

function LookAlikes({ database }) {
  const query = useAPI(`/api/v1/fleet/lookalikes?database=${encodeURIComponent(database)}`, 0)
  let body
  if (query.loading) {
    body = <p className="text-sm" style={muted}>Loading look-alikes...</p>
  } else if (query.error && query.errorStatus === 503) {
    body = <p className="text-sm" data-testid="lookalikes-off" style={muted}>
      Fleet learning is not running, so look-alikes are unavailable.</p>
  } else if (query.error) {
    body = <LookAlikesError message={query.error} />
  } else {
    const items = validLookAlikes(query.data, database)
    if (items === null) body = <LookAlikesError message="Invalid look-alikes response" />
    else if (items.length === 0) {
      body = <p className="text-sm" data-testid="lookalikes-none" style={muted}>
        No look-alikes in this database&apos;s fleet-learning boundary.</p>
    } else {
      body = <ul className="text-sm space-y-1" data-testid="lookalikes-list">
        {items.map(item => (
          <li key={item.database} style={{ color: 'var(--text-primary)' }}>
            <span className="font-mono">{item.database}</span>
            <span style={muted}> · {Math.round(item.similarity * 100)}% similar</span>
          </li>
        ))}
      </ul>
    }
  }
  return (
    <div>
      <h3 className="text-xs uppercase tracking-wider mb-1" style={muted}>Look-alikes</h3>
      {body}
    </div>
  )
}

function LookAlikesError({ message }) {
  return (
    <p role="alert" data-testid="lookalikes-error" className="text-sm p-2 rounded"
      style={{ color: 'var(--red)', border: '1px solid var(--red)' }}>
      Could not load look-alikes: {message}
    </p>
  )
}
