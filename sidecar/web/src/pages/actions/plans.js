// plans.js: the plan review's rules in words (ux-03), over plan-03a's
// GET /api/v1/plans/{id} payload (changeplan.Plan, Step and StepCoverage)
// and ux-02a's outcome ledger rows. Pure functions; the components render.

import { ledgerTierLabel } from './LadderSection'
import { VERDICT_LABELS } from '../../lib/outcomes'
import { reviewRunID } from '../../lib/review'

const PLAN_ID = /^[1-9][0-9]{0,18}$/
const BIGINT_MAX = '9223372036854775807'

export const PLAN_STATUS = Object.freeze({
  draft: 'Draft', proposed: 'Awaiting approval', approved: 'Approved', running: 'Running',
  halted: 'Halted', completed: 'Completed', reverted: 'Reverted', rejected: 'Rejected',
  voided: 'Voided', cancelled: 'Cancelled',
})

export function planStatusText(plan) {
  if (plan.status === 'proposed' && plan.pause_reason) return 'Needs review'
  return PLAN_STATUS[plan.status] || plan.status
}

const STAGE_STATE = Object.freeze({
  pending: 'Not started', starting: 'Starting', queued: 'Queued', running: 'Running',
  executed: 'Ran, waiting for a decision', judging: 'Judging', reverting: 'Reverting',
  reverted: 'Reverted', skipped: 'Skipped', failed: 'Failed',
  awaiting_operator: 'Waiting for you to run it', halted: 'Halted here',
  awaiting_approval: 'Waiting for its own approval',
})

const METRICS = Object.freeze({ blocks_per_call: 'blocks per call',
  time_per_call: 'time per call', wal_per_tuple: 'WAL per row' })

// expected_source is the ladder rung a step's expected size came from.
const SOURCE_TIERS = Object.freeze({ hypopg: 'plan_only', clone: 'clone', canary: 'canary' })

const ORIGINS = Object.freeze({ generator: 'the plan generator', model: 'a model',
  person: 'a person', agent: 'an agent' })

const NOT_STARTED = new Set(['pending', 'awaiting_approval'])

// Return null when the UI could display a different query from the one
// covered by the decision. Older servers can safely supply smaller numbers.
export function exactQueryIDs(ids = [], text) {
  if (!Array.isArray(ids)) return null
  if (text === undefined) return ids.every(Number.isSafeInteger) ? ids.map(String) : null
  if (!Array.isArray(text) || ids.length !== text.length) return null
  for (const [i, value] of text.entries()) {
    if (typeof value !== 'string' || !/^-?[1-9][0-9]{0,18}$/.test(value)) return null
    const id = BigInt(value)
    if (id < -(1n << 63n) || id >= (1n << 63n) || Number(id) !== ids[i]) return null
  }
  return text
}

export function planHref(id, database) {
  const params = new URLSearchParams({ tab: 'plans', plan: String(id) })
  if (database) params.set('database', database)
  return `#/changes?${params}`
}

// planParam is the hash's plan= id when it is a positive bigint, else ''.
export function planParam(hash = window.location.hash) {
  const id = new URLSearchParams(String(hash || '').split('?')[1] || '').get('plan') || ''
  if (!PLAN_ID.test(id)) return ''
  return id.length === BIGINT_MAX.length && id > BIGINT_MAX ? '' : id
}

// planDatabaseParam is the hash's database= name, or ''.
export function planDatabaseParam(hash = window.location.hash) {
  return new URLSearchParams(String(hash || '').split('?')[1] || '').get('database') || ''
}

export function sortedSteps(plan) {
  const steps = Array.isArray(plan?.steps) ? plan.steps : []
  return [...steps].sort((a, b) => a.ordinal - b.ordinal)
}

// A shorter approval can end only at an action before the first hold.
// An operator task or a read-only check never adds an authorization.
export function upToChoices(steps, coverage) {
  const list = Array.isArray(steps) ? [...steps].sort((a, b) => a.ordinal - b.ordinal) : []
  const never = new Set((coverage || []).filter(c => c.needs_own_approval).map(c => c.ordinal))
  const out = []
  for (const s of list.slice(0, -1)) {
    if (never.has(s.ordinal)) break
    if (s.kind === 'action') out.push(s.ordinal)
  }
  return out
}

