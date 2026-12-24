import { MODES, modeSentence } from '../../lib/autonomy'

// The server's mode bounds what a class may do. An earned level alone
// cannot establish permission, or how many actual changes are waiting.
const classNames = new Map([
  ['vacuum', 'Clean up old row versions'],
  ['analyze', 'Refresh query planner statistics'],
  ['freeze', 'Protect against transaction ID wraparound'],
  ['index_create', 'Create an index'],
  ['index_drop', 'Drop an index'],
  ['index_replace', 'Replace an index'],
  ['reindex', 'Rebuild an index'],
  ['retention', 'Apply data retention rules'],
  ['config_guc', 'Change a PostgreSQL setting'],
  ['backend_cancel', 'Cancel a running query'],
  ['backend_terminate', 'End a database session'],
  ['autovacuum_tuning', 'Tune automatic vacuuming'],
  ['wal_bound', 'Limit retained write-ahead logs'],
  ['slot_drop', 'Drop a replication slot'],
  ['query_hint', 'Guide the query planner'],
])

export const classTitle = row => classNames.get(row.class) ||
  String(row.class || 'Unknown class').replaceAll('_', ' ')

export function reportedMode(row) {
  return MODES.includes(row.mode) ? row.mode : 'unknown'
}

export function limitation(row) {
  if (row.major_cap) return 'PostgreSQL upgrade'
  if (row.downgrades?.length) return 'Safety limit'
  const levels = ['L0', 'L1', 'L2', 'L3']
  const effective = levels.indexOf(row.effective)
  if (effective >= 0 && effective < levels.indexOf(row.level)) return 'Below earned level'
  return ''
}

const primary = row => Array.isArray(row.mode_because) ? row.mode_because[0] : ''

// Only group known server reasons. This is a navigation aid. An
// unfamiliar explanation still appears verbatim in the row and search.
const interruptions = new Map([
  ['emergency stop is on', 'Emergency stop'],
  ['executor is disabled', 'Execution is disabled'],
  ['no executor policy is attached to this database', 'Missing execution policy'],
  ['database is a replica: changes run on the primary', 'Replica'],
  ['no maintenance window is configured (trust.maintenance_window)', 'No maintenance window'],
])

export function blocker(row) {
  if (row.mode !== 'observes') return ''
  const why = primary(row)
  if (typeof why === 'string' && why.startsWith('no action contract for class ')) {
    return 'Action unavailable'
  }
  return interruptions.get(why) || ''
}

const waiting = row => Boolean(row.pending?.id)
const needsEvidence = row => !row.pending && row.next?.met === false
const modes = {
  observes: 'Watch only', asks_first: 'Ask first',
  acts_then_tells: 'Act, then tell', acts_in_window: 'Act in a window',
  unknown: 'Mode unknown',
}

const filters = [
  ['all', 'Every class', () => true],
  ['limited', 'Limited below earned level', limitation],
  ['blockers', 'Blocked by setup or safety', blocker],
  ['pending', 'Waiting promotions', waiting],
  ['evidence', 'Needs more evidence', needsEvidence],
  ...Object.entries(modes).map(([key, title]) => [key, title, r => reportedMode(r) === key]),
]

const checks = row => Array.isArray(row.next?.checks) ? row.next.checks : []
const normalize = text => text.toLowerCase().replace(/[_\s-]+/g, ' ').trim()

function searchable(row, database) {
  const mode = reportedMode(row)
  return normalize([database, row.family, row.class, classTitle(row), row.reversibility,
    row.outcome_class, limitation(row), blocker(row), row.major_cap?.text, modes[mode],
    mode === 'unknown' ? '' : modeSentence(mode),
    ...(Array.isArray(row.mode_because) ? row.mode_because : []),
    ...checks(row).flatMap(c => [c?.name, c?.how]),
    ...(Array.isArray(row.downgrades) ? row.downgrades.flatMap(d => [d?.reason, d?.detail]) : []),
  ].join(' '))
}

// Filter only the explorer. The counts and decision surface always read
// the entire scoped answer. A refresh can move a class out of a filter.
export function matchingViews(views, filter, term) {
  const text = normalize(term)
  const match = filters.find(f => f[0] === filter)?.[2] ?? (() => false)
  if (!text && filter === 'all') return views
  return views.map(view => ({ ...view, rows: view.rows.filter(row =>
    match(row) && (!text || searchable(row, view.database).includes(text))) }))
    .filter(view => view.rows.length)
}

export function snapshot(views) {
  const rows = views.flatMap(view => view.rows)
  const options = filters.map(([key, title, include]) =>
    ({ key, title, count: rows.filter(include).length }))
  const counts = Object.fromEntries(options.map(item => [item.key, item.count]))
  const reasons = new Set(rows.map(primary))
  const sharedReason = reasons.size === 1 ? primary(rows[0]) : ''
  return {
    options, counts, sharedReason,
    stop: reasons.has('emergency stop is on'),
    upgrades: rows.filter(row => row.major_cap).length,
    incomplete: views.some(view => !view.rows.length) || rows.some(r => r.pending && !waiting(r)),
    databases: views.length,
    scope: views.length === 1 ? views[0].database : `${views.length} databases`,
  }
}
