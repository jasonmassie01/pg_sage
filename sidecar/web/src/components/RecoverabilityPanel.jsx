import { useEffect, useLayoutEffect } from 'react'
import { useAPI } from '../hooks/useAPI'
import { QueryState } from './QueryState'
import { LoadingSpinner } from './LoadingSpinner'
import { TimeAgo } from './TimeAgo'
import { formatDuration } from '../lib/recoverability'

// drill-01d: whether a database can be restored, from its restore drills
// (drill-01a) and the backup isolation evidence (drill-01b). The database
// page shows the panel; the fleet overview shows one line with the spec's
// number, databases with a passed drill in the last 35 days. Read-only:
// nothing here starts a drill.

const STATUS = {
  passed: { label: 'Passed', color: 'var(--green)' },
  failed: { label: 'Failed', color: 'var(--red)' },
  stale: { label: 'Stale', color: 'var(--yellow)' },
  never_drilled: { label: 'Never drilled', color: 'var(--yellow)' },
  unknown: { label: 'Unknown', color: 'var(--text-secondary)' },
}

const muted = { color: 'var(--text-secondary)' }

function historyURL(database) {
  if (!database || database === 'all') return null
  return `/api/v1/databases/${encodeURIComponent(database)}/restore-drills?limit=20`
}

// The API reads latest and last_pass separately. A drill can finish between those reads.
function samePass(latest, pass, database) {
  if (latest?.passed !== true || pass?.passed !== true) return false
  if (latest.failure || pass.failure) return false
  if (latest.database !== database || pass.database !== database) return false
  if (!Number.isSafeInteger(latest.id) || latest.id <= 0 || latest.id !== pass.id) return false
  const other = pass.recovery_summary
  if (other != null && other !== latest.recovery_summary) return false
  const times = [latest.requested_at, latest.finished_at]
  if (latest.recovery_point != null) times.push(latest.recovery_point)
  if (times.some(t => typeof t !== 'string' || !Number.isFinite(Date.parse(t)))) return false
  if (Date.parse(latest.requested_at) > Date.parse(latest.finished_at)) return false
  const durations = [latest.rto_seconds, latest.rpo_seconds]
  if (durations.some(n => n != null && (!Number.isFinite(n) || n < 0))) return false
  return ['requested_at', 'finished_at', 'recovery_point', 'rto_seconds', 'rpo_seconds', 'kind',
    'provider', 'rpo_reason']
    .every(key => latest[key] === pass[key])
}

function displayStatus(data, database, stale) {
  if ([data, data?.latest, data?.last_pass].some(row =>
    row?.database != null && row.database !== database)) return null
  if (data?.latest?.passed === false) return STATUS.failed
  if (typeof data?.status !== 'string' || !Object.hasOwn(STATUS, data.status)) return STATUS.unknown
  if (data.status !== 'passed') return STATUS[data.status]
  if (stale) return STATUS.stale
  const pass = data.last_pass ?? data.latest
  return data.database === database && samePass(data.latest, pass, database)
    ? STATUS.passed : STATUS.unknown
}

function LastDrill({ drill, priorPass, summary }) {
  if (!drill) return null
  const interval = formatDuration(drill.rpo_seconds)
  const inline = Boolean(summary) || interval === '0 s'
  return (
    <div className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
      {summary && <p className="basis-full">{summary}</p>}
      <span data-testid="recoverability-last">
        {priorPass ? 'Last pass' : 'Last drill'} <TimeAgo timestamp={drill.finished_at} />
        {' '}({drill.passed ? 'passed' : 'failed'}, {drill.kind || 'unknown kind'} on
        {' '}{drill.provider || 'unknown provider'})
      </span>
      <span data-testid="recoverability-rpo" title="Time from the write marker to the backup">
        RPO {interval}
        {inline && <span style={muted}> (time from the write marker to the backup)</span>}
        {drill.rpo_seconds == null && drill.rpo_reason
          ? <span style={muted}> ({drill.rpo_reason})</span> : null}
      </span>
      <span data-testid="recoverability-rto">RTO {formatDuration(drill.rto_seconds)}</span>
      <p className="basis-full text-xs" style={muted}>
        {!inline && 'RPO measures the time from the marked write to the backup point. '}
        RPO cannot tell you whether any writes were lost.
      </p>
    </div>
  )
}

function IsolationLine({ isolation }) {
  let text = 'Unknown whether backups survive a delete of the database'
  if (isolation?.survives_delete === true) {
    text = 'Backups survive a delete of the database'
  } else if (isolation?.survives_delete === false) {
    text = 'Backups are deleted with the database'
  }
  const detail = isolation?.evidence || isolation?.unavailable
  return (
    <div data-testid="recoverability-isolation" className="text-xs" style={muted}>
      {text}{detail ? `: ${detail}` : ' (no cloud backup evidence)'}
    </div>
  )
}

function StatusReason({ data }) {
  if (data.status === 'unknown') {
    return (
      <div className="text-sm space-y-2">
        <p>pg_sage cannot confirm this database can be restored.
          {data.reason === 'clone.provider is none' && ' No test copy provider is configured.'}
        </p>
        <p>Ask the database owner to set up a restore test on a separate copy.</p>
        <details>
          <summary className="cursor-pointer underline underline-offset-4" style={muted}>
            Restore test setup details
          </summary>
          <p data-testid="recoverability-unknown" className="mt-2" style={muted}>
            Unknown: {data.reason || 'no restore drill can run'}.
            {data.advice ? ` ${data.advice}` : ''}
          </p>
        </details>
      </div>
    )
  }
  if (!data.reason || data.status === 'failed') return null
  return <div className="text-sm" style={muted}>{data.reason}</div>
}

