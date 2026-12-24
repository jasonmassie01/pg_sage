import { exactTime } from '../../lib/inboxActivity'

export function registrationID(id) {
  return typeof id === 'string' && /^[1-9]\d{0,9}$/.test(id) && Number(id) <= 2147483647
}

function discoveryID(id) {
  return typeof id === 'string' && /^[1-9]\d{0,18}$/.test(id) &&
    (id.length < 19 || id <= '9223372036854775807')
}

const statuses = new Set(['ok', 'never', 'stale', 'failed', 'unreachable', 'disabled',
  'identity_mismatch', 'unknown', 'full'])

function isRecord(row) {
  return row && typeof row === 'object' && !Array.isArray(row) &&
    Object.values(row).every(value => value === null || typeof value !== 'object')
}

function isVisit(row) {
  return isRecord(row) && registrationID(row.registration_id) &&
    typeof row.name === 'string' && row.name.trim() !== '' && typeof row.dbname === 'string' &&
    ['observe_only', 'full'].includes(row.tier) && typeof row.enabled === 'boolean' &&
    statuses.has(row.status) && (!row.discovery_id || discoveryID(row.discovery_id))
}

export function validCoverage(body, id) {
  const rows = body?.members
  if (exactTime(body?.as_of) === null || !Array.isArray(rows) || !rows.every(isVisit)) return false
  return !id || (rows.length === 1 && rows[0].registration_id === id && body.truncated === false)
}

export function validSources(body) {
  const rows = body?.discovered
  return Array.isArray(rows) && rows.every(row => row && typeof row.dbname === 'string' &&
    typeof row.source === 'string' && typeof row.status === 'string' &&
    isRecord({ ...row, tags: null })) &&
    Array.isArray(body.sources) && body.sources.every(isRecord)
}

const blocked = new Set(['disabled', 'identity_mismatch'])
const priority = { high: 3, review: 2, none: 0 }

function uniqueIndex(rows, key) {
  const seen = new Map()
  for (const row of rows) {
    const id = row[key]
    if (id) seen.set(id, seen.has(id) ? null : row)
  }
  return seen
}

function sameLink(member, row) {
  return row && member.discovery_id === row.id_text && Number(row.id_text) === row.id &&
    member.registration_id === row.database_id_text &&
    Number(row.database_id_text) === row.database_id &&
    member.discovery_status === row.status && member.source === row.source &&
    member.dbname === row.dbname
}

function visitRow(member, context) {
  const id = member.discovery_id
  const reg = member.registration_id
  const { links, registered, discovered, linkedSources, pinned } = context
  const row = discovered.get(id)
  const matched = sameLink(member, row) && linkedSources.get(reg) === row
  const conflict = registered.get(reg) !== member || blocked.has(member.status) ||
    !member.enabled || (id && (links.get(id) !== member || (!pinned && !matched))) ||
    (!id && (linkedSources.has(reg) || member.discovery_status))
  const allowed = !conflict && id && member.discovery_status === 'enrolled'
  const weight = Math.max(priority[member.urgency] || 0, conflict ? 1 : 0)
  return { member, row: matched ? row : null, conflict, weight,
    actions: allowed ? ['extend', 'adopt'] : [], id, reg }
}

function sourceRow(row, context) {
  const id = row.id_text
  const conflict = !discoveryID(id) || Number(id) !== row.id ||
    context.discovered.get(id) !== row || row.status === 'enrolled' || context.links.has(id)
  const candidate = row.status === 'candidate' && !row.database_id_text &&
    row.database_id == null && row.already_managed === false
  return { row, id, conflict, weight: conflict || row.last_error ? 1 : 0,
    actions: candidate && !conflict ? ['ignore'] : [] }
}

export function inventory(list, feed, pinned) {
  const sources = list?.discovered || []
  const members = feed?.members || []
  const context = {
    pinned, registered: uniqueIndex(members, 'registration_id'),
    links: uniqueIndex(members, 'discovery_id'), discovered: uniqueIndex(sources, 'id_text'),
    linkedSources: uniqueIndex(sources, 'database_id_text'),
  }
  const result = members.filter(m => pinned || m.tier === 'observe_only' || m.discovery_id)
    .map(member => visitRow(member, context))
  const combined = new Set(result.map(item => item.row))
  for (const row of sources) {
    if (!combined.has(row)) result.push(sourceRow(row, context))
  }
  return result.sort((a, b) => b.weight - a.weight)
}

export function matches({ member, row, id, reg }, query) {
  if (!query) return true
  const values = [member?.name, member?.dbname, member?.creator, member?.owner, member?.status,
    member?.set_name, member?.source, member?.discovery_status, row?.dbname, row?.owner, row?.host,
    row?.source, row?.status, id, reg]
  return values.some(v => typeof v === 'string' && v.toLowerCase().includes(query))
}
