import {
  exactQueryIDs, knownStageState, planDatabaseParam, planParam, validEstimate,
} from './plans'
import { planRisk } from './planRisk'

const decimal = /^[1-9][0-9]{0,18}$/
const fits = text => typeof text === 'string' && decimal.test(text) &&
  (text.length < 19 || text <= '9223372036854775807')

// Never submit the rounded Number. Older endpoints can still send safe integers.
export function exactID(value, hint) {
  if (hint !== undefined) {
    if (!fits(hint)) return null
    if (typeof value === 'string') return hint === value ? hint : null
    return Number(hint) === value ? hint : null
  }
  if (fits(value)) return value
  return Number.isSafeInteger(value) && value > 0 ? String(value) : null
}

export function readPlanLink(hash = window.location.hash) {
  const query = new URLSearchParams(hash.slice(hash.indexOf('?') + 1))
  const target = { id: planParam(hash), database: planDatabaseParam(hash) }
  if (!query.has('plan')) return target
  const dbs = [...query.getAll('database'), ...query.getAll('db')]
  const overlap = ['tag', 'case', 'action', 'queue'].some(key => query.has(key))
  const invalid = !target.id || query.getAll('plan').length !== 1 || dbs.length !== 1 ||
    !target.database.trim() || target.database === 'all' || overlap ||
    query.getAll('tab').length > 1 || (query.has('tab') && query.get('tab') !== 'plans')
  return { ...target, database: dbs[0] || '', invalid }
}

const object = value => value !== null && typeof value === 'object' && !Array.isArray(value)
const strings = (o, ...keys) => object(o) &&
  keys.every(k => o[k] == null || typeof o[k] === 'string')
const list = (a, valid) => a == null || (Array.isArray(a) && a.every(valid))
const nonempty = v => typeof v === 'string' && !!v.trim()

function readableStage(step) {
  if (!strings(step, 'action_type', 'kind', 'proposed_sql', 'rollback_sql', 'metric',
    'operator_command', 'operator_revert') || !Number.isInteger(step.ordinal)) return false
  if (!strings(step.runtime, 'state', 'state_reason', 'verdict')) return false
  if (step.landing != null && !strings(step.landing, 'setting', 'value')) return false
  const min = step.min_evidence
  if (min != null && (!object(min) ||
    [min.min_calls, min.min_samples].some(v => v != null && !Number.isFinite(v)))) return false
  return list(step.evidence_ids, nonempty) && list(step.guardrails,
    g => strings(g, 'metric') && Number.isFinite(g.max_regress_pct))
}

function readablePlan(plan) {
  if (!strings(plan, 'goal', 'origin', 'origin_ref', 'status', 'pack_hash', 'pause_reason',
    'evidence_expires_at') || !nonempty(plan.goal)) return false
  if (!Array.isArray(plan.steps) || !plan.steps.every(readableStage)) return false
  if (!list(plan.scope?.objects, nonempty)) return false
  return list(plan.edges, e => Number.isInteger(e?.from) && Number.isInteger(e?.to))
}

export function bindPlan(data, id, database) {
  const db = data?.database
  const plan = data?.plan
  if (!plan || typeof db !== 'string' || !db.trim() || db === 'all') return null
  if (database && database !== 'all' && db !== database) return null
  const key = exactID(plan.id, plan.id_text)
  if (!key || key !== exactID(id)) return null
  if (!readablePlan(plan)) return null
  if (!Array.isArray(data.coverage) || !Array.isArray(data.approvals)) return null
  if (!data.coverage.every(c => strings(c, 'reason')) || !data.approvals.every(object)) return null
  return { ...data, plan: { ...plan, id: key } }
}

function matchesRule(step, rule) {
  if (!rule || typeof rule.covered !== 'boolean' ||
    typeof rule.needs_own_approval !== 'boolean') return false
  if (exactID(step.id, step.id_text) !== exactID(rule.step_id, rule.step_id_text)) return false
  if (step.kind === 'action') return nonempty(step.proposed_sql)
  if (step.kind === 'operator') return nonempty(step.operator_command)
  return step.kind === 'check'
}

export function planBlocker(detail, steps) {
  const { plan, plan_hash: hash, coverage } = detail
  if (!nonempty(hash) || hash !== plan.plan_hash) {
    return 'The plan fingerprint is missing or inconsistent. Refresh the plan.'
  }
  const scope = plan.scope
  if (!exactQueryIDs(scope?.queryids, scope?.queryids_text) ||
      steps.some(s => !exactQueryIDs(s.target_queryids, s.target_queryids_text))) {
    return 'Exact query IDs unavailable. Refresh the plan before approval.'
  }
  const signal = steps.find(s => s.kind === 'action' &&
    ['cancel_backend', 'terminate_backend'].includes(s.action_type))
  if (signal) {
    return `Stage ${signal.ordinal} cannot identify the original session and query. ` +
      'Inspect the live blocker in incident response and rebuild the plan.'
  }
  const conflict = steps.find(s => s.action_issue !== undefined)
  if (conflict) {
    return `Stage ${conflict.ordinal} has an action and SQL conflict. Review or rebuild this plan.`
  }
  if (planRisk(steps).invalid) {
    return 'Action risk is incomplete or inconsistent. Refresh the plan before approval.'
  }
  if (steps.some(s => s.kind === 'action' && !validEstimate(s))) {
    return 'A stage estimate is incomplete or inconsistent. Refresh the plan before approval.'
  }
  if (steps.some(s => !knownStageState(s.runtime?.state))) {
    return 'Stage state is missing or unknown. Refresh before deciding.'
  }
  const ids = new Set(steps.map(s => exactID(s.id, s.id_text)))
  const rules = new Map(coverage.map(c => [c.ordinal, c]))
  if (ids.size !== steps.length || ids.has(null) || coverage.length !== steps.length ||
      steps.some((s, i) => s.ordinal !== i + 1 || !matchesRule(s, rules.get(s.ordinal)))) {
    return 'Stage details or approval rules are incomplete. Refresh the plan.'
  }
  return ''
}

export function actionKey(step) {
  return exactID(step.runtime?.action_log_id, step.action_log_id_text)
}

function readableOutcome(row) {
  if (!strings(row, 'measured_reason', 'verdict')) return false
  const detail = row.plan_measurement
  if (detail == null) return true
  if (!strings(detail, 'readback', 'reason')) return false
  if (detail.targets == null) return true
  return object(detail.targets) &&
    Object.values(detail.targets).every(target => strings(target, 'metric', 'breach'))
}

export function planEffects(detail, rows) {
  const byAction = new Map()
  const bad = { byAction: new Map(), error: 'The outcome could not be matched to this plan.' }
  if (!Array.isArray(rows)) return bad
  if (!detail) return { byAction }
  const linked = detail.plan.steps.filter(s => s.runtime?.action_log_id != null).map(actionKey)
  if (linked.some(key => !key) || new Set(linked).size !== linked.length) return bad
  for (const row of rows) {
    const id = exactID(row?.action_id, row?.action_id_text)
    if (!id || byAction.has(id) || !readableOutcome(row)) return bad
    if (row.database !== undefined && row.database !== detail.database) return bad
    if ((row.plan_id !== undefined || row.plan_id_text !== undefined) &&
        exactID(row.plan_id, row.plan_id_text) !== detail.plan.id) return bad
    byAction.set(id, row)
  }
  return { byAction }
}
