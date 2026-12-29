const text = value => typeof value === 'string' && value.trim() !== ''

function validRow(row) {
  return text(row?.name) && text(row.source) && text(row.object) && text(row.change) &&
    typeof row.setting === 'string'
}

// Older briefs omitted the check. A newer one must tell the same story
// in the summary and the bounded details, especially before an all-clear.
function consistentCheck({ blockers, checklist }, check, id, valid, advice = 0) {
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
  return items.length === 1 && total > advice && items[0].total === total - advice &&
    items[0].reason === check.reason
}

const lockName = 'max_locks_per_transaction'

function lockSource(row) {
  if (row.object !== 'server') return false
  if (row.source === 'configuration file') return row.setting === ''
  return row.source === 'command line' && /^[1-9]\d*$/.test(row.setting)
}

export function consistentSettings(result) {
  const { settings, checklist, method, source, target } = result
  const rows = Array.isArray(settings?.rows) ? settings.rows : []
  const locks = rows.filter(row => row?.name === lockName)
  if (!consistentCheck(result, settings, 'U6', validRow, locks.length)) return false
  const steps = Array.isArray(checklist) ? checklist.filter(s => s?.step === 'rehearsal') : []
  const named = steps.filter(s => text(s.detail) && s.detail.includes(lockName))
  if (!locks.length) return named.length === 0
  if (method !== 'pg_upgrade' || target?.major !== 19 ||
      !Number.isInteger(source?.major) || source.major < 14 || source.major > 18) return false
  // Two origins can refer to the same valid server setting. Keep one
  // reminder in the saved steps and neither origin in the restore count.
  if (steps.length !== 1 || named.length !== 1 || named[0].detail.split(lockName).length !== 2 ||
      (settings.status === 'block' && settings.reason.includes(lockName))) return false
  return locks.every(lockSource) && new Set(locks.map(row => row.source)).size === locks.length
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