function failureMessage({ latest, reason }) {
  if (latest?.passed === false && typeof latest.failure === 'string' && latest.failure.trim()) {
    return `The newest restore drill failed. ${latest.failure}`
  }
  if (typeof reason === 'string' && reason.trim()) return reason
  return 'A restore failed. Check the drill log and test a fresh copy.'
}

function RestoreForecast({ estimate }) {
  if (estimate?.samples !== 5) return null
  const { seconds, explanation } = estimate
  if (!Number.isFinite(seconds) || seconds <= 0) return null
  if (typeof explanation !== 'string' || !explanation.trim()) return null
  return <p className="text-sm">{explanation.trim()}</p>
}

function PanelBody({ data, status }) {
  if (!status) {
    return <p role="alert" className="text-sm">
      Restore history unavailable. It identifies a different database.
    </p>
  }
  const latest = data?.latest
  const previous = data?.last_pass ?? latest
  const priorPass = status === STATUS.failed && previous?.passed === true
  const shown = priorPass ? previous : latest
  const summary = status === STATUS.passed && typeof latest.recovery_summary === 'string'
    ? latest.recovery_summary.trim() : ''
  return (
    <div className="space-y-2">
      <div className="flex items-center gap-2">
        <span data-testid="recoverability-status" className="text-sm font-medium"
          style={{ color: status.color }}>{status.label}</span>
      </div>
      {status === STATUS.failed && (
        <div role="alert" data-testid="recoverability-failure" className="text-sm rounded p-2"
          style={{ border: '1px solid var(--red)', color: 'var(--red)' }}>
          {failureMessage(data)}
        </div>
      )}
      <StatusReason data={data || {}} />
      {priorPass && <p className="text-sm">
        An earlier restore worked. {Number.isInteger(data.window_days) && data.window_days > 0 &&
          <>The {data.window_days}-day history does not prove recovery. </>}
        Resolve the latest failure and test a new copy
        before relying on recovery.
      </p>}
      <LastDrill drill={shown} priorPass={priorPass} summary={summary} />
      {status === STATUS.passed && <RestoreForecast estimate={data.next_restore} />}
      <IsolationLine isolation={data?.isolation} />
      {data?.next_full_copy_cost_label && (
        <div data-testid="recoverability-cost" className="text-xs" style={muted}>
          Next full-copy drill: {data.next_full_copy_cost_label}
        </div>
      )}
    </div>
  )
}

// RecoverabilityPanel is the database page's card for one database.
export function RecoverabilityPanel({ database, backup, recheck, setConflict }) {
  const query = useAPI(historyURL(database), 60000)
  const stale = query.stale || Boolean(query.error)
  const status = displayStatus(query.data, database, stale)
  const failed = backup?.issue === 'test_restore_failed'
  const claimsPass = backup?.state === 'ok' || backup?.issue === 'restore_test_due'
  const conflict = claimsPass && status === STATUS.failed
  // Withdraw this particular answer before paint, even if the user then closes history.
  useLayoutEffect(() => {
    if (status === STATUS.failed || status === STATUS.passed) {
      setConflict?.(conflict ? backup : null)
    }
  }, [backup, conflict, setConflict, status])
  // Recheck once per conflicting history read, never on each new copy of the same answer.
  useEffect(() => {
    if (!stale && (conflict || (failed && status === STATUS.passed))) recheck?.()
  }, [conflict, failed, query.data, recheck, stale, status])
  if (!historyURL(database)) return null
  return (
    <section data-testid="recoverability" className="rounded p-4 space-y-3"
      style={{ background: 'var(--bg-card)', border: '1px solid var(--border)' }}>
      <h2 className="text-base font-semibold">Recoverability</h2>
      <QueryState query={query} skeleton={<LoadingSpinner />}>
        {data => {
          if (failed && status && status !== STATUS.failed) {
            return <PanelBody data={{ ...data, status: 'failed', reason: undefined }}
              status={STATUS.failed} />
          }
          return <PanelBody data={data} status={status} />
        }}
      </QueryState>
    </section>
  )
}

// FleetRecoverabilityLine is the fleet overview's one line; it renders
// nothing until a well-formed count arrives.
export function FleetRecoverabilityLine() {
  const { data, error, stale } = useAPI('/api/v1/fleet/recoverability', 60000)
  if (error || stale) return null
  if (!Number.isInteger(data?.total) || !Number.isInteger(data?.passed)) return null
  const noun = data.total === 1 ? 'database' : 'databases'
  const days = Number.isInteger(data.window_days) ? data.window_days : 35
  const median = typeof data.median_rto_seconds === 'number'
    ? `; median RTO ${formatDuration(data.median_rto_seconds)}` : ''
  return (
    <div data-testid="fleet-recoverability" className="text-sm" style={muted}>
      {data.passed} of {data.total} {noun} passed a restore drill in the last {days} days
      {median}
    </div>
  )
}
