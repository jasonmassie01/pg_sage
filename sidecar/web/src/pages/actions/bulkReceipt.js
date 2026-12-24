import { bulkSummary } from './bulkApprove'

const statuses = new Set(['approved', 'scheduled', 'refused', 'failed',
  'indeterminate', 'executed_but_unrecorded', 'executing'])

export const unconfirmed = 'Outcome unknown. Check execution history for each request. ' +
  'Do not retry until you can confirm what ran.'

// Require one receipt per submitted item, in request order. Counts without
// identities cannot establish which specific approvals the service accepted.
function matchesReceipt(row, item) {
  if (row?.id !== item.id || row.database !== item.database || !statuses.has(row.status)) {
    return false
  }
  if (row.reason != null && typeof row.reason !== 'string') return false
  for (const flag of ['executed', 'execution_started']) {
    if (Object.hasOwn(row, flag) && typeof row[flag] !== 'boolean') return false
  }
  return !row.executed || !['refused', 'scheduled', 'failed'].includes(row.status)
}

function progress(row) {
  if (row.status === 'refused' && row.code === 'not_pending') {
    return 'Request changed or already decided. Check In progress and History before acting.'
  }
  if (row.status === 'executed_but_unrecorded') {
    return 'The change ran without a record. Reconcile the execution attempt before any retry.'
  }
  if (row.status === 'indeterminate') return unconfirmed
  if (row.status === 'executing' || row.execution_started === true && row.executed !== true) {
    return 'Execution started. Check In progress and History for completion before acting.'
  }
  if (row.status === 'approved' && row.executed === false) {
    return 'Approved. Execution unconfirmed. Check the execution attempt before acting.'
  }
  return ''
}

export function receiptReason(row) {
  const caution = progress(row)
  if (caution) return caution + (row.reason ? ' ' + row.reason : '')
  if (row.status === 'failed') return 'Approved, but execution failed. ' + (row.reason || '')
  if (row.status === 'refused') return 'Not approved. ' + (row.reason || '')
  return ''
}

export function bulkReceipt(items, body) {
  const rows = body?.results
  if (!Array.isArray(rows) || rows.length !== items.length ||
      !rows.every((row, i) => matchesReceipt(row, items[i]))) return null
  const counts = { approved: 0, scheduled: 0, refused: 0, failed: 0 }
  for (const row of rows) {
    if (Object.hasOwn(counts, row.status)) counts[row.status]++
  }
  for (const [status, n] of Object.entries(counts)) {
    if (Object.hasOwn(body, status) && body[status] !== n) return null
  }
  const warning = rows.map(progress).find(Boolean)
  const ok = !warning && !counts.failed && !!(counts.approved || counts.scheduled)
  const summary = counts.failed || counts.refused === rows.length
    ? Object.entries(counts).filter(([, n]) => n).map(([k, n]) => n + ' ' + k).join(', ')
    : bulkSummary(counts)
  return { ok, text: warning || summary }
}
