import { localID } from './actionFocus'

// Ledger rows come from two id spaces. Only rows the server marks as
// executed (sage.action_log) can be rolled back (G9-B01).
export function isQueuedRow(row) {
  return row.record_kind === 'queued'
}

// A withheld (rollback_skipped) or failed rollback is retried by the same
// endpoint; the button must show exactly then (executor-07).
const retryableRollbacks = ['rollback_skipped', 'rollback_failed']

// A revert abandoned because the index is no longer pg_sage's must not be
// retried; the backend refuses it too.
const abandonedRevertPrefix = 'revert refused: '

function isAbandonedRevert(row) {
  return row.outcome === 'rollback_skipped'
    && String(row.rollback_reason || '').startsWith(abandonedRevertPrefix)
}

// The current API can review work even after the measurement window
// closed. Never infer this extension on a server without lifecycle support.
const checkedStates = new Set(['unverifiable', 'verification_expired', 'applied_pending_restart',
  'interrupted', 'rollback_withheld'])

function isRollbackCandidate(row) {
  if (row.record_kind !== 'executed' || isAbandonedRevert(row)) return false
  if (checkedStates.has(row.outcome)) return row.run_state === 'done' && row.undo_available === true
  return ['success', 'monitoring', 'pending', ...retryableRollbacks].includes(row.outcome)
}

export function undoWithheld(row) {
  return row && Object.hasOwn(row, 'undo_available') &&
    (row.undo_available !== true || (row.run_state != null && row.run_state !== 'done'))
}

export function canRollBackRow(row) {
  if (undoWithheld(row)) return false
  return isRollbackCandidate(row) && Boolean(row.rollback_sql)
}

// An executed action that could be rolled back but has no stored rollback SQL
// shows a disabled Rollback with this reason (dashboard-10).
export function rollbackUnavailableReason(row) {
  if (isRollbackCandidate(row) && undoWithheld(row)) {
    return typeof row.undo_reason === 'string' && row.undo_reason.trim() ||
      'This change has no safe undo available.'
  }
  if (!isRollbackCandidate(row) || row.rollback_sql) return null
  return 'No rollback SQL was stored for this action, so pg_sage cannot roll it back.'
}

export function rollbackButtonLabel(row) {
  if (retryableRollbacks.includes(row.outcome) || row.outcome === 'rollback_withheld') {
    return 'Retry rollback'
  }
  return Object.hasOwn(row, 'undo_available') ? 'Undo' : 'Roll Back Action'
}

export function showsRollbackReason(row) {
  return Boolean(row.rollback_reason)
    && ['rolled_back', ...retryableRollbacks].includes(row.outcome)
}

export const queuedLabels = {
  pending: 'Pending approval',
  approved: 'Approved',
  failed: 'Failed',
  expired: 'Expired',
  rejected: 'Rejected',
  blocked: 'Blocked',
  indeterminate: 'Outcome unknown',
  executed_but_unrecorded: 'Ran without a record',
}

export function queuedAttempts(row) {
  return Number.isSafeInteger(row.attempt_count) && row.attempt_count >= 0
    ? row.attempt_count : null
}

const stops = ['blocked', 'indeterminate', 'executed_but_unrecorded']

// Queue reasons elsewhere may contain raw diagnostics. Only echo the short
// plan receipts from stopReceipt after checking the matching fields.
export function queuedStop(row) {
  if (!isQueuedRow(row)) return null
  const status = [row.status, row.outcome].find(s => stops.includes(s))
  if (!status) return null
  const finding = localID(row.finding_id)
  const sourceID = localID(row.id)
  const id = row.ledger_key === `queue:${sourceID}` ? sourceID : ''
  const attempts = queuedAttempts(row)
  const expected = status === 'blocked' ? 'not_started' : status
  const conflict = (row.status && row.status !== status) || (row.outcome && row.outcome !== status)
    || (row.verification_status && row.verification_status !== expected) || row.verification_outcome
    || (status === 'blocked' && attempts > 0)
  const bound = !conflict && finding && id && row.status === status && row.outcome === status
    && attempts !== null && row.verification_status === expected
  const reason = bound ? row.rollback_reason : ''
  const keys = { id, finding }
  if (!conflict && status === 'blocked') {
    const known = `This step did not run. Reconcile the earlier attempt for finding ${finding}, `
      + 'then cancel this plan.'
    const prior = attempts === 0 && known === reason
    return { ...keys, status, verification: prior ? 'Not started' : 'Unconfirmed',
      summary: prior ? 'This step did not run. Check the earlier attempt.' : 'Review the block.',
      reason: prior ? known : 'Check the approval and current database before taking any action.' }
  }
  if (!conflict && status === 'executed_but_unrecorded') {
    const known = 'This step ran without a recorded result. Reconcile the current attempt, '
      + 'then cancel this plan.'
    return { ...keys, status, verification: 'Record missing',
      summary: 'The change ran without a record.',
      reason: known === reason ? known : 'Check the database and recover the missing record.' }
  }
  const known = 'This step may have run. Reconcile the current attempt, then cancel this plan.'
  return { ...keys, status: 'indeterminate', verification: 'Unconfirmed',
    summary: 'The change may have run.',
    reason: known === reason ? known : 'Inspect the execution attempt and current database.' }
}
