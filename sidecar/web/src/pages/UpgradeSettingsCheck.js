import { publisherMatches, validPublisherRow } from './UpgradePublisherCheck'
import { validSteps } from './UpgradeHandoffCheck'
import { settingsStatus } from './upgradeSettings'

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
export const lockReview = 'Copying ' + lockName + ' unchanged to PostgreSQL 19 can halve ' +
  'shared lock capacity. Review the target setting and rehearse peak workloads on a copy.'

function lockSource(row) {
  if (row.object !== 'server' ||
      ![lockReview, 'Verify lock capacity on a copy.',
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
const rehearsal = 'Upgrade a copy. Rehearse each planned extension change, ' +
  'refresh statistics and compare your ten most used queries before proceeding. '
const compression = 'Compare pg_column_compression on stored, non-NULL column values. ' +
  'Check old values, INSERT ... SELECT copies and regenerated values. ' +
  'Copied values can retain their compression. A NULL result means uncompressed. ' +
  'Small values and EXTERNAL storage can explain it. For new input, check column overrides ' +
  'and run SHOW default_toast_compression in the writing session. ' +
  'PostgreSQL 19 defaults to lz4 when available, otherwise pglz.'
const rehearsalTexts = [
  'Upgrade a copy and compare pg_column_compression on stored values.',
  'Upgrade a copy. Compare pg_column_compression on stored, non-NULL column values.',
  rehearsal + compression,
  rehearsal + 'Time large queries on the copy and compare plans. ' +
    'Check whether JIT is available. PostgreSQL 19 defaults it to off. ' + compression +
    ' If you use cost delay, time parallel VACUUM on the copy. ' +
    'Workers now share the cost limit with the leader.',
]

const clusterReminder = 'Cluster-wide defaults can disappear during pg_upgrade. ' +
  'Compare them on the copy before cutover.'

function validRehearsal({ title, detail }, requested, cluster) {
  if (title !== 'Try the upgrade on a copy first') return false
  const suffix = cluster ? ' ' + clusterReminder : ''
  if (!requested) return rehearsalTexts.some(base => detail === base + suffix)
  return rehearsalTexts.some(base => reminders.some(text => detail === base + ' ' + text + suffix))
}

const includesLock = text => text.toLowerCase().includes(lockName)
const items = section => Array.isArray(section?.items) ? section.items : []

// Use the typed inventory to distinguish an object or comparison member
// from instructions. Never strip the whole step or an unmatched alias.
function inventoryNames(result, i) {
  if (i === 1) {
    const names = items(result.extension_path).map(item =>
      item.extension + ' ' + item.installed_version + ': ')
    const alias = result.target_database
    const section = result.extension_path
    const prefix = 'target_database ' + alias + ' runs PostgreSQL '
    if (text(alias) && section?.state === 'unknown' && text(section.reason) &&
        section.reason.startsWith(prefix)) {
      names.push('unknown: ' + prefix)
    }
    return names
  }
  if (i === 2) return items(result.collation_reindex).map(item =>
    item.action + ' ' + item.index)
  if (i === 3) return items(result.slot_plan).map(item =>
    item.kind + ' ' + item.name + ' (' + item.consumer + '): ')
  return []
}

function mentionedOutside(result, matches, position) {
  const steps = result.checklist
  return Array.isArray(steps) && steps.some((step, i) => {
    if (text(step?.title) && matches(step.title)) return true
    if (i === position || !text(step?.detail)) return false
    let detail = step.detail
    if (!matches(detail)) return false
    const names = inventoryNames(result, i).sort((a, b) => b.length - a.length)
    for (const name of names) {
      if (matches(name)) detail = detail.replace(name, '')
    }
    return matches(detail)
  })
}

const sourceReset = 'Reset the escape_string_warning default on the source database, ' +
  'even if it is on.'
const resetClaim = value => /\breset\s+(?:the\s+)?escape_string_warning\b/i.test(value)
const resetNote = 'removed in PostgreSQL 19. Reset the setting even when its value is on.'
const flags = [
  '0', '1', 'on', 'of', 'off', 'y', 'ye', 'yes', 'n', 'no',
  't', 'tr', 'tru', 'true', 'f', 'fa', 'fal', 'fals', 'false',
]

// The source name is the connected database. A fleet alias, role or
// unquoted observation of the current connection cannot stand in for it.
function supportsReset(result, rows, physical) {
  const { method, database, settings, checklist } = result
  if (!physical || method !== 'pg_upgrade' || !text(database) || database.includes('\0') ||
      settings?.status !== 'block' || checklist[0].title !== 'Resolve the blockers') return false
  const found = rows.filter(row =>
    row.source === 'database' && row.name === 'escape_string_warning')
  if (found.length !== 1) return false
  const { object, setting, change } = found[0]
  const quoted = '"' + database.replaceAll('"', '""') + '"'
  const same = object === quoted || (object === database && /^[a-z_][a-z0-9_]*$/.test(object))
  return same && change === resetNote && flags.includes(setting.trim().toLowerCase())
}

// Older checklists stop at the count. A new first step may add exactly
// one action to that same text when the live evidence supports it.
function matchesResolution(first, expected) {
  if (resetClaim(expected)) return false
  const suffix = expected.endsWith('.') ? ' ' : '. '
  return first === expected || first === expected + suffix + sourceReset
}

const record = item => item !== null && typeof item === 'object' && !Array.isArray(item)
const identifier = code => typeof code === 'string' &&
  /^(U[1-7]|pg19_objects|cluster_settings)$/.test(code)

function validInventory(result) {
  const steps = result.checklist ?? []
  if (!Array.isArray(steps) || !steps.every(record)) return false
  for (const section of [result.blockers, result.slot_plan, result.extension_path,
    result.collation_reindex]) {
    if (section?.items != null &&
        (!Array.isArray(section.items) || !section.items.every(record))) return false
  }
  const ext = result.extension_path
  if (ext?.state === 'known' && ext.total !== undefined && ext.total !== items(ext).length) {
    return false
  }
  const missing = result.blockers?.unknown_checks ?? []
  return Array.isArray(missing) && missing.every(identifier) &&
    new Set(missing).size === missing.length
}

// Match every action, including U2's two-part count. An unrelated reset or
// a different second action is not justified by a single correct U6 token.
function actionText(item, extensions) {
  let count = item.total
  if (item.check === 'pg19_objects') return item.title + ': ' + count + ' (pg19_objects)'
  if (item.check === 'cluster_settings') return item.title + ' (' + count + ')'
  if (item.check === 'U2') {
    const blocked = extensions.filter(row => row.blocker === true).length
    if (blocked && blocked < count) {
      count = blocked + ' blocked, ' + (count - blocked) + ' more to review'
    }
  }
  return item.check + ' ' + item.title + ' (' + count + ')'
}

function resolutionEvidence(result, detail, full = false) {
  if (full && result.blockers.state === 'unknown') detail = 'Checks incomplete. ' + detail
  const { pg19_objects: objects, cluster_settings: cluster, target_availability: provider } = result
  const missing = result.blockers.unknown_checks ?? []
  if (objects && (missing.includes('pg19_objects') || objects.totals?.database_oid > 0)) {
    detail = objects.reason + ' ' + detail
  } else if (objects?.status === 'block' && objects.totals?.btree_gist > 0) {
    detail = 'Before pg_upgrade copies the data, replace affected btree_gist network indexes. ' +
      'First test native inet_ops with your queries and constraints on a copy. ' +
      'REINDEX cannot change the operator class. ' + detail
  }
  const settings = result.settings
  const rows = settings?.rows ?? []
  if (full && settings?.status === 'warn' && rows.some(startup) &&
      !rows.some(row => row.name === lockName)) {
    detail = detail.replace(/\.$/, '') + '. ' + settings.reason
  }
  if (cluster && (cluster.status !== 'pass' || missing.includes('cluster_settings'))) {
    detail = detail.replace(/\.$/, '') + '. ' + cluster.reason
  }
  return provider ? detail + ' ' + provider : detail
}

function resolutionMatches(result) {
  const { blockers, checklist, settings, extension_path: extensions } = result
  const { items: rows, reason } = blockers
  const missing = blockers.unknown_checks ?? []
  if (!Array.isArray(rows) || rows.some(row => !identifier(row.check) || !text(row.title) ||
      !text(row.reason) || !Number.isSafeInteger(row.total) || row.total < 0)) return false
  if (new Set(rows.map(row => row.check)).size !== rows.length) return false
  const item = rows.find(row => row.check === 'U6')
  if (item && settings && item.title !== settings.title) return false
  const actions = rows.map(row => actionText(row, items(extensions)))
  const first = checklist[0].detail
  const matches = expected =>
    matchesResolution(first, resolutionEvidence(result, expected, true)) ||
    matchesResolution(first, resolutionEvidence(result, expected))
  if (blockers.state === 'known') {
    const expected = actions.join('; ') || 'no blockers found'
    return !missing.length && matches(expected)
  }
  if (blockers.state !== 'unknown' || !missing.length || !text(reason) ||
      !reason.startsWith('Verify ') || !reason.endsWith(' before upgrading.')) return false
  const codes = reason.match(/\bU[1-7]\b/g) ?? []
  if (codes.join(',') !== missing.filter(key => key.startsWith('U')).join(',')) return false
  if (missing.includes('cluster_settings') && !reason.includes('settings in other databases')) {
    return false
  }
  if (missing.includes('pg19_objects') && !reason.includes('PostgreSQL 19 object conflicts')) {
    return false
  }
  if (missing.includes('U6') && settings) {
    const clause = reason.slice(7, -' before upgrading.'.length).split(', ')
    if (!clause.some(term => term === 'U6' || term === 'U6 ' + settings.title)) return false
  }
  const expected = reason + (actions.length ? ' Resolve ' + actions.join(', ') + '.' : '')
  return matches(expected)
}

const defaults = ['role', 'database', 'role in database']
const inherited = row => (defaults.includes(row?.source) || row?.source === 'global') &&
  row.object === 'current connection'
const stored = row => row?.source === 'routine' ||
  (defaults.includes(row?.source) && !inherited(row))
const startup = row => ['configuration file', 'command line'].includes(row?.source)
const observation = row => !stored(row) && !startup(row)
const observedSources = [
  'client', 'session', 'environment variable', 'interactive', 'test',
]
const connectionAdvice = [
  'Check this session.',
  'Verify the startup options.',
  'Check the application settings for new connections before upgrading.',
]

const clusterDefault = row => row?.source === 'global' && row.object === 'all roles and databases'
const earlierNames = [
  'stats_temp_directory', 'force_parallel_mode', 'vacuum_defer_cleanup_age',
  'promote_trigger_file', 'old_snapshot_threshold', 'db_user_namespace',
]

function clusterEvidence({ name, change, setting }) {
  if (name === 'work_mem' || name === 'other cluster defaults') {
    return setting === '' &&
      change === 'Compare this default on the copy. Reapply it only if needed and supported.'
  }
  if (name === 'escape_string_warning' || name === 'io_workers') {
    const valid = name === 'io_workers' ? setting === '' : ['on', 'off'].includes(setting)
    return valid && change === 'PostgreSQL 19 removed this setting. Do not reapply it on the copy.'
  }
  if (name === 'standard_conforming_strings') {
    return setting === 'off' && change ===
      'PostgreSQL 19 requires this setting to be on. Test string literals on the copy.'
  }
  return earlierNames.includes(name) && setting === '' &&
    change === 'PostgreSQL 19 does not accept this name. Check the replacement on the copy.'
}

// Old effective observations used server. A failed catalog read now
// identifies the current connection. Neither implies a stored value.
function observedCluster(row) {
  if (row.object !== 'server' && !inherited(row)) return false
  if (row.name === 'escape_string_warning') return ['on', 'off'].includes(row.setting)
  if (row.name === 'standard_conforming_strings') return row.setting === 'off'
  return row.name === 'force_parallel_mode' && ['on', 'off', 'regress'].includes(row.setting)
}

function supportedSource(row) {
  if (row.source === 'global') {
    return clusterDefault(row) ? clusterEvidence(row) : observedCluster(row)
  }
  if (stored(row) || startup(row) || inherited(row)) return true
  if (!observedSources.includes(row.source) || row.object !== 'server') return false
  return !['client', 'session'].includes(row.source) || connectionAdvice.includes(row.change)
}

// The bounded effective and file groups fit in the first 50. Only stored
// routines and defaults can run over. Preserve the full server total.
function physicalSettings(settings, rows, locks) {
  const stale = rows.some(inherited)
  if (!rows.every(supportedSource) || (stale && !settings.incomplete)) return false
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
  const physical = (method === 'pg_upgrade' || method === undefined) && target?.major === 19 &&
    Number.isInteger(source?.major) && source.major >= 14 && source.major <= 18
  const advisory = physical ? rows.filter(row =>
    row?.name === lockName || observation(row)).length : 0
  if (!validInventory(result)) return false
  if (physical && settings?.status === 'warn' && rows.some(stored) &&
      (settings.title !== undefined || !settingsStatus(result).incomplete)) return false
  const hasLock = locks.length > 0
  if (mentionedOutside(result, includesLock, hasLock ? 4 : -1) ||
      mentionedOutside(result, resetClaim, 0)) return false
  const first = checklist?.[0]?.detail
  const reset = text(first) && resetClaim(first)
  // Historical evidence without a titled check is normalized by settingsStatus.
  // Never use it to justify a reset or a lock instruction in a checklist.
  if (settings !== undefined && settings?.title === undefined) {
    return !reset && !mentionedOutside(result, includesLock, -1)
  }
  if (settings !== undefined && !text(settings?.title)) return false
  if (!consistentCheck(result, settings, 'U6', validRow, advisory)) return false
  if (reset && !supportsReset(result, rows, physical)) return false
  if (!physical) return !hasLock
  // A summary alone can carry evidence but cannot authorize a reset or lock rehearsal.
  if (!reset && !hasLock && checklist?.length === 1 && checklist[0].step === 'resolve_blockers') {
    return !items(result.blockers).some(row => row.check === 'U6') || resolutionMatches(result)
  }
  if (!settings) {
    if (!items(result.blockers).some(row => row.check === 'U6')) return true
    return validSteps(checklist) && resolutionMatches(result)
  }
  if (hasLock && (method !== 'pg_upgrade' || !locks.every(lockSource) ||
      new Set(locks.map(row => row.source)).size !== locks.length)) return false
  const globals = rows.filter(clusterDefault)
  if (new Set(globals.map(row => row.name)).size !== globals.length) return false
  return physicalSettings(settings, rows, locks) && validSteps(checklist) &&
    resolutionMatches(result) && validRehearsal(checklist[4], hasLock, globals.length > 0)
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
  return tableSummaryMatches(result) &&
    consistentCheck(result, result.replica_identity, 'U1', validPublisherRow) &&
    publisherMatches(result)
}