// dependants are the stages that depend on stage ordinal through the
// plan's edges, directly or not (plan-02c's dependency rule).
export function dependants(edges, ordinal) {
  const seen = new Set()
  const queue = [ordinal]
  while (queue.length) {
    const n = queue.shift()
    for (const e of edges || []) {
      if (e.from === n && !seen.has(e.to) && e.to !== ordinal) {
        seen.add(e.to)
        queue.push(e.to)
      }
    }
  }
  return [...seen].sort((a, b) => a - b)
}

export function knownStageState(state) {
  return state === 'kept' || Object.hasOwn(STAGE_STATE, state)
}

// Match the current stopping reason. A checkpoint walk may also revert
// other stages, and an earlier halt may have been explicitly resumed.
function currentHalt(steps) {
  const live = steps.filter(s => s.runtime && !s.runtime.resumed_at)
  const stops = live.filter(s => ['failed', 'halted'].includes(s.runtime.state))
  if (stops.length) return stops.length === 1 ? stops[0] : null
  const causes = live.filter(({ runtime: r, on_expired: rule }) =>
    r.verdict === 'regressed' ||
    (r.state === 'skipped' && r.verdict === 'expired' && rule === 'halt_ask'))
  return causes.length === 1 ? causes[0] : null
}

export function haltSummary(plan) {
  if (plan?.status !== 'halted') return null
  const steps = sortedSteps(plan)
  const at = currentHalt(steps)
  const of = test => steps.filter(s => s.runtime && test(s.runtime)).map(s => s.ordinal)
  return { halted: at ? at.ordinal : null, reason: at?.runtime?.state_reason || '',
    reverted: of(r => r.state === 'reverted'), kept: of(r => r.state === 'kept'),
    notStarted: of(r => NOT_STARTED.has(r.state) && !r.attempt && !r.executed_at &&
      !r.landed_at && !r.action_log_id) }
}

export function stageStatus(runtime) {
  const state = runtime?.state
  if (!state) return 'State unavailable'
  if (state === 'pending' && runtime.attempt > 0) return 'Pending after an attempt'
  if (state === 'kept') {
    if (runtime.verdict === 'improved') return 'Verified: kept'
    if (runtime.verdict === 'no_change') return 'Kept: no change'
    return 'Kept'
  }
  return Object.hasOwn(STAGE_STATE, state) ? STAGE_STATE[state] : state
}

export function metricName(metric) {
  if (typeof metric === 'string' && Object.hasOwn(METRICS, metric)) return METRICS[metric]
  return typeof metric === 'string' && metric ? metric.replaceAll('_', ' ') : 'the metric'
}

const EVIDENCE_WORDS = [['schema/table/', 'table '], ['index/idx/', 'index '],
  ['table/av/', 'vacuum state of '], ['stats/column/', 'column statistics of '],
  ['stats/table/', 'table statistics of '], ['plan/query/', 'plan of query '],
  ['setting/', 'setting ']]

// evidenceLabel words an evidence id ("schema/table/public.t" is "table
// public.t"); an id of another kind is shown as it is.
export function evidenceLabel(id) {
  const text = String(id)
  const hit = EVIDENCE_WORDS.find(([prefix]) =>
    text.startsWith(prefix) && text.length > prefix.length)
  return hit ? hit[1] + text.slice(hit[0].length) : text
}

// Keep the displayed estimate within the same bounds as changeplan.expectedPctRule.
export function validEstimate(step) {
  const { metric, expected_direction: dir, expected_source: src, expected_pct: pct } = step
  if (typeof metric !== 'string' || !(metric === 'readback' || Object.hasOwn(METRICS, metric))) {
    return false
  }
  if (!['up', 'down', 'none'].includes(dir)) return false
  if (typeof src !== 'string' || !(src === 'none' || Object.hasOwn(SOURCE_TIERS, src))) return false
  return pct == null || (Number.isFinite(pct) && pct > 0 && pct <= 1000
    && src !== 'none' && dir !== 'none')
}

export function expectedText(step) {
  if (step.kind === 'action' && !validEstimate(step)) return 'estimate unavailable'
  if (step.metric === 'readback') return 'setting reads back as set'
  const dir = step.expected_direction === 'up' ? 'up' : 'down'
  if (step.expected_direction === 'none') return `${metricName(step.metric)} unchanged`
  const size = typeof step.expected_pct === 'number' ? `${step.expected_pct}%`
    : '(size not estimated)'
  return `${metricName(step.metric)} ${dir} ${size}`
}

