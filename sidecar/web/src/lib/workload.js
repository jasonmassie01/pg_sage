// workload.js: helpers of the workload explorer pages (market-01).

import { exactQueryID } from './explain'

// stackSeries returns, per class, each sample's [lower, upper] bounds.
export function stackSeries(series, classes) {
  const base = series.map(() => 0)
  return classes.map(cls => {
    const points = series.map((s, i) => {
      const lower = base[i]
      base[i] = lower + (s.by_class?.[cls] || 0)
      return [lower, base[i]]
    })
    return { cls, points }
  })
}

// Keep legacy names intact through URL encoding. The server checks the
// registry. A missing, ambiguous or lossy name must never inherit the picker.
function queryDatabase(name) {
  if (typeof name !== 'string' || !name.trim() || name.length > 63) return null
  if (['all', '.', '..'].includes(name)) return null
  if (Array.from(name).some(ch => ch.charCodeAt(0) < 32 || ch === '\u007f')) return null
  if (/[\ufffd\ud800-\udfff]/u.test(name)) return null
  return name
}

export function queryDetailHref(id, database) {
  const queryid = exactQueryID(id)
  if (!queryid || !queryDatabase(database)) return null
  return '#/query?' + new URLSearchParams({ queryid, database })
}

// Only a route without a database parameter may use the current picker.
export function queryDetailParams(route, database) {
  const hash = String(route || '')
  const raw = hash.includes('?') ? hash.slice(hash.indexOf('?') + 1) : ''
  const params = new URLSearchParams(raw)
  const names = params.getAll('database')
  const ids = params.getAll('queryid')
  const db = queryDatabase(names.length ? names[0] : database)
  const malformed = /%(?![\da-f]{2})/i.test(raw)
  if (names.length > 1 || (names.length && !db) || params.has('db') || malformed) {
    return { queryid: null, database: null, invalidScope: true }
  }
  return { queryid: ids.length === 1 ? exactQueryID(ids[0]) || null : null, database: db }
}

// A bare query can be opened by choosing its first database. Once bound,
// changing scope returns to Workload. Each query ID belongs to one database.
export function queryScopeHash(route, current, target, tag) {
  const { queryid, database } = queryDetailParams(route, null)
  if (queryid && !database && current === 'all' && !tag) {
    const href = queryDetailHref(queryid, target)
    if (href) return href
  }
  if (tag) return '#/queries?' + new URLSearchParams({ tag })
  if (!queryDatabase(target)) return '#/queries'
  return '#/queries?' + new URLSearchParams({ database: target })
}
