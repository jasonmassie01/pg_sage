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
  if (row.object !== 'server' ||
      !['Verify lock capacity on a copy.',
        'Verify lock space with the planned server settings on a copy.'].includes(row.change)) {
    return false
  }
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

// A suffix alone also matches "Skip rehearsal" followed by the real reminder.
// Match both shorter formats and the full rehearsal produced by brief_plan.go.
const rehearsalTexts = [
  'Upgrade a copy and compare pg_column_compression on stored values.',
  'Upgrade a copy. Compare pg_column_compression on stored, non-NULL column values.',
  'Upgrade a copy. Rehearse each planned extension change, refresh statistics and compare ' +
    'your ten most used queries before proceeding. ' +
    'Compare pg_column_compression on stored, non-NULL column values. ' +
    'Check old values, INSERT ... SELECT copies and regenerated values. ' +
    'Copied values can retain their compression. A NULL result means uncompressed. ' +
    'Small values and EXTERNAL storage can explain it. For new input, check column overrides ' +
    'and run SHOW default_toast_compression in the writing session. ' +
    'PostgreSQL 19 defaults to lz4 when available, otherwise pglz.',
]

function validRehearsal(detail) {
  return rehearsalTexts.some(base => reminders.some(sentence => detail === base + ' ' + sentence))
}

// These three details can name real objects. Exclude only names and consumer
// labels in their corresponding inventory entries, leaving any instructions.
function inventoryPrefixes(result, i) {
  const items = section => Array.isArray(section?.items) ? section.items : []
  if (i === 1) return items(result.extension_path).map(item =>
    item?.extension + ' ' + item?.installed_version + ': ')
  if (i === 2) return items(result.collation_reindex).map(item =>
    item?.action + ' ' + item?.index)
  if (i === 3) return items(result.slot_plan).map(item =>
    item?.kind + ' ' + item?.name + ' (' + item?.consumer + '): ')
  return []
}

function namesLock(result, allowRehearsal) {
  const steps = result.checklist
  return Array.isArray(steps) && steps.some((step, i) => {
    if (text(step?.title) && step.title.includes(lockName)) return true
    if ((i === 4 && allowRehearsal) || !text(step?.detail)) return false
    let detail = step.detail
    if (!detail.includes(lockName)) return false
    for (const prefix of inventoryPrefixes(result, i)) {
      if (prefix.includes(lockName)) detail = detail.replace(prefix, '')
    }
    return detail.includes(lockName)
  })
}

// Verify the U6 part without assuming another check's total is a single number.
// U2, for example, can list both blocked and unverified extensions.
function resolutionMatches({ blockers, checklist, settings }) {
  const item = blockers.items.find(row => row?.check === 'U6')
  const partial = settings.status === 'unknown' || !!settings.incomplete
  let detail = checklist[0].detail
  if (blockers.state === 'unknown') {
    if (!text(blockers.reason) || !blockers.reason.startsWith('Verify ') ||
        !detail.startsWith(blockers.reason) ||
        /\bU6\b/.test(blockers.reason) !== partial) return false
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
const observation = row => !stored(row) && !startup(row)

// The bounded effective and file groups fit in the first 50. Only stored
// routines and defaults can run over. Preserve the full server total.
function physicalSettings(settings, rows, locks) {
  const stale = rows.some(inherited)
  if (stale && !settings.incomplete) return false
  const blocked = settings.status === 'block'
  if (blocked !== rows.some(stored)) return false
  if (!locks.length && !rows.some(observation)) return true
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
  const advisory = physical ? rows.filter(row =>
    row?.name === lockName || observation(row)).length : 0
  if (!consistentCheck(result, settings, 'U6', validRow, advisory)) return false
  if (namesLock(result, locks.length > 0)) return false
  if (!physical || !settings) return !locks.length
  if (!physicalSettings(settings, rows, locks) || !validSteps(checklist) ||
      !resolutionMatches(result)) return false
  if (!locks.length) return true
  return locks.every(lockSource) && new Set(locks.map(row => row.source)).size === locks.length &&
    validRehearsal(checklist[4].detail)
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
