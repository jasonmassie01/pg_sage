const text = value => typeof value === 'string' && value.trim() !== ''

function validRow(row) {
  return text(row?.name) && text(row.source) && text(row.object) && text(row.change) &&
    typeof row.setting === 'string'
}

// Older briefs omitted the check. A newer one must tell the same story
// in the summary and the bounded details, especially before an all-clear.
function consistentCheck({ blockers, checklist }, check, id, valid) {
  if (check === undefined) return true
  if (check?.id !== id || !text(check.reason)) return false
  const { status, total, incomplete = false, sqlstate, rows } = check
  if (typeof incomplete !== 'boolean' || !Number.isSafeInteger(total) || total < 0) return false
  if (!['pass', 'warn', 'block', 'unknown'].includes(status)) return false
  const sample = rows ?? []
  if (!Array.isArray(sample) || sample.length !== Math.min(total, 50) ||
      !sample.every(valid)) return false
  if ((status === 'warn' || status === 'block') !== (total > 0)) return false
  const gap = incomplete || status === 'unknown'
  if ((status === 'pass' && gap) || (sqlstate && !gap)) return false
  const missing = blockers?.unknown_checks ?? []
  if (!Array.isArray(missing) || !Array.isArray(blockers?.items)) return false
  if (missing.includes(id) !== gap || (gap && blockers.state !== 'unknown')) return false
  const items = blockers.items.filter(item => item?.check === id)
  if (gap || items.length) {
    const clear = 'no blockers found'
    if (blockers.summary === clear || (Array.isArray(checklist) && checklist.some(
      step => step?.step === 'resolve_blockers' && step.detail === clear,
    ))) return false
  }
  if (status !== 'block') return items.length === 0
  return items.length === 1 && items[0].total === total && items[0].reason === check.reason
}

export function consistentSettings(result) {
  return consistentCheck(result, result.settings, 'U6', validRow)
}

function validTable(row) {
  if (!text(row?.table)) return false
  if (row.replica_identity === 'full') return text(row.cause)
  return ['default', 'nothing'].includes(row.replica_identity)
}

// The first step lists check IDs, even on older plans without table details.
// Treat U1 as a whole word so another check such as U10 cannot match.
function tableSummaryMatches({ blockers, checklist }) {
  const blocked = Array.isArray(blockers?.items) &&
    blockers.items.some(item => item?.check === 'U1')
  const unresolved = Array.isArray(blockers?.unknown_checks) &&
    blockers.unknown_checks.includes('U1')
  const risk = blocked || unresolved
  if (risk && blockers.summary === 'no blockers found') return false
  if (!Array.isArray(checklist)) return !checklist
  return checklist.every(step => {
    if (step?.step !== 'resolve_blockers') return true
    if (!text(step.detail)) return false
    return risk ? step.detail !== 'no blockers found' : !/\bU1\b/.test(step.detail)
  })
}

export function consistentTables(result) {
  const check = result.replica_identity
  if (!tableSummaryMatches(result)) return false
  if (!consistentCheck(result, check, 'U1', validTable)) return false
  if (!check?.total) return true
  const names = new Set(check.rows.map(row => row.table))
  if (names.size !== check.rows.length) return false
  const inPlace = !result.method || result.method === 'pg_upgrade'
  return check.status === (inPlace ? 'warn' : 'block')
}
