import { useEffect, useId, useRef, useState } from 'react'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { canRollBackRow, rollbackButtonLabel, rollbackUnavailableReason } from './ledger'
import { postRollback, reviewedTarget } from './rollbackReview'

// Rollback from the Actions ledger (dashboard-10). The button opens a
// ConfirmDialog that shows the action id, target database, exact rollback SQL
// and risk tier; nothing is sent until Confirm, and a failure stays in the
// open dialog. The request body is {reason, record_kind}, the reason now
// typed by the operator (ux-01b) instead of a fixed string.

const buttonStyle = { background: 'var(--yellow)', color: '#111827' }

export function RollbackButton({ row, database, onOpen, label }) {
  const reasonId = useId()
  const invalid = canRollBackRow(row) && !reviewedTarget(row, database)
  const note = typeof row.rollback_unavailable === 'string' ? row.rollback_unavailable : ''
  const reason = invalid ? note || 'Refresh the ledger. The server could not verify this execution.'
    : rollbackUnavailableReason(row)
  if (reason) {
    return (
      <div className="space-y-1">
        <button type="button" data-testid="rollback-action-button" disabled
          aria-describedby={reasonId} className="px-2 py-1 rounded text-xs opacity-50"
          style={buttonStyle}>
          {rollbackButtonLabel(row)}
        </button>
        <p id={reasonId} data-testid="rollback-unavailable-reason" className="text-xs"
          style={{ color: 'var(--text-secondary)' }}>
          {reason}
        </p>
      </div>
    )
  }
  if (!canRollBackRow(row)) return null
  return (
    <button type="button" data-testid="rollback-action-button" aria-label={label}
      onClick={event => { event.stopPropagation(); onOpen(row) }}
      className="mt-1 min-h-11 px-3 py-1 rounded text-sm" style={buttonStyle}>
      {rollbackButtonLabel(row)}
    </button>
  )
}

// A late response must not close or report success for another review.
export function RollbackDialog({ row, database, riskTier, surface, onClose, onDone }) {
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState(null)
  const active = useRef(null)
  const target = reviewedTarget(row, database)
  const error = row && !target ? 'Refresh the ledger and review the current action.' :
    failure?.error
  useEffect(() => () => { active.current = null }, [row, target])
  async function runRollback(reason) {
    if (!target || failure?.locked || active.current) return
    const operation = {}
    active.current = operation
    setBusy(true)
    setFailure(null)
    const result = await postRollback(row, database, reason, surface)
    if (active.current !== operation) return
    active.current = null
    setBusy(false)
    if (result) setFailure(result)
    else onDone(row, reason)
  }
  return (
    <ConfirmDialog open={Boolean(row)} testId="confirm-dialog"
      title={row ? `Roll back action ${row.id}` : ''} action="Roll back"
      database={target} riskTier={riskTier} sql={row?.rollback_preview_sql ?? row?.rollback_sql}
      confirmPhrase={target || (row ? `action ${row.id}` : '')}
      consequence="Confirming asks pg_sage to run this SQL now, subject to safety checks."
      reasonLabel="Why roll it back? (3 to 500 characters, kept with the rollback)"
      busy={busy} error={error} blocked={!target || failure?.locked}
      onConfirm={runRollback} onCancel={onClose} />
  )
}
