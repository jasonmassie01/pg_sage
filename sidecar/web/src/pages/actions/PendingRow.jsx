/* eslint-disable react-refresh/only-export-components */
import { LiveTimeAgo } from '../../components/TimeAgo'
import { SQLBlock } from '../../components/SQLBlock'
import { ApprovalCardDetail } from './ApprovalCards'
import { PendingReview } from './PendingReview'
import { pendingDenial } from './pendingDecision'
import { windowOnly } from './cardBinding'
import { revisionPin } from './recommendation'
import { blockerText, rowDatabase } from './workflow'
import { actionRisk, lifecycleStatus } from './actionFormat'
import { CaseRelation } from './CaseRelation'
import { LifecycleDetails } from './LifecycleDetails'
import { SqlSection } from './SqlSection'

// The columns and expanded detail of one queued action in the table view of
// Waiting on you (split out of Actions.jsx by dashboard-31).

const PENDING_RISKS = new Map([
  ['safe', { label: 'Low Risk', color: 'var(--green)' }],
  ['moderate', { label: 'Moderate Risk', color: 'var(--yellow)' }],
  ['high', { label: 'High Risk', color: 'var(--red)' }],
  ['high_risk', { label: 'High Risk', color: 'var(--red)' }],
])

function PendingRisk({ row }) {
  const risk = actionRisk(row)
  const info = PENDING_RISKS.get(risk) || { label: 'Unknown risk', color: 'var(--text-secondary)' }
  return <span style={{ color: info.color }}>{info.label}</span>
}

function Availability({ row, database, modeForDatabase }) {
  const reason = modeForDatabase?.(rowDatabase(row, database)) === 'observation'
    ? 'Database changes are disabled in Observation mode.'
    : blockerText(row.defer_reason || row.blocked_reason)
  return <span style={{ color: reason ? 'var(--yellow)' : 'var(--text-secondary)' }}>
    {reason || (row.eligible === false ? 'Cannot run yet; eligibility reason unavailable.'
      : 'Awaiting your decision; safety checks run again before execution.')}
  </span>
}

function sqlPreview(r) {
  if (typeof r.proposed_sql !== 'string') return 'Unavailable'
  const sql = r.proposed_sql.replace(/\s+/g, ' ').trim()
  return sql.length > 90 ? sql.slice(0, 90) + '...' : sql
}

const BUTTON = 'px-2 py-1 rounded text-xs'

function DecisionCell({ decision }) {
  const { busy, current, target, open } = decision
  const { problem, row } = target
  const reason = pendingDenial(target) || problem
  return (
    <div className="space-y-2" onClick={event => event.stopPropagation()}>
      <div className="flex flex-wrap gap-2">
        <button type="button" onClick={() => open('approve')} data-testid="approve-button"
          disabled={busy || !!reason} title={reason || 'Review the current request and confirm'}
          className={BUTTON} style={{ background: 'var(--green-solid)', color: '#fff' }}>
          {windowOnly(row) ? 'Approve for the next window…' : 'Approve and run…'}
        </button>
        <button type="button" onClick={() => open('reject')} disabled={busy || !!problem}
          data-testid="reject-button" className={BUTTON} aria-expanded={current?.verb === 'reject'}
          style={{ background: 'var(--red-solid)', color: '#fff' }}>Reject</button>
      </div>
      {problem && <p className="text-xs" style={{ color: 'var(--yellow)' }}>{problem}</p>}
      {current && <PendingReview key={current.verb} decision={decision} />}
    </div>
  )
}

// On narrow screens the table header stays available to assistive technology
// and the same visible label accompanies each value, including optional ones.
function labelOnPhone(column) {
  return { ...column, render: row => <>
    <span className="pending-heading" aria-hidden="true" data-label={column.label} />
    {column.render ? column.render(row) : row[column.key]}
  </> }
}

// pendingColumns adds the Recommendation, Policy and Lifecycle columns only
// when a queued row carries them.
export function pendingColumns({ actions, database, modeForDatabase, decision }) {
  const optional = []
  if (actions.some(r => r.recommendation_id)) {
    optional.push({ key: 'recommendation_id', label: 'Saved change', render: revisionPin })
  }
  if (actions.some(r => r.policy_decision)) {
    optional.push({ key: 'policy_decision', label: 'Policy' })
  }
  if (actions.some(r => r.lifecycle_state || r.cooldown_until)) {
    optional.push({ key: 'lifecycle_state', label: 'Lifecycle', render: lifecycleStatus })
  }
  return [
    { key: 'action_risk', label: 'Risk', render: r => <PendingRisk row={r} /> },
    { key: 'database_name', label: 'Database' },
    { key: 'finding_id', label: 'Issue' },
    ...optional,
    { key: 'availability', label: 'Availability', render: r =>
      <Availability row={r} database={database} modeForDatabase={modeForDatabase} /> },
    { key: 'proposed_sql', label: 'SQL Preview', render: sqlPreview },
    { key: 'proposed_at', label: 'Proposed',
      render: r => <LiveTimeAgo timestamp={r.proposed_at} /> },
    { key: 'actions', label: 'Decision', render: r =>
      <DecisionCell decision={decision.forRow(r)} /> },
  ].map(labelOnPhone)
}

function ScriptPart({ title, children }) {
  return (
    <div className="mt-2">
      <div className="text-xs font-medium mb-1"
        style={{ color: 'var(--text-secondary)' }}>
        {title}
      </div>
      {children}
    </div>
  )
}

function ScriptOutput({ output }) {
  const verification = output.verification_sql || []
  return (
    <div>
      <div className="text-xs font-medium mb-1" style={{ color: 'var(--text-secondary)' }}>
        Migration script
      </div>
      <div className="text-xs mb-2" style={{ color: 'var(--text-secondary)' }}>
        {output.filename}
      </div>
      <SQLBlock sql={output.migration_sql} />
      {output.rollback_sql && <ScriptPart title="Rollback script">
        <SQLBlock sql={output.rollback_sql} /></ScriptPart>}
      {verification.length > 0 && <ScriptPart title="Verification SQL">
        {verification.map(sql => <SQLBlock key={sql} sql={sql} />)}</ScriptPart>}
      {(output.pr_title || output.pr_body) && (
        <div className="mt-2 text-xs" style={{ color: 'var(--text-secondary)' }}>
          <div className="font-medium" style={{ color: 'var(--text-primary)' }}>
            PR / CI output
          </div>
          {output.pr_title && <div>{output.pr_title}</div>}
          {output.pr_body && <div>{output.pr_body}</div>}
        </div>
      )}
    </div>
  )
}

// PendingDetail is the expanded view of one queued action.
export function PendingDetail({ row, cases, database, modeForDatabase, onDecided, decision }) {
  return (
    <div className="space-y-3">
      <CaseRelation row={row} cases={cases} database={database} />
      <ApprovalCardDetail action={row} onDecided={onDecided} table={decision}
        mode={modeForDatabase?.(rowDatabase(row, database))} />
      <SqlSection title="Proposed SQL" sql={row.proposed_sql} />
      {row.rollback_sql && <SqlSection title="Rollback SQL" sql={row.rollback_sql} />}
      {row.script_output && <ScriptOutput output={row.script_output} />}
      <LifecycleDetails row={row} />
    </div>
  )
}
