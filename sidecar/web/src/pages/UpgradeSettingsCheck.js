import { validSteps } from './UpgradeHandoffCheck'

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

// Accept only the rehearsal sentences in supported checklist formats.
// A name alone can also appear in a reset or a negated instruction.
const reminders = [
  'The old ' + lockName + ' value can leave less lock space than the PostgreSQL 19 default, ' +
    'so rehearse your peak workload on a copy.',
  'If retaining ' + lockName + ', test lock capacity under peak workload on the copy.',
  'With ' + lockName + ' in place, verify lock space on a copy at peak load.',
]

function validRehearsal(checklist) {
  if (!validSteps(checklist)) return false
  const detail = checklist[4].detail
  return reminders.some(sentence => detail.endsWith('. ' + sentence)) &&
    detail.split(lockName).length === 2
}

function namesLock(steps, allowRehearsal) {
  return Array.isArray(steps) && steps.some((step, i) =>
    (text(step?.title) && step.title.includes(lockName)) ||
    ((!allowRehearsal || i !== 4) && text(step?.detail) && step.detail.includes(lockName)))
}

// Verify the U6 part without assuming another check's total is a single number.
// U2, for example, can list both blocked and unverified extensions.
function resolutionMatches({ blockers, checklist, settings }) {
  const item = blockers.items.find(row => row?.check === 'U6')
  let detail = checklist[0].detail
  if (blockers.state === 'unknown') {
    if (!text(blockers.reason) || !blockers.reason.startsWith('Verify ') ||
        !detail.startsWith(blockers.reason) ||
        /\bU6\b/.test(blockers.reason) !== !!settings.incomplete) return false
    if (!blockers.items.length) return detail === blockers.reason
    const start = blockers.reason + ' Resolve '
    if (!detail.startsWith(start) || !detail.endsWith('.')) return false
    detail = detail.slice(start.length, -1)
  }
  if (!item) return !/\bU6\b/.test(detail)
  const action = 'U6 ' + settings.title + ' (' + item.total + ')'
  return item.title === settings.title && detail.split(/; |, /).includes(action) &&
    !/\bU6\b/.test(detail.replace(action, ''))
}

const defaults = ['role', 'database', 'role in database']
const inherited = row => defaults.includes(row?.source) && row.object === 'current connection'
const stored = row => row?.source === 'routine' ||
  (defaults.includes(row?.source) && !inherited(row))
const startup = row => ['configuration file', 'command line'].includes(row?.source)

// The bounded effective and file groups fit in the first 50. Only stored
// routines and defaults can run over. Preserve the full server total.
function physicalSettings(settings, rows, locks) {
  const stale = rows.some(inherited)
  if (stale && !settings.incomplete) return false
  const blocked = settings.status === 'block'
  if (blocked !== rows.some(stored)) return false
  if (!locks.length && !stale) return true
  if (blocked) {
    const mixed = rows.some(row => row.name !== lockName && startup(row))
    const expected = mixed ? 'Incompatible settings to review before upgrade' :
      'Stored settings to fix before restore'
    if (settings.title !== expected || settings.reason.includes(lockName)) return false
  }
  return true
}

export function consistentSettings(result) {
  const { settings, checklist, method, source, target } = result
  const rows = Array.isArray(settings?.rows) ? settings.rows : []
  const locks = rows.filter(row => row?.name === lockName)
  const physical = method === 'pg_upgrade' && target?.major === 19 &&
    Number.isInteger(source?.major) && source.major >= 14 && source.major <= 18
  const separate = locks.length || rows.some(inherited)
  const advisory = separate ? rows.filter(row =>
    row?.name === lockName || (!stored(row) && !startup(row))).length : 0
  if (!consistentCheck(result, settings, 'U6', validRow, advisory)) return false
  if (physical && settings && !physicalSettings(settings, rows, locks)) return false
  if (namesLock(checklist, locks.length > 0)) return false
  if (!locks.length) return true
  return physical && locks.every(lockSource) &&
    new Set(locks.map(row => row.source)).size === locks.length &&
    validRehearsal(checklist) && resolutionMatches(result)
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
