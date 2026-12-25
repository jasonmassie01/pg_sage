import { sendControl } from './emergencyOutcome'

// The server owns permission, runtime and stop checks at release. Keep the
// inventory strings intact, including precision beyond a JS Date's milliseconds.
function timestamp(value) {
  return typeof value === 'string' && /^\d{4}-\d\d-\d\dT/.test(value) &&
    Number.isFinite(Date.parse(value))
}

function reviewTarget(db) {
  const id = db.database_id
  if (!Number.isSafeInteger(id) || id < 0 || (db.id != null && db.id !== id)) return null
  const key = db.registration_key
  if (typeof key !== 'string' || !key.trim()) return null
  const target = { name: db.name, database_id: id, registration_key: key }
  if (db.emergency_stopped === false) return target
  if (db.emergency_stopped !== true || !timestamp(db.emergency_stopped_at) ||
      typeof db.stop_key !== 'string' || !db.stop_key.trim()) return null
  return { ...target, stopped_at: db.emergency_stopped_at, stop_key: db.stop_key }
}

function resumeReview(scope, props) {
  const { user, inventoryError, selectedTag, fleetStop } = props
  // One of several databases on screen: an admin lifts a stop of all.
  if (scope.limited && (scope.all || fleetStop.fleet_stopped)) return null
  if (inventoryError || selectedTag || (!scope.stopped.length && !fleetStop?.fleet_stopped)) {
    return null
  }
  if (!Number.isSafeInteger(user.id) || user.id <= 0) return null
  const targets = scope.targets.map(reviewTarget)
  if (targets.includes(null)) return null
  const body = { scope: scope.name, user_id: user.id, role: user.role, targets }
  if (fleetStop?.fleet_stopped) {
    if (!scope.all || !timestamp(fleetStop.fleet_stopped_at)) return null
    body.fleet_stopped_at = fleetStop.fleet_stopped_at
  }
  return body
}

function membership(rows) {
  return rows.map(db =>
    JSON.stringify([db.name, db.id, db.database_id, db.registration_key])).sort()
}

function revisions(rows) {
  return rows.map(db => JSON.stringify([db.name, db.emergency_stopped, db.emergency_stopped_at,
    db.emergency_stopped_by, db.stop_key])).sort()
}

// One database is the whole fleet, so its resume is that of all (WEB-02),
// unless the server left databases out (summary.partial). Its stop still names
// it: a stop of all could not be lifted by sage.emergency_stop any more.
// A fleet poll sorts by health, so array order alone is not a scope change.
// A replaced runtime, another stop or a different authenticated person is.
export function controlScope(props) {
  const { databases, selectedDB, selectedTag, inventoryError, scopeNotice, fleetStop,
    user, canControl = true } = props
  const rows = Array.isArray(databases) ? databases : []
  const limited = fleetStop?.partial === true
  const only = !limited && rows.length === 1 && rows[0]?.name === selectedDB
  const all = selectedDB === 'all' || only
  const targets = all ? rows : rows.filter(db => db?.name === selectedDB)
  const valid = typeof selectedDB === 'string' && !!selectedDB.trim() &&
    targets.length > 0 && (all || targets.length === 1) &&
    targets.every(d => typeof d?.name === 'string' && !!d.name.trim() && d.name !== 'all') &&
    new Set(targets.map(d => d.name)).size === targets.length
  const stopped = targets.filter(db => db?.emergency_stopped === true)
  const fleetStopped = rows.filter(db => db?.emergency_stopped === true)
  const partial = rows.some(db => db?.emergency_stopped === false)
  const scope = { all, only, name: all ? 'all' : selectedDB, targets, stopped, fleetStopped,
    partial, limited }
  const allowed = canControl && ['admin', 'operator'].includes(user?.role)
  if (allowed && valid && all && limited) return { ...scope, chooseOne: true }
  if (!allowed || !valid || scopeNotice) return { ...scope, chooseScope: allowed && !!scopeNotice }
  const session = JSON.stringify([user.id, user.email, user.role, user.auth_mode,
    selectedDB, selectedTag, limited, membership(targets)])
  const revision = JSON.stringify([revisions(targets), !!inventoryError,
    fleetStop?.fleet_stopped, fleetStop?.fleet_stopped_at, fleetStop?.fleet_stopped_by])
  return { ...scope, session, revision, review: resumeReview(scope, props) }
}

// postControl sends only what a person has reviewed.
export async function postControl(scope, action) {
  const refused = { error: action === 'resume' ? 'Not resumed.' : 'Not stopped.',
    guidance: 'Refresh the database list, then choose again.' }
  if (!scope?.session || !scope.name || scope.all !== (scope.name === 'all') ||
      !['stop', 'resume'].includes(action)) return refused
  const options = { method: 'POST', headers: { 'Content-Type': 'application/json' } }
  if (action === 'resume') {
    if (scope.review?.scope !== scope.name ||
        scope.review.targets?.length !== scope.targets.length) return refused
    options.headers['X-Pg-Sage-Resume'] = 'reviewed-v1'
    options.body = JSON.stringify(scope.review)
  }
  return sendControl(scope, action, options)
}
