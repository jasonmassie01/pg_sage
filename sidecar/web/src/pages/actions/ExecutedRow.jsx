/* eslint-disable react-refresh/only-export-components */
import { LiveTimeAgo } from '../../components/TimeAgo'
import { VerificationOutcome } from '../../components/VerificationOutcome'
import {
  canRollBackRow, isQueuedRow, queuedAttempts, queuedLabels, queuedStop, rollbackButtonLabel,
  showsRollbackReason,
} from './ledger'
import { reviewedTarget } from './rollbackReview'
import { RollbackButton } from './RollbackControl'
import { actionLabel, riskLabel } from './workflow'
import { actionRisk, actionStatus, verificationStatus } from './actionFormat'
import { CaseRelation } from './CaseRelation'
import { SqlSection } from './SqlSection'

// The columns and expanded detail of one change record in the In progress
// and History lists (split out of Actions.jsx by dashboard-31).

const GREY = { bg: 'rgba(107,114,128,0.15)', color: 'var(--text-secondary)' }
const OUTCOME_STYLES = new Map([
  ['success', { bg: 'rgba(34,197,94,0.15)', color: 'var(--green)', label: 'Success' }],
  ['failed', { bg: 'rgba(239,68,68,0.15)', color: 'var(--red)', label: 'Failed' }],
  ['expired', { ...GREY, label: 'Expired' }],
  ['rejected', { ...GREY, label: 'Rejected' }],
  ['rolled_back', { bg: 'rgba(245,158,11,0.15)', color: 'var(--yellow)',
    label: 'Rolled Back' }],
  ['pending', { bg: 'rgba(59,130,246,0.15)', color: 'var(--blue, #3b82f6)',
    label: 'Monitoring' }],
])

// outcomeStyle returns a fresh copy, so a caller may relabel it.
function outcomeStyle(outcome) {
  const known = OUTCOME_STYLES.get(outcome)
  return known ? { ...known } : { ...GREY, label: outcome || 'Unknown' }
}

const SUMMARY_VERBS = new Map([
  ['drop_index', t => `Dropped index${t ? ' ' + t : ''}`],
  ['create_index', t => `Created index${t ? ' on ' + t : ''}`],
  ['vacuum', t => `Vacuumed${t ? ' ' + t : ' table'}`],
  ['analyze', t => `Updated statistics${t ? ' for ' + t : ''}`],
  ['reindex', t => `Reindexed${t ? ' ' + t : ''}`],
  ['alter', t => `Altered${t ? ' ' + t : ' object'}`],
])

// Old servers omitted the target. Only name a relation in simple, unquoted
// statements whose complete shape is known. Never infer it from the last token.
function legacyTarget(sql) {
  if (typeof sql !== 'string') return ''
  const name = /^CREATE INDEX (?:CONCURRENTLY )?\w+ ON (?:public\.)?(\w+) *\(\w+\);?$/i
  const table = /^(?:VACUUM|ANALYZE) (?:public\.)?(\w+);?$/i
  return name.exec(sql)?.[1] || table.exec(sql)?.[1] || ''
}

function lifecycle(r) {
  if (queuedStop(r) || !r.run_state || typeof r.label !== 'string' ||
    typeof r.result_text !== 'string') return null
  return r
}

function actionSummary(r) {
  const stop = queuedStop(r)
  if (stop) return stop.summary
  if (lifecycle(r)) return r.result_text
  if (isQueuedRow(r)) return `Proposed: ${actionLabel(r.action_type)}`
  if (r.outcome === 'failed' && r.rollback_reason) {
    const short = r.rollback_reason.length > 80
      ? r.rollback_reason.slice(0, 80) + '...'
      : r.rollback_reason
    return <span style={{ color: 'var(--red)' }}>{short}</span>
  }
  if ((r.outcome === 'expired' || r.outcome === 'rejected') && r.rollback_reason) {
    return r.rollback_reason
  }
  if (!['success', 'rolled_back', 'rollback_failed', 'rollback_skipped',
    'rolling_back', 'monitoring', 'pending'].includes(r.outcome)) {
    return 'Execution unconfirmed'
  }
  const target = legacyTarget(r.sql_executed)
  const verb = SUMMARY_VERBS.get((r.action_type || '').toLowerCase())
  if (verb) return verb(target)
  const raw = r.action_type || ''
  return raw.charAt(0).toUpperCase() + raw.slice(1)
}

const RISK_COLORS = new Map([['safe', 'var(--green)'], ['moderate', '#b58900'],
  ['high', 'var(--red)'], ['high_risk', 'var(--red)']])

function OutcomeBadge({ row }) {
  const status = queuedStop(row)?.status || actionStatus(row)
  const state = lifecycle(row)
  if (state) return <strong>{state.label}</strong>
  const s = outcomeStyle(status)
  if (isQueuedRow(row) && Object.hasOwn(queuedLabels, status)) s.label = queuedLabels[status]
  return (
    <span className="px-2 py-0.5 rounded-full text-xs
      font-medium inline-block"
      style={{ background: s.bg, color: s.color }}>
      {s.label}
    </span>
  )
}

function RiskBadge({ row }) {
  if (queuedStop(row)) {
    return <span title="Check the database before making another change.">Check required</span>
  }
  const risk = actionRisk(row)
  const c = RISK_COLORS.get(risk) || 'var(--text-secondary)'
  return (
    <span className="px-2 py-0.5 rounded-full text-xs font-medium
      inline-block"
      title="risk tier; executed rows are only logged here, queued rows await approval"
      style={{ border: `1px solid ${c}`, color: c }}>
      {riskLabel(risk)}
    </span>
  )
}

