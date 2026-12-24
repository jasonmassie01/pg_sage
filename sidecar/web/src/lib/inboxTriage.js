import { kindLabel, unsupportedEffect } from './inbox'
import { outcomeLinks } from '../pages/actions/actionFocus'

const admins = new Set(['autonomy_promotion', 'runbook_signature', 'policy_exception'])
const decisions = new Set([...admins, 'agent_request', 'plan_approval', 'change_approval', 'fact'])
const text = value => typeof value === 'string' && value.trim().length > 0
const holds = new Set(['rollback_failed', 'rollback_skipped', 'rollback_withheld', 'rolling_back'])
const invalid = v => v != null && typeof v !== 'string'

export function trustedLink({ href, database }) {
  if (typeof href !== 'string' || !/^#\/[a-z][a-z0-9/-]*(\?[^#]*)?$/.test(href)) return null
  const query = new URLSearchParams(href.slice(href.indexOf('?') + 1))
  const scopes = [...query.getAll('database'), ...query.getAll('db')]
  if (scopes.length > 1 || (scopes.length && scopes[0] !== database)) return null
  return href
}

export function readOnly(item) {
  return Boolean(item.recovery || item.attention || item.kind === 'advice' ||
    item.source === 'sage.plan_step' ||
    (item.source === 'sage.plan' && item.why?.startsWith('the plan halted')))
}

export function itemLabel(item) {
  if (item.recovery) return 'Plan recovery'
  if (item.kind === 'advice') return item.attention ? 'Follow-up' : 'Advice'
  if (readOnly(item)) return 'Plan follow-up'
  if (item.source === 'sage.policy_exceptions') return 'Active policy exception'
  return kindLabel(item.kind)
}

function validItem(i, db) {
  if (!text(i?.database) || i.database === 'all' || !text(i.id) || !text(i.kind)) return false
  if (db && db !== 'all' && i.database !== db) return false
  if (!text(i.title) || [i.risk, i.why, i.agent, i.handle, i.class].some(invalid)) return false
  if (i.attention && Object.values(i.attention).some(invalid)) return false
  return true
}

export function adminDecision(kind) {
  return admins.has(kind)
}

export function ownsDecision(role, owner) {
  return role === 'admin' || (role === 'operator' && owner === 'operator')
}

export function requestQueue(query, database, role) {
  const data = query?.data || {}
  const source = Array.isArray(data.items) ? data.items : []
  const items = []
  const keys = new Set()
  const stale = Boolean(query?.error || query?.loading || query?.stale)
  for (const item of source) {
    if (!validItem(item, database)) continue
    const key = JSON.stringify([item.database, item.kind, item.id])
    if (keys.has(key)) continue
    keys.add(key)
    const owner = admins.has(item.kind) ? 'admin' : 'operator'
    const allowed = ownsDecision(role, owner)
    const actionable = !stale && item.actionable === true && allowed &&
      decisions.has(item.kind) && !readOnly(item)
    items.push({ ...item, actionable, blocked: allowed && !actionable })
  }
  const errors = Array.isArray(data.errors) ? data.errors : []
  const partial = stale || !Array.isArray(data.items) || items.length !== source.length ||
    data.total !== items.length || data.lower_bound !== false || data.truncated !== false ||
    !Array.isArray(data.errors) || errors.length > 0
  return { ...data, items, errors, partial }
}

const measured = {
  improved: 'Measured result improved', no_change: 'Measured result unchanged',
  regressed: 'Measured regression',
}
function resultFor(r) {
  const result = measured[r.verdict]
  if (!result || unsupportedEffect(r)) return 'Benefit unproven'
  const change = r.measured?.change_pct
  const metric = r.measured?.metric
  if (!Number.isFinite(change) || !text(metric)) return result
  const percentage = (change > 0 ? '+' : '') + change + '%'
  return result + ' · ' + metric.replaceAll('_', ' ') + ' ' + percentage
}

function recovery(r) {
  const state = {
    rollback_failed: 'Rollback failed. Recovery is unconfirmed.',
    rolling_back: 'Rollback started. Recovery is unconfirmed.',
    rollback_withheld: 'Rollback was withheld.',
    rollback_skipped: 'Rollback was skipped.',
  }[r.rollback_state] || 'Recovery is unconfirmed.'
  return {
    level: 'danger', owner: 'operator', heading: 'Recover the affected workload',
    state: 'Change ran. ' + state,
    detail: 'Check live state and the action history. Do not retry until they agree.',
  }
}

function outcome(r) {
  if (r.rollback_state === 'rolled_back') return {
    level: 'warning', owner: 'operator', heading: 'Verify recovery',
    state: 'Change reversed. The original result is shown below.',
    detail: 'Compare the workload with its baseline before closing this issue.',
  }
  if (r.outstanding || r.verdict === 'regressed' || holds.has(r.rollback_state)) {
    return recovery(r)
  }
  if (unsupportedEffect(r)) return {
    level: 'warning', owner: 'operator', heading: 'Verify the reported result',
    state: 'Change ran. The verdict has no supporting measurement here.',
    detail: 'Check the original evidence before relying on this change.',
  }
  if (r.verdict === 'pending' && r.watch?.state === 'overdue') return {
    level: 'warning', owner: 'operator', heading: 'Inspect overdue verification',
    state: 'Change ran. The verification deadline passed without a verdict.',
    detail: 'Check the action history and collector before deciding how to recover.',
  }
  if (r.verdict === 'pending' && r.watch?.state === 'unconfirmed') return {
    level: 'warning', owner: 'operator', heading: 'Verify the change',
    state: 'Change ran. Monitoring is unconfirmed.',
    detail: 'Inspect the action and its verification record.',
  }
  if (r.verdict === 'pending') return {
    level: 'info', owner: 'sage', heading: 'Observing the result',
    state: 'Change ran. Verification in progress.',
    detail: 'pg_sage is monitoring this change. Wait for its verdict.',
  }
  if (['expired', 'inconclusive', 'unverifiable'].includes(r.verdict)) return {
    level: 'warning', owner: 'operator', heading: 'Verify the result manually',
    state: 'Change ran. Verification ended · ' + r.verdict + '.',
    detail: 'Compare the workload before and after the change. Evidence is insufficient.',
  }
  return { level: 'good', owner: 'none', heading: 'Verification complete',
    state: 'Change ran. Evaluation finished.', detail: 'No follow-up due.' }
}

function actionTask(r) {
  return {
    ...outcome(r), database: r.database, result: resultFor(r), reference: r.action_id,
    refLabel: 'Action', href: outcomeLinks(r).action, link: 'View change',
    subject: r.what || r.action_type?.replaceAll('_', ' '), row: r,
  }
}

function followup(item) {
  const a = item.attention
  if (item.recovery) {
    const reverted = item.recovery.state === 'reverted'
    const rollback_state = reverted ? 'rolled_back' : 'rollback_failed'
    return { ...outcome({ rollback_state }), result: resultFor(item.recovery) }
  }
  if (a?.category === 'execution_uncertain') return {
    owner: 'operator', level: 'danger', heading: 'Recover the execution record',
    state: 'Effect unknown. Do not retry.', result: 'Benefit unproven',
    detail: 'Reconcile attempt ' + a.attempt_id + ' with the live database and action history.',
  }
  if (a?.category === 'observe_only') return {
    owner: 'admin', level: 'warning', heading: item.title, state: 'Read-only discovery.',
    detail: 'Check registration ' + a.registration_id + '. ' + (item.why || ''),
  }
  if (a?.category === 'review_paused') return {
    owner: 'admin', heading: 'Review paused', state: 'No database change by this review.',
    detail: 'Review the evidence for run ' + a.run_id + ' before deciding whether to continue.',
  }
  if (a?.run_id) return {
    owner: a.owner === 'admin' ? 'admin' : 'operator',
    level: a.task === 'recover' ? 'danger' : 'warning', heading: item.title,
    state: a.change, detail: 'Run ' + a.run_id + '. ' + (item.why || ''),
  }
  if (item.kind === 'advice') return {
    owner: 'admin', heading: 'Review database lifetime', state: 'Advice only.',
    detail: 'Check the owner and expiry before deciding whether to adopt the database.',
  }
  return {
    owner: 'operator', heading: 'Inspect the interrupted plan',
    level: 'warning', state: 'Execution needs review. Check which steps ran.',
    result: 'Benefit unproven', detail: item.why,
  }
}

const decisionsByKind = {
  plan_approval: 'Review the proposed plan', change_approval: 'Review the proposed change',
  agent_request: 'Review the agent’s access request', policy_exception: 'Review the policy change',
  autonomy_promotion: 'Review additional permissions', fact: 'Review the proposed fact',
  runbook_signature: 'Review the runbook',
}

function proposal(i) {
  if (i.source === 'sage.policy_exceptions') return {
    owner: 'admin', heading: 'Review the active policy exception',
    state: 'Exception already in force.', detail: i.why,
  }
  if (!decisions.has(i.kind)) return {
    owner: 'operator', heading: 'Inspect the request', state: 'Change status unknown.',
    result: 'Benefit unproven', detail: 'Check the original source.',
  }
  const heading = decisionsByKind[i.kind]
  const owner = admins.has(i.kind) ? 'admin' : 'operator'
  const state = i.kind === 'agent_request'
    ? 'Permission pending. This request has granted no access.'
    : 'Pending approval. This proposal has made no change.'
  const detail = i.kind === 'agent_request' ? 'Check the scope and duration before granting access.'
    : i.kind === 'policy_exception' ? 'Check how this would affect the current policy.'
      : 'Check the evidence and risk before deciding.'
  return { heading, owner, state, detail, proposal: true }
}

function requestTask(i) {
  const choice = readOnly(i) ? followup(i) : proposal(i)
  const subject = i.kind === 'change_approval' ? i.class?.replaceAll('_', ' ') : i.title
  const reference = text(i.id) ? i.kind + ':' + i.id : ''
  return { level: 'info', ...choice, reference, database: i.database,
    href: trustedLink(i), subject: subject !== choice.heading ? subject : '',
    risk: i.risk, expires: i.kind === 'agent_request' ? i.due_at : undefined,
    link: readOnly(i) ? 'Inspect details' : 'Open request' }
}

function coverageTask(gap, database) {
  return { level: 'warning', owner: 'operator', heading: 'Restore coverage and refresh',
    state: 'Change status unknown.', result: 'Benefit unproven',
    database: text(gap.database) ? gap.database : database,
    reference: text(gap.source) ? gap.source : 'activity',
    detail: gap.detail || (typeof gap.error === 'string' && /timed out|timeout/i.test(gap.error)
      ? 'A source timed out. Check its connection, then refresh the Inbox.'
      : 'A read failed. Check the source and refresh the Inbox.'),
    refresh: true }
}

// Whichever list a row arrived in, unresolved work outranks a routine approval.
// Preserve the server's order within a priority class.
export function firstTask(items, rows, gap, database) {
  const failed = items.find(i => i.recovery?.state === 'failed')
  if (failed) return requestTask(failed)
  const worst = rows.find(r => r.rollback_state === 'rollback_failed')
  if (worst) return actionTask(worst)
  const danger = items.find(i => i.attention?.task === 'recover')
  if (danger) return requestTask(danger)
  const harm = rows.find(r => outcome(r).level === 'danger')
  if (harm) return actionTask(harm)
  const recovery = items.find(i => i.recovery)
  if (recovery) return requestTask(recovery)
  const reversed = rows.find(r => r.rollback_state === 'rolled_back')
  if (reversed) return actionTask(reversed)
  if (items.length) return requestTask(items[0])
  if (gap) return coverageTask(gap, database)
  const verify = rows.find(r => outcome(r).owner === 'operator')
  if (verify) return actionTask(verify)
  const pending = rows.find(r => r.verdict === 'pending')
  if (pending || rows.length) return actionTask(pending || rows[0])
  // An empty mailbox says nothing about the freshness of database checks.
  return { level: 'quiet', database, owner: 'none', heading: 'No follow-up due',
    state: 'No requests or changes in this window.', reference: '' }
}