export function hasEffect(outcome) {
  const pct = outcome?.measured?.change_pct
  return Number.isFinite(pct) && Number.isFinite(pct * 10)
}

// measuredText is a stage's measured effect; unreadable is the ledger's
// read error, said instead of "not measured yet" when there is no row.
export function measuredText(outcome, unreadable = '') {
  if (unreadable && !outcome) return `could not be read: ${unreadable}`
  if (['inconclusive', 'insufficient_evidence', 'unverifiable', 'expired']
    .includes(outcome?.verdict)) {
    return outcome.measured_reason || verdictText(outcome.verdict)
  }
  const m = outcome?.measured
  if (hasEffect(outcome)) {
    const pct = Math.round(m.change_pct * 10) / 10
    return `${metricName(m.metric)} ${pct > 0 ? '+' : ''}${pct}%`
  }
  return outcome?.measured_reason ? `not measured yet: ${outcome.measured_reason}`
    : 'not measured yet'
}

export function verdictText(verdict) {
  return Object.hasOwn(VERDICT_LABELS, verdict) ? VERDICT_LABELS[verdict] : 'Unrecognized result'
}

// The ledger and plan can refresh separately. A different final verdict cannot
// substantiate the plan's decision, even when both point to the same action.
export function stageConflict(step, outcome) {
  const a = step.runtime?.verdict
  const b = outcome?.verdict
  return Boolean(a && b && a !== 'pending' && b !== 'pending' && a !== b)
}

// The plan can cite a prediction source. Only the ledger reports a passed
// tier. Absence of both says nothing about other tests an operator ran.
export function ledgerTest(outcome) {
  const tier = outcome?.tier
  if (typeof tier !== 'string' || !['plan_only', 'clone', 'canary', 'fleet'].includes(tier)) {
    return ''
  }
  return ledgerTierLabel(tier)
}

export function tierText(step, outcome) {
  const src = step.expected_source
  const tier = typeof src === 'string' && Object.hasOwn(SOURCE_TIERS, src)
    ? ledgerTierLabel(SOURCE_TIERS[src]) : ''
  return ledgerTest(outcome) || tier || 'No pre-production test recorded'
}

// The stored step carries its effective rules. Only an undeclared
// on_unverifiable has a default on the wire (changeplan.Step.ActionFor).
const stageOutcomes = [
  ['on_improved', 'improvement'], ['on_no_change', 'no change'],
  ['on_regressed', 'regression'], ['on_inconclusive', 'an inconclusive result'],
  ['on_unverifiable', 'an unverifiable result'], ['on_expired', 'expiry'],
]

const alternatives = new Intl.ListFormat('en', { type: 'disjunction' })

function stageRules(step, final) {
  if (step?.kind === 'check') return 'A failed or inconclusive check halts the plan.'
  if (step?.kind === 'operator') {
    return 'An operator makes the change. pg_sage checks the setting. ' +
      'Only an operator can undo this change.'
  }
  const missing = final ? 'Final stage rules unavailable.' : 'Stage rules unavailable.'
  const minutes = step?.deadline_minutes
  if (step?.kind !== 'action' || !Number.isSafeInteger(minutes) || minutes < 1) return missing
  const instructions = new Map([
    ['keep', 'Keep the change'],
    ['halt_ask', 'Halt for review'],
    ['revert_step', step.action_type === 'create_index_concurrently'
      ? 'Attempt guarded removal of the new index' : 'Attempt to revert this stage'],
    ['revert_to_checkpoint', 'Attempt rollback to the checkpoint'],
  ])
  const groups = new Map()
  for (const [field, result] of stageOutcomes) {
    const rule = field === 'on_unverifiable' && step[field] === undefined ? 'halt_ask' : step[field]
    if (!instructions.has(rule)) return missing
    if (!groups.has(rule)) groups.set(rule, [])
    groups.get(rule).push(result)
  }
  const unit = minutes === 1 ? 'minute' : 'minutes'
  const lines = [`${final ? 'Final stage. ' : ''}Verify for up to ${minutes} ${unit}.`]
  for (const [rule, results] of groups) {
    lines.push(`${instructions.get(rule)} on ${alternatives.format(results)}.`)
  }
  if (step.on_regressed !== 'halt_ask') lines.push('A regression halts the plan.')
  return lines.join(' ')
}