function Attempts({ row }) {
  if (isQueuedRow(row)) {
    return <span title="Attempts for this change">{queuedAttempts(row) ?? '—'}</span>
  }
  const n = Number(row.attempts) || 1
  return n > 1
    ? <span title="times pg_sage attempted this action"
      style={{ color: 'var(--amber, #b58900)' }}>{n}×</span>
    : <span style={{ color: 'var(--text-secondary)' }}>1</span>
}

function typeLabel(r) {
  const t = (r.action_type || '').replace(/_/g, ' ')
  return t.charAt(0).toUpperCase() + t.slice(1)
}

function shortcut(row, database) {
  return row.undo_available === true && canRollBackRow(row) && reviewedTarget(row, database)
}

function summaryCell(row, open, database) {
  const target = row.record_kind === 'executed' && typeof row.index_target === 'string'
    ? row.index_target : ''
  const db = open && shortcut(row, database)
  const action = rollbackButtonLabel(row)
  if (!target && !db) return actionSummary(row)
  return <div className="space-y-1">
    {target && <strong className="block [overflow-wrap:anywhere]"><bdi>{target}</bdi></strong>}
    <span className="block">{actionSummary(row)}</span>
    {db && <RollbackButton row={row} database={database} onOpen={open}
      label={action + ': ' + (target || typeLabel(row)) + ' on ' + db + ', change ' + row.id} />}
  </div>
}

// executedColumns adds the Attempts, Verification and Database columns only
// when a loaded row carries them.
export function executedColumns(actions, open, database) {
  const optional = []
  if (actions.some(r => queuedStop(r) || Number(r.attempts) > 1)) {
    optional.push({ key: 'attempts', label: 'Attempts', render: r => <Attempts row={r} /> })
  }
  if (actions.some(r => !lifecycle(r) &&
    (queuedStop(r) || r.verification_status || r.verification_outcome))) {
    optional.push({ key: 'verification_status', label: 'Verification',
      render: r => lifecycle(r)?.label || queuedStop(r)?.verification || verificationStatus(r) })
  }
  if (actions.some(r => r.database_name)) {
    optional.push({ key: 'database_name', label: 'Database' })
  }
  return [
    { key: 'action_type', label: 'Type', render: typeLabel },
    { key: 'summary', label: 'Summary', render: r => summaryCell(r, open, database) },
    { key: 'outcome', label: 'Outcome', render: r => <OutcomeBadge row={r} /> },
    { key: 'action_risk', label: 'Risk', render: r => <RiskBadge row={r} /> },
    ...optional,
    { key: 'executed_at', label: 'When',
      render: r => <LiveTimeAgo timestamp={r.executed_at} /> },
  ]
}

function ReasonBox({ title, color, tone, children }) {
  return (
    <div className="p-3 rounded text-sm"
      style={{ background: `rgba(${tone},0.1)`, border: `1px solid rgba(${tone},0.3)` }}>
      <div className="text-xs font-medium mb-1" style={{ color }}>
        {title}
      </div>
      {children}
    </div>
  )
}

function DetailFooter({ row }) {
  return (
    <div className="flex flex-wrap gap-x-4 gap-y-1 text-xs"
      style={{ color: 'var(--text-secondary)' }}>
      {row.finding_id && <span>Issue #{row.finding_id}</span>}
      {row.database_name && <span>Database: {row.database_name}</span>}
      {row.measured_at && <span>Updated <LiveTimeAgo timestamp={row.measured_at} /></span>}
    </div>
  )
}

function StoppedDetail({ stop, row, cases, database }) {
  const receipt = { ...row, finding_id: stop.finding }
  return (
    <div className="space-y-3">
      <ReasonBox title="Check required" color="var(--yellow)" tone="245,158,11">
        {stop.id && <strong>Change #{stop.id}</strong>}
        <p>{stop.reason}</p>
        <p><strong>Do not retry.</strong> Ask the database owner to check the approval,
          logs and current state of the object.</p>
      </ReasonBox>
      <CaseRelation row={receipt} cases={cases} database={database} />
      <DetailFooter row={receipt} />
    </div>
  )
}

// ExecutedDetail is the expanded view of one change record.
export function ExecutedDetail({ row, cases, database, canRollback, onRollback }) {
  const stop = queuedStop(row)
  if (stop) return <StoppedDetail stop={stop} row={row} cases={cases} database={database} />
  const proposed = isQueuedRow(row) || row.outcome === 'expired' || row.outcome === 'rejected'
  const unknown = row.run_state === 'unknown'
  const sqlTitle = unknown ? 'SQL to check' : proposed ? 'Proposed SQL' : 'SQL Executed'
  return (
    <div className="space-y-3">
      {row.outcome === 'failed' && row.rollback_reason && (
        <ReasonBox title="Error Details" color="var(--red)" tone="239,68,68">
          <code className="text-xs"
            style={{ color: 'var(--text-primary)', wordBreak: 'break-all' }}>
            {row.rollback_reason}
          </code>
        </ReasonBox>
      )}
      {showsRollbackReason(row) && (
        <ReasonBox title="Rollback Reason" color="var(--yellow)" tone="245,158,11">
          <span className="text-xs" style={{ color: 'var(--text-primary)' }}>
            {row.rollback_reason}
          </span>
        </ReasonBox>
      )}
      {lifecycle(row) && <p><strong>{row.label}</strong> · {row.result_text}</p>}
      <SqlSection title={sqlTitle} sql={row.sql_executed} />
      <CaseRelation row={row} cases={cases} database={database} />
      <VerificationOutcome outcome={row.verification_outcome} />
      {row.rollback_sql && <SqlSection title="Rollback SQL" sql={row.rollback_sql} />}
      {canRollback && !shortcut(row, database) &&
        <RollbackButton row={row} database={database} onOpen={onRollback} />}
      <DetailFooter row={row} />
    </div>
  )
}
