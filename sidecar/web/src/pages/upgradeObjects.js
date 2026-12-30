const key = 'pg19_objects'
const kinds = {
  cast: 'UUID and bytea casts',
  btree_gist: 'btree_gist network indexes',
  encoding: 'MULE_INTERNAL databases',
  database: 'Line breaks in database names',
  database_state: 'Database connection state',
  database_oid: 'Database OID conflict',
  tablespace: 'Line breaks in tablespace names',
}
const failures = {
  database_state: 'Could not check database connection state.',
  database_oid: 'Could not check for a conflict with the target postgres database at OID 5.',
}
const sampleLimit = 50
const isCount = n => Number.isSafeInteger(n) && n >= 0
const hasText = value => typeof value === 'string' && value.trim().length > 0

// Keep Go's quoted spelling, including escaped quotes and line breaks, on one line.
const goEscape = /\\(?:[abfnrtv"\\]|x[\da-f]{2}|u[\da-f]{4}|U[\da-f]{8})/g
const quotedName = /^"[^"\\\p{C}\p{Zl}\p{Zp}]+"$/u

function objectLabel({ kind, object: value, oid }) {
  if (!hasText(value)) return null
  if (kind === 'cast' || kind === 'btree_gist') {
    return value.replaceAll('\n', '\\n').replaceAll('\r', '\\r')
  }
  if (kind === 'database_oid') {
    if (oid !== '5' || value === '"postgres"' || !quotedName.test(value.replace(goEscape, '_'))) {
      return null
    }
    return `${value} · OID 5`
  }
  // Other shared catalog samples supply only numeric identifiers.
  if (!/^[1-9]\d{0,9}$/.test(value) || Number(value) > 4294967295) return null
  return `${kind === 'tablespace' ? 'Tablespace' : 'Database'} OID ${value}`
}

function validTotals(totals, total) {
  if (!isCount(total) || !totals || typeof totals !== 'object' || Array.isArray(totals)) {
    return false
  }
  let sum = 0
  for (const [kind, count] of Object.entries(totals)) {
    if (!Object.hasOwn(kinds, kind) || !isCount(count)) return false
    if (kind === 'database_oid' && count > 1) return false
    sum += count
  }
  return sum === total
}

// Keep valid rows visible even if a different row or the aggregate is incomplete.
function sample({ rows, totals = {}, total }, savedTotal) {
  const values = Array.isArray(rows) ? rows.slice(0, sampleLimit) : []
  const counted = validTotals(totals, total)
  const groups = []
  let shown = 0
  let consistent = counted && Array.isArray(rows) && rows.length <= sampleLimit
  for (const [kind, label] of Object.entries(kinds)) {
    const names = values.filter(row => row?.kind === kind).map(objectLabel).filter(Boolean)
    const count = counted ? totals[kind] || 0 : 0
    if (!names.length && !count) continue
    if (names.length > count) consistent = false
    groups.push({ label, names, count: names.length <= count ? count : null })
    shown += names.length
  }
  const complete = consistent && shown === Math.min(total, sampleLimit) && shown === rows.length
  const reported = [total, savedTotal].find(n => isCount(n) && n > 0 && n >= shown)
  return { groups, shown, total: reported, complete }
}

// A saved check can pair a newer status with an older success message.
function explanation(detail) {
  if (!hasText(detail)) return ''
  // Only filter prose. Quoted database names can contain a check key or a pass sentence.
  const parts = detail.split(/("(?:[^"\\]|\\.)*")/)
  for (let i = 0; i < parts.length; i += 2) {
    if (/no conflicting|no blockers|nothing found that blocks/i.test(parts[i])) return ''
    parts[i] = parts[i].replaceAll(key, 'PostgreSQL 19 objects')
  }
  // The evidence section already explains which checks to repeat in each database.
  return parts.join('').replace(/ Check casts and network keys in each database\.$/, '')
}

export function objectStatus({ pg19_objects: data, blockers }) {
  const item = Array.isArray(blockers?.items) && blockers.items.find(b => b?.check === key)
  const missing = Array.isArray(blockers?.unknown_checks) && blockers.unknown_checks.includes(key)
  if (data === undefined && !item && !missing) return null

  const evidence = sample(data || {}, item?.total)
  // Older briefs can retain the producer's failed-read sentence alongside a pass.
  const failedRead = data?.status === 'pass' && hasText(data.reason) && Object.keys(kinds)
    .map(kind => failures[kind] || `Could not check ${kind} conflicts.`)
    .filter(sentence => data.reason.includes(sentence)).join(' ')
  const complete = evidence.complete && data?.id === key && hasText(data.title) &&
    hasText(data.reason) && !missing && [undefined, false].includes(data.incomplete) &&
    [undefined, ''].includes(data.sqlstate)
  const pass = complete && data.status === 'pass' && data.total === 0 && !item && !failedRead
  const blocked = data?.status === 'block' || Boolean(item)
  const confirmed = complete && data.status === 'block' && data.total > 0 &&
    (!item || item.total === undefined || item.total === data.total)
  const reason = (data?.status === 'block' && explanation(data.reason)) ||
    explanation(item?.reason) || 'Review the affected objects before upgrading.'
  const gap = failedRead || (data?.status === 'unknown' && explanation(data.reason))
  const oidFailure = (blocked && reason.includes(failures.database_oid)) ||
    (gap && gap.includes(failures.database_oid))

  return {
    ...evidence, pass, blocked, incomplete: !pass && !confirmed, reason, oidFailure,
    gap: gap && (!blocked || gap !== reason) ? gap : '',
  }
}
