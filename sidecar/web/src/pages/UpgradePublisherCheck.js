const modes = new Set(['default', 'nothing', 'missing index', 'deferrable primary key'])
const text = value => typeof value === 'string' && value.trim() !== ''
const passed = new Set([
  'No replica identity issue found on the tables checked.',
  'every replicated table has a replica identity logical replication can use',
])

export function validPublisherRow(row) {
  if (!text(row?.table)) return false
  if (row.replica_identity === 'full') return text(row.cause)
  return modes.has(row.replica_identity) && row.cause === undefined
}

// The bounded sample has already matched the U1 counts and the list of blockers.
export function publisherMatches({ method, replica_identity: check, checklist }) {
  if (!check) return true
  if ((check.status === 'pass') !== passed.has(check.reason.trim())) return false
  if (check.status === 'pass') return true
  if (!Array.isArray(checklist) || checklist[0]?.step !== 'resolve_blockers') return false
  if (!text(checklist[0].detail) || checklist[0].order !== 1) return false
  if (!check.total) return true
  const names = new Set(check.rows.map(row => row.table))
  if (names.size !== check.rows.length) return false
  const inPlace = !method || method === 'pg_upgrade'
  return check.status === (inPlace ? 'warn' : 'block')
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
