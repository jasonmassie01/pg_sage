import { formatTime } from '../../lib/time'
import { actionRisk } from './actionFormat'
import { withSurface } from '../../lib/inbox'
import { allowAlwaysOutcomeMessage, approvalOutcomeMessage } from './approvalOutcome'
import { cardProblem, detailProblem, queueID, validDatabase, windowOnly } from './cardBinding'

const changed = 'This request changed. Refresh the list and review it again.'
const risks = new Set(['safe', 'moderate', 'high', 'high_risk'])

// A pending row is a preview only. Keep the preview and the card list, when
// available, as constraints on the authoritative single-request read.
function previewProblem(row, db, scope, previous) {
  if (!validDatabase(db) || !queueID(row.id) || (scope !== 'all' && db !== scope) ||
      (row.database != null && row.database !== db)) {
    return 'Could not confirm this request and database.'
  }
  if (row.status !== 'pending') return 'This request is no longer confirmed pending.'
  if (!risks.has(actionRisk(row))) return 'The risk level is unknown.'
  if (typeof row.proposed_sql !== 'string' || !row.proposed_sql.trim()) {
    return 'The operation is missing.'
  }
  if (row.eligible !== undefined && typeof row.eligible !== 'boolean') {
    return 'Could not verify eligibility.'
  }
  return previous ? cardProblem(previous, db, row.id) : ''
}

const requestKey = (db, id) => JSON.stringify([db, queueID(id)])

export function pendingTargets(rows, cards, database, modeForDatabase) {
  const targets = new Map()
  const seen = new Map()
  const groups = new Map()
  for (const card of cards) {
    if (!card) continue
    const key = requestKey(card.database, card.queue_id)
    if (!groups.has(key)) groups.set(key, [])
    groups.get(key).push(card)
  }
  for (const row of rows) {
    const db = row.database_name ?? row.database
    const mode = modeForDatabase?.(db)
    const key = requestKey(db, row.id)
    const matches = groups.get(key) || []
    const previous = matches[0]
    const version = JSON.stringify([key, mode, row.proposed_sql, row.rollback_sql,
      row.action_type, actionRisk(row), row.status, row.eligible, windowOnly(row),
      row.identity_key, row.expires_at, previous?.card_hash, row.finding_id, row.signal_target])
    const target = { db, mode, key, version, row, previous,
      problem: previewProblem(row, db, database, previous) }
    if (matches.length > 1 || seen.has(key)) {
      target.problem = 'This request is listed more than once. Refresh before deciding.'
      if (seen.has(key)) seen.get(key).problem = target.problem
    }
    seen.set(key, target)
    targets.set(row, target)
  }
  return targets
}

function malformed(data) {
  const { card, policy_detail: policy } = data
  const checks = card.risk.post_checks
  const reasons = card.why_approval
  const text = value => value == null || typeof value === 'string'
  if (!text(card.title) || !text(card.rollback?.sql) || !text(card.rollback?.note) ||
      !text(data.defer_reason) || !text(data.blocked_reason)) return true
  if (card.targets != null && (!Array.isArray(card.targets) ||
      !card.targets.every(t => typeof t === 'string'))) return true
  if (checks != null && (!Array.isArray(checks) || !checks.every(text))) return true
  if (reasons != null && (!Array.isArray(reasons) ||
      !reasons.every(r => r && typeof r.text === 'string' && text(r.code)))) return true
  if (policy?.window_only != null && typeof policy.window_only !== 'boolean') return true
  return policy?.window_only === true && data.eligible
}

function sameTarget(card, row) {
  if (!row.signal_target) return true
  return card.targets?.length === 1 && card.targets[0] === row.signal_target &&
    queueID(card.finding?.id) === queueID(row.finding_id)
}

export function pendingProblem(query, target, priorHash) {
  const { db, row, previous } = target
  const error = target.problem || detailProblem(query, db, row.id)
  if (error) return error
  const { card } = query.data
  if (malformed(query.data)) return 'Could not verify the approval details.'
  if (!sameTarget(card, row) || card.sql !== row.proposed_sql ||
      card.risk.tier !== actionRisk(row) ||
      (row.action_type && row.action_type !== card.action_type) ||
      (row.rollback_sql != null && row.rollback_sql !== (card.rollback?.sql ?? '')) ||
      (previous && (previous.card_hash !== card.card_hash || previous.sql !== card.sql ||
        previous.risk.tier !== card.risk.tier)) ||
      (priorHash && priorHash !== card.card_hash)) return changed
  return ''
}

