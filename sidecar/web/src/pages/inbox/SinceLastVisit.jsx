import { ErrorBanner } from '../../components/ErrorBanner'
import { RollbackDialog } from '../actions/RollbackControl'
import { ledgerHref, localID, outcomeLinks } from '../actions/actionFocus'
import { ROLLBACK_LABELS, VERDICT_LABELS } from '../../lib/outcomes'
import { formatTime } from '../../lib/time'
import { actionSnapshot, useInboxUndo } from './useInboxUndo'

const muted = { color: 'var(--text-secondary)' }
const accent = { color: 'var(--accent)' }
const caution = { color: 'var(--yellow)' }
const rowKey = row => `${row.database}-${row.action_id}`
const rollbackLabels = {
  ...ROLLBACK_LABELS, rollback_skipped: 'Rollback skipped', rollback_withheld: 'Rollback withheld',
  rolling_back: 'Recovery unconfirmed', available: 'Rollback on file',
}

function identified(row, scope) {
  if (typeof row?.database !== 'string' || !row.database.trim() || row.database === 'all') {
    return false
  }
  if (scope && scope !== 'all' && row.database !== scope) return false
  const id = localID(row.action_id)
  return id && (row.action_id_text == null || row.action_id_text === id)
    && (row.finding_id_text == null || localID(row.finding_id) === row.finding_id_text)
}

// Both lists can contain the same event. Old harm belongs above the time
// window, even after a visit. Never merge identical local IDs across databases.
function activityRows(changes, outstanding, database) {
  const known = new Map()
  const recovery = []
  const recent = []
  let invalid = false
  for (const source of [outstanding, changes]) {
    if (source == null) continue
    if (!Array.isArray(source)) {
      invalid = true
      continue
    }
    for (const row of source) {
      if (!identified(row, database)) {
        invalid = true
        continue
      }
      const key = rowKey(row)
      const previous = known.get(key)
      if (previous) {
        if (actionSnapshot(previous) !== actionSnapshot(row)) invalid = true
        continue
      }
      known.set(key, row)
      if (source === outstanding || row.outstanding === true) recovery.push(row)
      else recent.push(row)
    }
  }
  return { recovery, recent, rows: [...known.values()], invalid }
}

function RollbackState({ row, reason }) {
  if (reason && row.rollback_state === 'rolled_back') {
    return <span>Rolled back: {reason}</span>
  }
  if (reason) return <span>Rollback confirmed. Waiting for the ledger to update.</span>
  return <span>{rollbackLabels[row.rollback_state] || 'Rollback status unknown'}</span>
}

function Times({ row }) {
  const receipt = row.rollback_state === 'rolled_back' && row.recovered_at
  const attempt = !receipt && row.activity_kind === 'recovery' && row.activity_at
  return (
    <div className="flex flex-wrap gap-x-3 text-xs" style={muted}>
      <span>Executed {formatTime(row.executed_at)}</span>
      {row.decided_at && <span>Outcome recorded {formatTime(row.decided_at)}</span>}
      {receipt && <span>Reversed {formatTime(receipt)}</span>}
      {attempt && <span>Recovery update {formatTime(attempt)}</span>}
    </div>
  )
}

function Effect({ row }) {
  const value = row.measured?.change_pct
  if (!Number.isFinite(value)) {
    return row.measured_reason ? <span>Not measured: {row.measured_reason}</span> : null
  }
  return <span>Measured {value > 0 ? '+' : ''}{value}% {row.measured.metric}</span>
}

function Links({ row, undo }) {
  const { action, issue } = outcomeLinks(row)
  return (
    <div className="flex flex-wrap items-center gap-3 text-xs">
      {action && <a href={action} className="underline"
        aria-label={`Open action ${row.action_id} on ${row.database}`}
        style={accent}>Open action {row.action_id}</a>}
      {issue && <a href={issue} className="underline"
        aria-label={`Open issue for action ${row.action_id} on ${row.database}`}
        style={accent}>Open issue</a>}
      {undo.eligible(row) && (
        <button type="button" onClick={() => undo.open(row)} disabled={undo.busy}
          title={`Review the stored rollback for ${row.database}. Nothing runs until you confirm.`}
          className="px-2 py-1 rounded text-xs disabled:opacity-50"
          style={{ background: 'var(--yellow)', color: '#111827' }}>Undo</button>
      )}
    </div>
  )
}

