import { exactTime } from '../../lib/inboxActivity'
import { validCoverage } from '../databases/observeInventory'

// The fleet overview counts permanent runtimes only. A YAML fleet can also use
// --meta-db. Its discovery endpoint returns 404 when discovery is unavailable.
export function periodicScope(user, data, count) {
  if (user?.role !== 'admin' || !['meta', 'fleet'].includes(data?.mode)) return false
  const runtimes = data.databases === null ? [] : data.databases
  return data.summary?.total_databases === count && Array.isArray(runtimes) &&
    runtimes.length === count
}

export function visitSource({ defaultInbox, user, inventory, database, visitsOnly }) {
  if (!defaultInbox || !inventory || inventory.loading || inventory.error || inventory.stale) {
    return null
  }
  const count = visitsOnly ? 0 : 1
  if (!periodicScope(user, inventory.data, count)) return null
  if (count && (!database || database !== inventory.data.databases[0]?.name)) return null
  return '/api/v1/databases/discovered?view=coverage'
}

const actions = {
  review_ttl: 'Confirm with the owner whether to keep this database.',
  restore_access: 'The last visit could not connect. Check read access.',
  inspect_sweep: 'The last visit failed or was missed. Check the next visit.',
  verify_identity: 'Verify the registration before relying on earlier results.',
  await_sweep: 'Waiting for the first read-only visit.',
  check_coverage: 'Access checks are incomplete. Verify read permissions.',
}

function guidance(row) {
  if (row.next_action === 'review_exposure' && row.urgency === 'high') {
    if (row.status === 'ok' && Number.isSafeInteger(row.exposure_findings) &&
      row.exposure_findings > 0) {
      return 'Review exposed access with the database owner.'
    }
    if (Number.isSafeInteger(row.last_known_exposure_findings) &&
      row.last_known_exposure_findings > 0) {
      return 'An earlier visit found exposed access. Check grants and get a fresh reading.'
    }
    return null
  }
  if (row.urgency === 'review' && row.next_action !== 'await_sweep' &&
    Object.hasOwn(actions, row.next_action)) return actions[row.next_action]
  if (row.urgency !== 'none' || row.overdue || row.ttl_review) return null
  if (row.status === 'never' && row.next_action === 'await_sweep') return actions.await_sweep
  if (row.status === 'ok' && row.next_action === 'none' && row.exposure_findings === 0 &&
    row.coverage_pct === 100 && row.limited === false) return 'Last access checks completed.'
  return null
}

// Compare two server clocks. A future or overdue reading cannot support a
// current finding count or an all-clear, even if its status still says "ok".
function trustworthy(row, snapshot) {
  if (row.next_action === 'review_ttl') {
    if (row.expires_at == null) return !['due', 'expired'].includes(row.ttl_state)
    const expiry = exactTime(row.expires_at)
    if (expiry === null) return false
    return (expiry <= exactTime(snapshot.as_of)) === (row.ttl_state === 'expired')
  }
  if (row.status !== 'ok') return true
  const seen = exactTime(row.swept_at)
  const ttl = snapshot.stale_after_seconds
  if (seen === null || row.overdue !== false || !Number.isSafeInteger(ttl)) return false
  const age = exactTime(snapshot.as_of) - seen
  return age >= 0n && age < BigInt(ttl) * 1000000000n
}

const unavailable = { unresolved: true, unavailable: true }

export function visitSummary({ data, loading, error, errorStatus }, mode) {
  if (loading) return { unresolved: true, loading: true }
  if (errorStatus === 404 && mode === 'fleet') return null
  if (error || !validCoverage(data) || typeof data.partial !== 'boolean' ||
    typeof data.truncated !== 'boolean') return unavailable
  const ids = new Set(data.members.map(m => m.registration_id))
  if (ids.size !== data.members.length) return unavailable
  const rows = data.members.filter(m => m.enabled && m.tier === 'observe_only')
  if (rows.some(m => !guidance(m) || !trustworthy(m, data))) return unavailable
  const partial = data.partial || data.truncated || rows.some(m => m.limited)
  if (!rows.length) return partial ? unavailable : null
  const reviews = rows.filter(m => m.urgency !== 'none')
  const high = reviews.filter(m => m.urgency === 'high')
  const first = high[0] || reviews[0] ||
    rows.find(m => m.status === 'never') || rows[0]
  return {
    unresolved: partial || reviews.length > 0 || first.status === 'never',
    first, advice: guidance(first), count: rows.length, review: reviews.length,
    next: high[1] || reviews.find(m => m !== first),
    partial, truncated: data.truncated, interval: data.interval_seconds,
  }
}
