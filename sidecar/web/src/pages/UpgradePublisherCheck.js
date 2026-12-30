const modes = new Set(['default', 'nothing', 'missing index', 'deferrable primary key'])
const text = value => typeof value === 'string' && value.trim() !== ''

function validSamples(check) {
  const rows = check.rows ?? []
  if (!Array.isArray(rows) || rows.length !== Math.min(50, check.total)) return false
  const seen = new Set()
  for (const row of rows) {
    if (!text(row?.table) || seen.has(row.table)) return false
    seen.add(row.table)
    if (row.replica_identity === 'full') {
      if (!text(row.cause)) return false
    } else if (!modes.has(row.replica_identity) || row.cause !== undefined) return false
  }
  return true
}

// This page requests pg_upgrade. An older brief can predate the bounded table evidence.
export function publisherMatches({ method, replica_identity: check, blockers, checklist }) {
  if (method !== undefined && method !== 'pg_upgrade') return false
  if (check === undefined) return true
  if (check?.id !== 'U1' || !text(check.reason) || !Array.isArray(blockers?.items)) return false
  const { status, total, incomplete = false, sqlstate } = check
  if (!['pass', 'warn', 'unknown'].includes(status)) return false
  if (typeof incomplete !== 'boolean' || !Number.isSafeInteger(total) || total < 0) return false
  if ((status === 'warn') !== (total > 0) || !validSamples(check)) return false
  const gap = incomplete || status === 'unknown'
  const missing = blockers.unknown_checks ?? []
  if ((status === 'pass' && gap) || (sqlstate && !gap)) return false
  const clear = 'No replica identity issue found on the tables checked.'
  if ((status === 'pass') !== (check.reason.trim() === clear)) return false
  if (status !== 'pass') {
    if (!Array.isArray(checklist) || checklist[0]?.step !== 'resolve_blockers') return false
    if (!text(checklist[0].detail) || checklist[0].order !== 1) return false
  }
  if (!Array.isArray(missing) || gap !== missing.includes('U1')) return false
  if (gap && (blockers.state !== 'unknown' || blockers.summary === 'no blockers found')) {
    return false
  }
  return !blockers.items.some(item => item?.check === 'U1')
}

export const reviewPublisher = result =>
  ['warn', 'unknown'].includes(result.replica_identity?.status)

export function publisherStep(detail, check) {
  const stale = /(^|[.!?]\s+)no blockers found(?:[.;](?:\s+|$)|$)/i
  const prior = detail.replace(stale, '$1').trim()
  const next = check.incomplete || check.status === 'unknown'
    ? 'Verify the publisher checks on a copy before proceeding.'
    : 'Test the affected publisher writes on a copy before cutover.'
  return [prior, next].filter(Boolean).join(' ')
}
