import { activityID, exactTime } from '../../lib/inboxActivity'

const text = value => typeof value === 'string' && value.trim() !== ''
const optional = value => value == null || typeof value === 'string'
const count = value => Number.isSafeInteger(value) && value >= 0

function ensure(ok) {
  if (!ok) throw new Error('Could not confirm agent activity')
}

function validSources({ roles, sessions, statements, attribution }) {
  return Array.isArray(roles) && roles.length > 0 && roles.every(text)
    && Array.isArray(sessions) && sessions.every(s => count(s?.pid) && s.pid > 0
      && roles.includes(s.role) && optional(s.state)
      && (s.query_start == null || exactTime(s.query_start) !== null))
    && Array.isArray(statements) && statements.every(s => text(s?.query_id)
      && roles.includes(s.role) && typeof s.query === 'string'
      && count(s.calls) && count(s.rows))
    && typeof attribution?.complete === 'boolean' && typeof attribution.dropped === 'boolean'
    && optional(attribution.reason)
}

// PostgreSQL orders audit entries by time and then ID. A larger ID alone can
// belong to an older event. Keep sub-millisecond times and decimal IDs intact.
function auditRows(item, range, previous = []) {
  let last = previous.at(-1)
  const ids = new Set(previous.map(q => q.id_text))
  ensure(Array.isArray(item.queries))
  const page = item.queries.map(q => {
    const id = activityID(q?.id, q?.id_text, false)
    const stamp = exactTime(q?.at)
    ensure(id && !ids.has(id) && stamp !== null && ['execute', 'blocked'].includes(q.verdict))
    ensure(!range || (stamp >= range.from && stamp < range.to))
    ensure(!last || stamp < last.stamp
      || (stamp === last.stamp && BigInt(id) < BigInt(last.id_text)))
    ensure([q.task_id, q.reason, q.step].every(optional))
    ensure(q.row_count == null || count(q.row_count))
    ids.add(id)
    last = { ...q, stamp, id_text: id }
    return last
  })
  const cursor = item.next_cursor || ''
  ensure(!cursor || (page.length && cursor === last.id_text))
  return { rows: [...previous, ...page], cursor }
}

function bounds(data) {
  if (data.from == null && data.to == null) return null
  const from = exactTime(data.from)
  const to = exactTime(data.to)
  ensure(from !== null && to !== null && from < to)
  return { from, to }
}

function activityItem(item, range) {
  ensure(text(item?.database) && validSources(item))
  ensure(item.database_id == null || text(item.database_id))
  const { rows, cursor } = auditRows(item, range)
  return { ...item, rows, cursor }
}

export function agentSnapshot(data, id) {
  ensure(data?.principal_id === id && Array.isArray(data.items))
  const range = bounds(data)
  const seen = new Set()
  function note(name) {
    ensure(text(name) && !seen.has(name))
    seen.add(name)
  }
  const items = data.items.map(item => {
    note(item?.database)
    return activityItem(item, range)
  })
  ensure(data.gaps === undefined || Array.isArray(data.gaps))
  const gaps = data.gaps || []
  for (const gap of gaps) {
    note(gap?.database)
    ensure(['unavailable', 'unbound'].includes(gap.reason))
  }
  const confirmed = !!range && !!data.gaps
  return { items, gaps, seen, confirmed, range, from: data.from, to: data.to, id }
}

export function appendAudit(data, snapshot, item, previous) {
  ensure(item.database_id && snapshot.range && data?.principal_id === snapshot.id)
  ensure(data.from === snapshot.from && data.to === snapshot.to)
  ensure(Array.isArray(data.items) && data.items.length === 1)
  const next = data.items[0]
  ensure(next?.database === item.database && next.database_id === item.database_id)
  ensure(next.queries?.length && !data.gaps?.length)
  return auditRows(next, snapshot.range, previous.rows)
}

export function auditVerdict(q) {
  if (q.verdict === 'blocked') return 'Blocked'
  return q.reason ? 'Failed' : 'Completed'
}

export function summarizeActivity(snapshot, names) {
  const gaps = [...snapshot.gaps]
  for (const database of names) {
    if (text(database) && !snapshot.seen.has(database)) gaps.push({ database, reason: 'missing' })
  }
  let latest = null
  let live = 0
  let lost = 0
  for (const item of snapshot.items) {
    live += item.sessions.length
    if (!item.attribution.complete || item.attribution.dropped) lost++
    const q = item.rows[0]
    if (q && (!latest || q.stamp > latest.q.stamp)) latest = { item, q }
  }
  return { latest, live, lost, gaps }
}