function requirement({ ordinal, kind, rule, prior }) {
  const stage = `Stage ${ordinal}`
  if (kind === 'operator') return `${stage} requires an operator.`
  if (kind === 'check') return `${stage} is a read-only check.`
  if (typeof rule?.covered !== 'boolean') {
    return 'Approval rules for the next stage are unavailable.'
  }
  if (prior || (rule.covered && rule.by === 'step')) {
    return `${stage} already has separate approval.`
  }
  if (rule.covered && rule.by === 'plan' && !rule.needs_own_approval) {
    return `${stage} has plan approval.`
  }
  if (rule.covered) return `${stage} has approval.`
  if (rule.needs_own_approval) {
    const reason = rule.reason?.trim().replace(/[.]+$/, '')
    return `${stage} needs separate approval.` + (reason ? ` Reason · ${reason}.` : '')
  }
  return `${stage} has no approval yet.`
}

function handoff(child) {
  const text = requirement(child)
  if (!child.others?.length) return text
  const required = stagesText(child.others)
  return `${text} Stage ${child.ordinal} also needs ${required} to finish and be kept.`
}

// A plan can branch and rejoin. Only a unique sink can be called the final stage.
export function gateText(step, next) {
  const text = stageRules(step, next === null)
  if (next === null) return text
  if (!next) return `${text} Dependencies unavailable.`
  if (!next.length) return `${text} No other stage depends on this one.`
  return [text, ...next.map(handoff)].join('\n')
}

// REVIEW_PILOT prefixes a review pilot plan's origin_ref (the source run) and
// its created_by (the receipt digest, which is not an author).
const REVIEW_PILOT = 'review-pilot:'

// receiptDigest is a review pilot plan's receipt digest, or ''.
export function receiptDigest(plan) {
  const by = plan.created_by
  return typeof by === 'string' && by.startsWith(REVIEW_PILOT)
    ? by.slice(REVIEW_PILOT.length) : ''
}

export function originText(plan) {
  const ref = typeof plan.origin_ref === 'string' && plan.origin_ref.startsWith(REVIEW_PILOT)
    ? reviewRunID({ run_id: plan.origin_ref.slice(REVIEW_PILOT.length) }) : null
  if (plan.origin === 'generator' && ref) {
    return `Deep Review investigation #${ref} (plan generator)`
  }
  const who = ORIGINS[plan.origin] || plan.origin || 'unknown'
  const parts = [plan.model ? `${who} (${plan.model})` : who]
  if (plan.origin_ref) parts.push(plan.origin_ref)
  const by = plan.created_by && !receiptDigest(plan) ? `, by ${plan.created_by}` : ''
  return `${parts.join(', ')}${by}`
}

export function stagesText(list) {
  return list.length === 1 ? `stage ${list[0]}` : `stages ${list.join(', ')}`
}

export function priorStepNumbers(detail) {
  const approvals = detail?.step_approvals
  if (approvals === undefined) return []
  if (!Array.isArray(approvals)) return null
  const steps = sortedSteps(detail.plan)
  const prior = new Set()
  for (const a of approvals) {
    if (!a || typeof a.plan_hash !== 'string') return null
    if (a.voided_at || a.plan_hash !== detail.plan_hash) continue
    if (!Number.isInteger(a.ordinal) || steps[a.ordinal - 1]?.kind !== 'action' ||
        prior.has(a.ordinal)) return null
    prior.add(a.ordinal)
  }
  return [...prior].sort((a, b) => a - b)
}

// Keep the HTTP status even when a conflict response has no usable JSON body.
export async function postPlanDecision(url, body, { reviewed, revision } = {}) {
  const headers = { 'Content-Type': 'application/json' }
  if (revision) headers['X-Pg-Sage-Reviewed-Plan'] = revision
  if (reviewed) headers['X-Pg-Sage-Reviewed-Steps'] = reviewed.join(',') || 'none'
  const res = await fetch(url, { method: 'POST', credentials: 'include',
    headers, body: JSON.stringify(body) })
  if (res.ok) return { ok: true, status: res.status, code: '', message: '' }
  let reply = null
  try {
    reply = JSON.parse(await res.text())
  } catch (err) {
    if (!(err instanceof SyntaxError)) throw err
  }
  const text = typeof reply?.error === 'string' ? reply.error : 'Request failed'
  return { ok: false, status: res.status, code: typeof reply?.code === 'string' ? reply.code : '',
    message: `${text} (${res.status})` }
}
