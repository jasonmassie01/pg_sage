// The API accepts integer queue IDs. JavaScript must be able to encode that
// integer without rounding. A database name is never inferred for a card write.
export function queueID(value) {
  if (typeof value === 'string' && !/^[1-9][0-9]{0,15}$/.test(value)) return null
  if (typeof value !== 'number' && typeof value !== 'string') return null
  const id = Number(value)
  return Number.isSafeInteger(id) && id > 0 ? id : null
}

export const validDatabase = db => typeof db === 'string' && db !== 'all'
  && /^[a-zA-Z0-9_.-]{1,63}$/.test(db)

export const validHash = hash => typeof hash === 'string' && /^\S+$/.test(hash)

export function cardURL(database, id) {
  if (!validDatabase(database) || !queueID(id)) return null
  return '/api/v1/approvals/' + id + '?database=' + encodeURIComponent(database)
}

const approvedTiers = new Set(['safe', 'moderate', 'high', 'high_risk'])

export function cardProblem(card, database, id) {
  if (!card || !validDatabase(database) || card.database !== database ||
      !queueID(id) || queueID(card.queue_id) !== queueID(id)) {
    return 'Could not verify this request and database.'
  }
  if (card.status !== 'pending') return 'This request is no longer confirmed pending.'
  if (!validHash(card.card_hash)) return 'The approval fingerprint is unavailable.'
  if (!approvedTiers.has(card.risk?.tier)) return 'The approval risk is unknown.'
  if (typeof card.sql !== 'string' || !card.sql.trim()) return 'The operation is unavailable.'
  return ''
}

// Only the server can identify a hold caused solely by the maintenance window.
export function windowOnly(data) {
  return data?.eligible === false && data?.policy_detail?.window_only === true
}

export function detailProblem(query, database, id) {
  const data = query?.data
  if (query?.stale || query?.error) return 'Could not refresh this approval.'
  const problem = cardProblem(data?.card, database, id)
  if (problem) return problem
  if (typeof data.eligible !== 'boolean') return 'Could not verify current eligibility.'
  return ''
}

// Changing the card or its authority must close any confirmation in progress.
// The signature stays local and is never used to authorize a request.
export const reviewVersion = (card, readiness, mode) => JSON.stringify([
  card.database, card.queue_id, card.card_hash, card.sql, card.status, card.risk?.tier,
  readiness?.eligible, windowOnly(readiness), mode,
])
