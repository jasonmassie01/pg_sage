const text = value => typeof value === 'string' ? value : ''

function setting(row) {
  if (!text(row?.name).trim()) return null
  return {
    name: row.name, source: text(row.source), setting: text(row.setting),
    object: text(row.object), change: text(row.change),
  }
}

function consistent(data, rows) {
  // Accept the legacy status-only pass. Structured reports need counts and rows.
  if (data.status === 'pass' && Object.keys(data).length === 1) return true
  if (!Number.isSafeInteger(data.total) || !Array.isArray(data.rows) ||
    data.rows.length !== rows.length || rows.some(row => !row.source.trim())) return false
  if (data.status === 'pass') return data.total === 0 && rows.length === 0
  return ['warn', 'block'].includes(data.status) && data.total > 0 &&
    rows.length === Math.min(50, data.total)
}

// Use the same verdict in the summary, evidence list and saved checklist.
export function settingsStatus({ settings, blockers }) {
  const data = settings ?? {}
  const rows = Array.isArray(data.rows) ? data.rows.map(setting).filter(Boolean) : []
  const blocked = data.status === 'block'
  const conflict = Array.isArray(blockers?.items) && blockers.items.some(b =>
    b?.check === 'U6' && (!blocked || (b.total !== undefined && b.total !== data.total)))
  const missing = Array.isArray(blockers?.unknown_checks) && blockers.unknown_checks.includes('U6')
  const valid = consistent(data, rows)
  const incomplete = missing || conflict || !valid || ![undefined, 'U6'].includes(data.id) ||
    ![undefined, false].includes(data.incomplete) || ![undefined, ''].includes(data.sqlstate) ||
    (data.reason !== undefined && !text(data.reason).trim())
  // Keep actual warnings and read failures, never the prose of a rejected pass.
  const warning = data.status === 'warn' && (valid || data.incomplete || data.total === undefined)
  const explain = blocked || data.status === 'unknown' || warning
  return {
    status: incomplete && !blocked ? 'unknown' : data.status,
    incomplete, rows, sqlstate: data.sqlstate,
    total: Number.isSafeInteger(data.total) && data.total >= rows.length ? data.total : null,
    reason: explain ? text(data.reason) : '',
  }
}
