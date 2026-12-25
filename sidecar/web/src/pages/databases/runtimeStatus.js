import { formatTime } from '../../lib/time'
// Runtime state of one fleet database, as GET /api/v1/databases reports
// it, in the words the Fleet and Database pages show (fleet-06).

export const DASH = '—'

// RUNTIME_HEADERS are the column titles of RuntimeCells, in order.
export const RUNTIME_HEADERS = [
  'Connection', 'Issues', 'Health', 'Effective trust', 'Emergency stop',
  'LLM budget', 'Explore',
]

// joinRuntime pairs managed registrations with runtime rows: on
// database_id when both sides carry one above 0, otherwise on name. A
// same-named runtime row of another database id is never joined.
export function joinRuntime(managed, runtime) {
  const byID = new Map()
  const byName = new Map()
  for (const row of runtime) {
    if (row.database_id > 0) byID.set(row.database_id, row)
    byName.set(row.name, row)
  }
  const joined = new Map()
  for (const db of managed) {
    let row = db.id > 0 ? byID.get(db.id) : undefined
    if (!row && db.tier !== 'observe_only') {
      const named = byName.get(db.name)
      if (named && !(db.id > 0 && named.database_id > 0)) row = named
    }
    if (row) joined.set(db, row)
  }
  const used = new Set(joined.values())
  return {
    runtimeFor: db => joined.get(db),
    unjoined: runtime.filter(row => !used.has(row)),
  }
}

// connectionLabel is "connected", "disconnected" or "unknown" for a
// runtime row; without one it is "not running" when the runtime inventory
// was read, and "unknown" when it could not be.
export function connectionLabel(runtime, runtimeKnown = true, registration) {
  if (!runtime && registration?.enabled && registration.tier === 'observe_only') {
    return 'periodic visits'
  }
  if (!runtime) return runtimeKnown ? 'not running' : 'unknown'
  const { phase, step, steps } = runtime.status || {}
  if (phase === 'preparing') {
    return steps > 0 ? `preparing · ${step || 0} of ${steps}` : 'preparing'
  }
  if (phase === 'waiting') return 'waiting to retry'
  const connected = runtime.status?.connected
  if (connected === true) return 'connected'
  if (connected === false) return 'disconnected'
  return 'unknown'
}

// haLabel is the HA role and safe mode when the HA monitor knows them.
export function haLabel(status) {
  const parts = []
  if (status?.ha_role && status.ha_role !== 'unknown') parts.push(status.ha_role)
  if (status?.ha_safe_mode) parts.push('HA safe mode')
  return parts.join(' · ')
}

function count(value) {
  return Number.isSafeInteger(value) && value >= 0
}

export function knownCounts(status) {
  const open = status?.findings_open
  const critical = status?.findings_critical
  return count(open) && count(critical) && critical <= open
}

export function findingsLabel(status) {
  if (!knownCounts(status)) return DASH
  return `${status.findings_open} open · ${status.findings_critical} critical`
}

export function healthLabel(status) {
  const score = status?.health_score
  return count(score) && score <= 100 ? String(score) : DASH
}

export function healthReasons(status) {
  return Array.isArray(status?.health_reasons)
    ? status.health_reasons.filter(r => typeof r === 'string' && r) : []
}

// trustState is the effective trust and whether it overrides the
// registered level; with no registration there is nothing to override.
export function trustState(status, registered) {
  const level = status?.trust_level
  const known = level === 'advisory' || level === 'observation' || level === 'autonomous'
  const effective = known ? level : 'unknown'
  const override = Boolean(known && registered && effective !== registered)
  return { effective, override }
}

// formatRun is a local time, or "never" for a missing or Go zero time.
export function formatRun(value) {
  if (!value) return 'never'
  const date = new Date(value)
  if (Number.isNaN(date.getTime()) || date.getUTCFullYear() < 1971) return 'never'
  return formatTime(date)
}

export function stopLabel(runtime) {
  if (!runtime) return DASH
  if (runtime.emergency_stopped === false) return 'not stopped'
  if (runtime.emergency_stopped !== true) return 'unknown'
  const value = runtime.emergency_stopped_by
  const by = typeof value === 'string' && value.trim() ? value : 'an unknown actor'
  const at = runtime.emergency_stopped_at ? formatRun(runtime.emergency_stopped_at) : 'never'
  return at === 'never' ? `stopped by ${by}` : `stopped by ${by} at ${at}`
}

// budgetState is "used / allocation" and whether the share is spent, or a
// dash when no fleet budget covers the database.
export function budgetState(runtime) {
  const budget = runtime?.llm_budget
  if (!budget || !count(budget.allocation) || !count(budget.used)) {
    return { label: DASH, exhausted: false }
  }
  return {
    label: `${budget.used} / ${budget.allocation}`,
    exhausted: budget.used >= budget.allocation,
  }
}