export function pendingDenial(target, detail) {
  if (target.mode === 'observation') return 'Database changes are disabled in Observation mode.'
  const row = target.row
  if (row.eligible === false && !windowOnly(row)) {
    return row.defer_reason || row.blocked_reason || 'Action is not eligible'
  }
  if (!detail) return ''
  if (!detail.eligible && !windowOnly(detail)) {
    return detail.defer_reason || detail.blocked_reason || 'Approval is blocked.'
  }
  if (row.eligible != null && windowOnly(row) !== windowOnly(detail)) return changed
  return ''
}

function answerReceipt(body, options) {
  if (body.answer !== options.answer) return unknown()
  if (body.answer === 'never' && body.until == null) {
    return { ok: true, text: 'Saved your answer for ' + options.object }
  }
  if (body.answer === 'not_now' && typeof body.until === 'string' &&
    Number.isFinite(Date.parse(body.until))) {
    return { ok: true, text: 'Paused until ' + formatTime(body.until) }
  }
  return unknown()
}

function unknown(reason) {
  const cause = reason ? ' (' + reason + ')' : ''
  return { ok: false, text: 'The decision is unconfirmed' + cause +
    '. Check Waiting on you, In progress and History before retrying.' }
}

function consistentReceipt(verb, body) {
  const { ok, status, executed, execution_started: started } = body
  if (verb === 'approve' && status === 'scheduled' && !Object.hasOwn(body, 'ok')) {
    return executed === false && started == null && !body.error
  }
  if (typeof ok !== 'boolean' || (executed != null && typeof executed !== 'boolean') ||
      (started != null && typeof started !== 'boolean') || (ok && body.error)) return false
  if (verb === 'reject') return ok && (!status || status === 'rejected') && !executed && !started
  if (verb === 'snooze') return ok && status === 'snoozed' && !executed && !started
  if (verb === 'approve-and-allow' && ok && typeof body.allow_always !== 'boolean') return false
  switch (status) {
    case 'executed': return ok && executed === true
    case 'failed': return !ok && executed === false && !started
    case 'executed_but_unrecorded': return !ok && executed === true
    case 'indeterminate': return !ok && executed == null
    case 'scheduled': return ok && !executed && !started
    case 'executing': return ok && !executed && started !== false
    case 'approved':
    case undefined: return ok && (executed !== false || started === true)
    default: return false
  }
}

function receipt(card, verb, status, body, options) {
  if (!Number.isInteger(status) || status < 200 || status >= 500 ||
      !body || typeof body !== 'object' || Array.isArray(body) ||
      (body.database != null && body.database !== card.database) ||
      (body.queue_id != null && queueID(body.queue_id) !== queueID(card.queue_id)) ||
      (body.error != null && typeof body.error !== 'string')) {
    return unknown()
  }
  if (status < 300) {
    if (!consistentReceipt(verb, body)) return unknown()
    if (verb === 'snooze') return { ok: true, text: `Snoozed for ${options.hours}h` }
    if (verb === 'reject' && options.answer) return answerReceipt(body, options)
    if (verb === 'reject') return { ok: true, text: `Action ${card.queue_id} rejected` }
  } else if (status < 400 || body.ok || body.executed || body.execution_started) {
    return unknown()
  }
  if (verb === 'approve') return approvalOutcomeMessage(status, body)
  if (verb === 'approve-and-allow') return allowAlwaysOutcomeMessage(status, body)
  const fallback = verb === 'snooze' ? 'Could not snooze this change.' : 'Rejection refused.'
  return { ok: false, text: body.error || fallback }
}

export async function sendPendingDecision(card, verb, options = {}, surface) {
  const db = encodeURIComponent(card.database)
  const url = `/api/v1/approvals/${card.queue_id}/${verb}?database=${db}`
  const body = verb === 'snooze' ? options : { ...options, card_hash: card.card_hash }
  const headers = withSurface({ 'Content-Type': 'application/json' }, surface)
  try {
    const response = await fetch(url, {
      method: 'POST', credentials: 'include', headers, body: JSON.stringify(body),
    })
    const data = await response.json()
    const msg = receipt(card, verb, response.status, data, options)
    if (response.status === 202 && msg.ok && data?.status === 'executing' &&
      data.database === card.database && data.id === queueID(card.queue_id) &&
      data.queue_id === data.id && data.execution_started === true) {
      return { ...msg, progress: { database: card.database, id: data.id } }
    }
    return msg
  } catch (error) {
    return unknown(error instanceof Error && !(error instanceof SyntaxError) ? error.message : '')
  }
}
