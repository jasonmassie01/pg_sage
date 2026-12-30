// An in-place 19 rehearsal requires all three sections, even when a test focuses
// on another check. Use an explicit override for partial or conflicting evidence.
export const verified19 = {
  settings: { id: 'U6', status: 'pass', total: 0, rows: [] },
  cluster_settings: {
    status: 'pass', reason: 'All defaults checked.', incomplete: false, defaults_complete: true,
    databases_required: 1, databases_checked_for_routines: 1, total: 0, rows: [],
  },
  pg19_objects: {
    id: 'pg19_objects', title: 'Objects that block PostgreSQL 19', status: 'pass',
    database_state_checked: true, database_oid_checked: true,
    total: 0, rows: [], reason: 'No conflicting casts.',
  },
}
