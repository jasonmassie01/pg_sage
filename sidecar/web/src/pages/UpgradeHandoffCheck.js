const scope = [
  'requested_database', 'database', 'current_major', 'newest_major', 'method', 'target_database',
]
const summary = [...scope, 'revisions', 'more']
const revision = ['id', 'stored_at', 'source_major', 'target_major', 'hash']
const fields = ['order', 'step', 'title', 'detail', 'owner']
const steps = [
  'resolve_blockers', 'extension_path', 'reindex_plan', 'slot_plan',
  'rehearsal', 'cutover', 'post_upgrade',
]
const maxID = '9223372036854775807'
const text = value => typeof value === 'string' && value.trim() !== ''
const version = value => Number.isInteger(value) && value >= 14 && value <= 19

function exact(value, keys) {
  return value !== null && typeof value === 'object' && !Array.isArray(value) &&
    Object.keys(value).length === keys.length && keys.every(key => Object.hasOwn(value, key))
}

// Date can normalize impossible days, and drops fractions smaller than a millisecond.
// Round-trip whole seconds, then sort the original fractions at nanosecond precision.
function savedTime(value) {
  if (typeof value !== 'string') return null
  const match = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z$/.exec(value)
  if (!match) return null
  const date = new Date(match[1] + 'Z')
  if (!Number.isFinite(date.getTime()) || date.toISOString().slice(0, 19) !== match[1]) {
    return null
  }
  return match[1] + (match[2] || '').padEnd(9, '0')
}

function validRevision(item, current) {
  return exact(item, revision) && typeof item.id === 'string' &&
    /^[1-9]\d{0,18}$/.test(item.id) && item.id.padStart(19, '0') <= maxID &&
    typeof item.hash === 'string' && /^[0-9a-f]{64}$/.test(item.hash) &&
    version(item.source_major) && item.source_major < current && item.target_major === current
}

function validList({ revisions, more, current_major }) {
  if (!Array.isArray(revisions) || revisions.length > 10 ||
      typeof more !== 'boolean' || (more && revisions.length !== 10)) return false
  const ids = new Set()
  let previous
  for (const item of revisions) {
    if (!validRevision(item, current_major) || ids.has(item.id)) return false
    ids.add(item.id)
    const time = savedTime(item.stored_at)
    if (!time) return false
    // The API breaks ties by descending bigint id. Never round it through Number.
    const key = time + item.id.padStart(19, '0')
    if (previous && key >= previous) return false
    previous = key
  }
  return true
}

function validOwner({ step, owner, title }, items) {
  if (step === 'post_upgrade') return owner === 'pg_sage' || owner === 'operator'
  if (step === 'reindex_plan' && owner === 'operator') {
    return title === 'Check stored search data and plan index rebuilds' &&
      text(items[6]?.detail) &&
      items[6].detail.endsWith('Repeat the text and index checks from step 3 after cutover.')
  }
  return owner === (step === 'reindex_plan' ? 'pg_sage' : 'operator')
}

export function validSteps(items) {
  return Array.isArray(items) && items.length === steps.length &&
    items.every((item, i) => exact(item, fields) && item.order === i + 1 &&
      item.step === steps[i] && validOwner(item, items) &&
      text(item.title) && text(item.detail)) &&
    new TextEncoder().encode(JSON.stringify(items)).length <= 128 * 1024
}

// An old tab may point to a different database now. Bind details to the freshly
// read list on this connection, never to an old readiness report or an id alone.
export function validHandoff(data, alias, { method, target }, selected) {
  if (!exact(data, selected ? [...summary, 'checklist'] : summary) ||
      data.requested_database !== alias || data.method !== method ||
      data.target_database !== target || !text(data.database) ||
      !version(data.current_major) || !version(data.newest_major) ||
      data.current_major > data.newest_major || !validList(data)) return false
  if (!selected) return true
  return data.revisions.length === 1 && !data.more &&
    scope.every(key => data[key] === selected.list[key]) &&
    revision.every(key => data.revisions[0][key] === selected.item[key]) &&
    validSteps(data.checklist)
}