function ChangeRow({ row, undo }) {
  return (
    <li data-testid={`inbox-change-${rowKey(row)}`}
      className="space-y-1 rounded border p-3 text-sm break-words"
      style={{ borderColor: 'var(--border)', background: 'var(--bg-card)' }}>
      <div className="flex flex-wrap items-baseline justify-between gap-x-2">
        <span style={{ color: 'var(--text-primary)' }} className="font-medium">
          {row.what || row.action_type || 'Change'}</span>
        <span style={muted}>{row.database}</span>
      </div>
      {row.reason && <p>{row.reason}</p>}
      <div className="flex flex-wrap gap-x-3 text-xs" style={muted}>
        <span>{VERDICT_LABELS[row.verdict] || row.verdict}</span>
        <Effect row={row} />
        <RollbackState row={row} reason={undo.reason(row)} />
      </div>
      <Times row={row} />
      <Links row={row} undo={undo} />
    </li>
  )
}

function LedgerGaps({ gaps, shown }) {
  if (!gaps?.partial) return null
  const parts = []
  if (gaps.failed?.length) parts.push(`Could not read the ledger of: ${gaps.failed.join(', ')}.`)
  if (gaps.cut) parts.push(`Showing the newest ${shown} changes; the Ledger page has the rest.`)
  if (gaps.reason) parts.push(gaps.reason)
  return <p role="status" data-testid="inbox-ledger-partial" className="text-xs"
    style={caution}>{parts.join(' ') || 'The ledger may be incomplete. Refresh to check again.'}</p>
}

function UndoReview({ undo }) {
  if (undo.error) return <ErrorBanner message={undo.error} />
  if (undo.loading) {
    return <p role="status" className="text-sm" style={muted}>
      Checking the selected action.{' '}
      <button type="button" className="underline" onClick={undo.close}>Cancel</button></p>
  }
  if (!undo.dialog) return null
  return <RollbackDialog row={undo.dialog} database={undo.dialog.database_name}
    surface="inbox" riskTier={undo.risk} onClose={undo.close} onDone={undo.done} />
}

function Activity({ changes, outstanding, label, query = {}, canUndo, gaps, database }) {
  const { rows, recovery, recent, invalid } = activityRows(changes, outstanding, database)
  const complete = !query.loading && !query.stale && !query.error && !gaps?.partial && !invalid
  const undo = useInboxUndo(rows, complete && canUndo === true && !!database, query)
  const change = row => <ChangeRow key={rowKey(row)} row={row} undo={undo} />
  return (
    <section className="space-y-2" aria-label="Since you were last here">
      <h2 className="text-sm font-semibold" style={{ color: 'var(--text-primary)' }}>
        Since you were last here</h2>
      <p className="text-xs" data-testid="inbox-since-label" style={muted}>{label}{' '}
        <a href={ledgerHref(database)} className="underline" style={accent}>
          Open the outcome ledger</a></p>
      {query.error && <ErrorBanner message={`The outcome ledger could not be read: ${query.error}`}
        onRetry={query.refetch} />}
      {invalid && <ErrorBanner onRetry={query.refetch}
        message="Some action records do not match. Refresh the ledger before acting." />}
      <LedgerGaps gaps={gaps} shown={changes?.length || 0} />
      {recovery.length > 0 && <>
        <h3 className="text-sm font-medium" style={caution}>Recovery needs review</h3>
        <p className="text-xs" style={muted}>Includes earlier changes until recovery is confirmed.
          Open an action to inspect it before deciding whether to undo it.</p>
        <ul className="space-y-2">{recovery.map(change)}</ul>
      </>}
      {recent.length > 0 && <>
        {recovery.length > 0 && <h3 className="text-sm font-medium">Other activity</h3>}
        <ul className="space-y-2">{recent.map(change)}</ul>
      </>}
      {rows.length === 0 && complete &&
        <p className="text-sm" style={muted}>No changes in this window.</p>}
      <UndoReview undo={undo} />
    </section>
  )
}

export function SinceLastVisit(props) {
  // Leaving a database or changing privileges clears the request and any
  // private local reasons, even if the same action is selected again later.
  return <Activity key={JSON.stringify([props.database, props.canUndo])} {...props} />
}
