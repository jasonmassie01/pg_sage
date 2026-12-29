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
  return text(row?.table) && ['default', 'nothing'].includes(row.replica_identity)
}

export function consistentTables(result) {
  const check = result.replica_identity
  if (!consistentCheck(result, check, 'U1', validTable)) return false
  if (!check?.total) return true
  const inPlace = !result.method || result.method === 'pg_upgrade'
  return check.status === (inPlace ? 'warn' : 'block')
}
