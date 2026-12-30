const settingNames = new Set([
  'standard_conforming_strings', 'escape_string_warning', 'io_workers',
  'stats_temp_directory', 'force_parallel_mode', 'vacuum_defer_cleanup_age',
  'promote_trigger_file', 'old_snapshot_threshold', 'db_user_namespace',
])

// Only display the grouped settings. A broken sample must not hide a confirmed blocker.
function groupedDefaults(data) {
  const groups = data?.rows
  if (!Array.isArray(groups) || groups.length > settingNames.size) return []
  const names = new Set()
  let total = 0
  for (const row of groups) {
    if (!settingNames.has(row?.name) || names.has(row.name) ||
      !Number.isSafeInteger(row.count) || row.count < 1) return []
    names.add(row.name)
    total += row.count
  }
  return Number.isSafeInteger(total) && total === data.total ? groups : []
}

function routineCoverage(data) {
  const required = data.databases_required
  const checked = data.databases_checked_for_routines
  if (required === null) {
    return 'Could not count the databases. Check routine settings in every database.'
  }
  if (!Number.isSafeInteger(required) || required < 1 || ![0, 1].includes(checked)) {
    return 'Check routine settings in every database.'
  }
  const unit = required === 1 ? 'database' : 'databases'
  const count = `Routine settings checked in ${checked} of ${required} ${unit}.`
  if (checked === 0) return count + ' Check routine settings in every database.'
  if (required === 1) return count
  if (required === 2) return count + ' Check the other database before upgrading.'
  return count + ` Check the other ${required - checked} before upgrading.`
}

// The live read can inspect routines in the connected database only. A comparison
// database describes the destination, so it can never provide missing source evidence.
function completePass(data) {
  return data?.status === 'pass' && data.incomplete === false &&
    (data.sqlstate === undefined || data.sqlstate === '') &&
    data.defaults_complete === true && data.databases_required === 1 &&
    data.databases_checked_for_routines === 1 && data.total === 0 &&
    Array.isArray(data.rows) && data.rows.length === 0 &&
    typeof data.reason === 'string' && data.reason.trim().length > 0
}

export function clusterStatus(result) {
  const { source, target, method, cluster_settings: data, blockers } = result
  if (target.major !== 19 || ['blue_green', 'logical'].includes(method)) return null
  const expected = source.major >= 14 && source.major <= 18 &&
    [undefined, '', 'pg_upgrade'].includes(method)
  const listed = Array.isArray(blockers?.items) &&
    blockers.items.some(b => b?.check === 'cluster_settings')
  const missing = Array.isArray(blockers?.unknown_checks) &&
    blockers.unknown_checks.includes('cluster_settings')
  const blocked = listed || data?.status === 'block'
  const pass = expected && !blocked && !missing && completePass(data)
  const partial = expected && ['block', 'unknown'].includes(data?.status)
  const groups = groupedDefaults(data)
  const objects = result.pg19_objects
  // The two shared reads were added separately. A saved block can also predate OID checks.
  const databaseStates = expected && (!objects || objects.status === 'pass') &&
    objects?.database_state_checked !== true
  const databaseOID = expected && objects?.database_oid_checked !== true
  return {
    blocked, pass, groups, databaseStates, databaseOID, recheck: databaseStates || databaseOID,
    confirmedTotal: data?.status === 'block' && groups.length > 0 ? data.total : null,
    routines: pass || partial ? routineCoverage(data) : '',
    checkDefaults: partial && data.defaults_complete !== true,
  }
}
