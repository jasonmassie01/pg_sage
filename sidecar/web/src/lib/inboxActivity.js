import { ledgerGaps } from './inbox'

const dateRE = /^(\d{4}-\d\d-\d\d)T([01]\d|2[0-3]):[0-5]\d:[0-5]\d/
const zoneRE = /^(\.\d{1,9})?(Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/

// Date alone truncates microseconds and silently normalizes invalid calendar days.
export function exactTime(value) {
  if (typeof value !== 'string') return null
  const date = dateRE.exec(value)
  const suffix = zoneRE.exec(value.slice(19))
  if (!date || !suffix) return null
  const day = new Date(date[1])
  if (!Number.isFinite(day.valueOf()) || day.toISOString().slice(0, 10) !== date[1]) return null
  const seconds = Date.parse(value.slice(0, 19) + suffix[2])
  if (!Number.isFinite(seconds)) return null
  const nanos = (suffix[1] || '').slice(1).padEnd(9, '0')
  return BigInt(seconds) * 1000000n + BigInt(nanos)
}

export function visitResponse(data, db, now) {
  const scoped = db && db !== 'all'
  const unbound = data?.database === undefined && data?.scope_id === undefined
  const bound = scoped && data?.database === db && typeof data?.scope_id === 'string' &&
    /^[0-9a-f]{64}$/.test(data.scope_id)
  const value = data?.seen_at
  const valid = value === null || (exactTime(value) !== null && Date.parse(value) <= now)
  const failed = !valid || !(unbound || bound)
  return {
    ready: true, seenAt: failed ? null : value, failed,
    canMark: !failed && (!scoped || bound), scopeID: bound ? data.scope_id : undefined,
  }
}

const verdicts = new Set(['improved', 'no_change', 'regressed', 'pending',
  'expired', 'unverifiable', 'inconclusive'])
const states = new Set(['available', 'not_reversible', 'rolled_back', 'rolling_back',
  'rollback_failed', 'rollback_withheld', 'rollback_skipped'])

export function activityID(number, text, modern) {
  if (!modern && text === undefined && Number.isSafeInteger(number)) text = String(number)
  if (typeof text !== 'string' || !/^[1-9]\d{0,18}$/.test(text)) return null
  if (text.length === 19 && text > '9223372036854775807') return null
  return Number(text) === number ? text : null
}

const fields = ['what', 'why', 'action_type', 'origin', 'reason', 'measured_reason']

function validEvent(r, executed) {
  if (!['executed', 'verdict', 'recovery'].includes(r.activity_kind)) return false
  if (typeof r.rollback_candidate !== 'boolean' || typeof r.outstanding !== 'boolean') {
    return false
  }
  const when = exactTime(r.activity_at)
  if (when === null || when < executed) return false
  if (r.activity_kind === 'executed' && when !== executed) return false
  if (r.activity_kind === 'verdict' && exactTime(r.decided_at) !== when) return false
  for (const date of [r.decided_at, r.recovered_at]) {
    if (date != null && (exactTime(date) === null || exactTime(date) > when)) return false
  }
  return true
}

function normalized(r, database, modern) {
  if (!r || typeof r.database !== 'string' || !r.database.trim() || r.database === 'all') {
    return null
  }
  if (database && database !== 'all' && database !== r.database) return null
  if (fields.some(f => r[f] != null && typeof r[f] !== 'string')) return null
  if (!verdicts.has(r.verdict) || !states.has(r.rollback_state)) return null
  const executed = exactTime(r.executed_at)
  if (executed === null || (modern && !validEvent(r, executed))) return null
  const copy = { ...r }
  for (const f of ['action_id', 'plan_id', 'finding_id']) {
    const text = f + '_text'
    if (f !== 'action_id' && r[f] == null && r[text] == null) continue
    const id = activityID(r[f], r[text], modern)
    if (!id) return null
    copy[f] = copy[text] = id
  }
  return copy
}

function coverageOK(c, database, from, now) {
  if (!Number.isSafeInteger(c?.requested) || c.requested < 1) return false
  if (database && database !== 'all' && c.requested !== 1) return false
  if (c.read !== c.requested || c.missed !== false) return false
  const start = exactTime(c.from)
  const end = exactTime(c.through)
  if (start === null || end === null || Date.parse(c.through) > now) return false
  if (from && start !== exactTime(from)) return false
  return end >= start
}

function coverage(query, data, database, modern, win, from, now) {
  const gaps = ledgerGaps(data, win.from)
  const lists = Array.isArray(data.rows) && Array.isArray(data.errors)
  if (modern) {
    gaps.cut = data.truncated === true || data.outstanding_truncated === true
    gaps.partial = gaps.cut || gaps.failed.length > 0 ||
      !coverageOK(data.coverage, database, from, now) || data.partial !== false ||
      !Array.isArray(data.outstanding) || data.outstanding_truncated !== false
  }
  if (!lists || typeof data.truncated !== 'boolean' || query?.stale || query?.error ||
    query?.loading) gaps.partial = true
  if (gaps.partial && !gaps.failed.length && !gaps.cut) {
    gaps.reason = 'Activity coverage is incomplete. Refresh before closing this visit.'
  }
  return gaps
}

function inconsistent(gaps) {
  gaps.partial = true
  gaps.reason = 'An activity record could not be verified. Check the original ledger.'
}

function insideVisit(row, modern, win, from, gaps) {
  if (modern) {
    if (!from || exactTime(row.activity_at) > exactTime(from)) return true
    inconsistent(gaps)
    return false
  }
  // Execution-only responses cannot order a late verdict by its arrival time.
  // Keep evidence of unresolved harm visible without synthesizing a new event.
  const recent = Date.parse(row.executed_at) >= win.from
  const state = row.rollback_state
  if (state !== 'rolled_back' && (row.verdict === 'regressed' ||
    !['available', 'not_reversible'].includes(state))) {
    row.outstanding = true
    if (!recent) row.rollback_candidate = false
  }
  return recent
}

// A matching recovery row appears in both lists. Count it only once. On conflict
// preserve the unresolved warning, withhold controls and never write a receipt.
function collect(data, database, modern, win, from, gaps) {
  const changes = new Map()
  const outstanding = new Map()
  for (const list of ['rows', 'outstanding']) {
    if (!Array.isArray(data[list])) continue
    const primary = list === 'rows'
    for (const raw of data[list]) {
      const row = normalized(raw, database, modern)
      if (!row || (!primary && !row.outstanding)) {
        inconsistent(gaps)
        continue
      }
      const key = JSON.stringify([row.database, row.action_id])
      const recent = primary && insideVisit(row, modern, win, from, gaps)
      if (!recent && !row.outstanding) continue
      const prev = changes.get(key) || outstanding.get(key)
      if (prev && JSON.stringify(prev) === JSON.stringify(row)) continue
      if (prev) {
        inconsistent(gaps)
        if (!row.outstanding && prev.outstanding) continue
        changes.delete(key)
        outstanding.delete(key)
      }
      if (recent) changes.set(key, row)
      if (!primary || row.outstanding) outstanding.set(key, row)
    }
  }
  return { changes: [...changes.values()], outstanding: [...outstanding.values()] }
}

export function activityView(query, database, win, from, now) {
  const data = query?.data || {}
  const modern = ['coverage', 'partial', 'outstanding', 'outstanding_truncated']
    .some(name => Object.hasOwn(data, name)) ||
    (Array.isArray(data.rows) && data.rows.some(r => r?.activity_kind != null))
  const gaps = coverage(query, data, database, modern, win, from, now)
  const result = collect(data, database, modern, win, from, gaps)
  const through = data.coverage?.through
  const advancing = modern && !gaps.partial && (!from || exactTime(through) > exactTime(from))
  return { ...result, gaps, cursor: advancing ? through : null }
}
