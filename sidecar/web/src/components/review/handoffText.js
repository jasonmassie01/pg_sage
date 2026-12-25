import { reviewHref, reviewRunID } from '../../lib/review'
import { formatTime } from '../../lib/time'

export const owners = Object.freeze({
  operator: 'Operator', admin: 'Administrator', pg_sage: 'pg_sage', none: 'No one needs to act',
})
export const changes = Object.freeze({
  held: 'No database change', pending: 'Change pending',
  monitoring: 'Change ran · automatic watch open',
  settled: 'Change ran · watch closed', reverted: 'Change reversed',
  unknown: 'Change status unknown',
})

const validID = value => typeof value === 'string' && reviewRunID({ run_id: value }) === value

// Link only the exact scoped decision, including IDs that JSON.parse rounded.
function samePlan(run, b) {
  const plan = run.plan
  if (!plan) return !b.plan_id
  if (!b.plan_id) return b.change === 'unknown'
  const p = run.discovery?.pilot
  return validID(b.plan_id) && Number(b.plan_id) === plan.plan_id && plan.plan_hash &&
    p?.revision && p.revision === plan.revision && p.database === b.database &&
    b.target === p.proposal?.target
}

export function scopedBrief(run, database) {
  const b = run.handoff
  if (!database || !b || b.database !== database || !validID(b.run_id) ||
    b.run_id !== reviewRunID(run) || !Object.hasOwn(owners, b.owner) ||
    !Object.hasOwn(changes, b.change) || !b.heading || !b.detail || !samePlan(run, b)) return null
  const c = b.comparison
  if (!c) return b.missing ? b : null
  const measures = [c.ratio, c.prior_ms, c.recent_ms, c.volume_change_ms, c.time_change_ms]
  if (typeof c.query_id !== 'string' || c.query_id !== run.discovery?.query_id ||
    !measures.every(Number.isFinite) || c.prior_ms <= 0 || c.recent_ms < 0 ||
    c.ratio < 0 || (c.ratio >= 2) !== c.doubled ||
    !validID(c.prior_calls) || !validID(c.recent_calls) ||
    Number(c.prior_calls) < 10 || Number(c.recent_calls) < 10) return null
  return b
}

const precise = value => Number(value.toPrecision(4)).toString()
export function ratioText(ratio) {
  // A near miss must not read as exactly 2×, nor a small positive as zero.
  const near = ratio > 0 && ratio < 0.005 || ratio < 2 && ratio >= 1.995
  return (near ? String(ratio) : ratio.toFixed(2)) + '×'
}

export const duration = ms => precise(ms) + ' ms'

// Rounding the means must not turn a near miss into a visible doubling or vice versa.
export function mean(c, key) {
  const rounded = Number(precise(c.recent_ms)) / Number(precise(c.prior_ms))
  return (rounded >= 2) !== c.doubled ? String(c[key]) + ' ms' : duration(c[key])
}

export function volume(c) {
  const prior = BigInt(c.prior_calls)
  const recent = BigInt(c.recent_calls)
  if (recent >= prior * 2n) return precise(Number(recent) / Number(prior)) + '× as many calls'
  if (prior >= recent * 2n) {
    const tenths = ((prior - recent) * 1000n + prior / 2n) / prior
    return (tenths === 1000n ? '>99.9' : Number(tenths) / 10) + '% fewer calls'
  }
  return ''
}

export function clue(b) {
  const due = b.task === 'review' || b.task === 'inspect'
  return due && ['held', 'pending'].includes(b.change) ? b.comparison?.check : ''
}

export function indexLabel(b) {
  const keys = Array.isArray(b.columns) && b.columns.length ? ' (' + b.columns.join(', ') + ')' : ''
  return b.target + keys
}

export function scopedPilot(run, database) {
  const p = run.discovery?.pilot
  const b = run.handoff
  if (!b) return p
  if (!p || b.change === 'unknown' || !p.advisory_only || p.database !== database ||
    !p.revision || !b.comparison?.doubled || p.query_id && p.query_id !== b.comparison.query_id ||
    p.run_id && Number(b.run_id) !== p.run_id ||
    p.status === 'proposed' && (!b.target || p.proposal?.target !== b.target)) return null
  return p
}

function indexSize(bytes) {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB', 'EiB']
  let size = Number(bytes)
  let i = 0
  while (size >= 1024 && i < units.length - 1) {
    size /= 1024
    i++
  }
  return precise(size) + ' ' + units[i]
}

const count = n => Number.isSafeInteger(n) && n >= 0 && n <= 2147483647

export function plannerSummary(run, b) {
  if (!b.target || b.task !== 'review' || !['pending', 'held'].includes(b.change)) return ''
  const p = scopedPilot(run, b.database)
  const x = run.discovery?.planner
  const missing = 'No verified planner estimate. Check the plan and index size.'
  if (p?.status !== 'proposed' || !p.revision || p.revision !== x?.revision ||
    p.query_id !== b.comparison?.query_id || p.run_id !== Number(b.run_id) ||
    !count(x.planned) || !count(x.missed)) return missing
  if (x.state === 'unverified' && x.missed > 0) {
    return 'Partial estimate · ' + x.planned + ' planned · ' + x.missed +
      ' unplanned. Workload benefit is unknown.'
  }
  const pct = x.cost_reduction_pct
  if (x.state !== 'verified' || !x.planned || x.missed !== 0 || !Number.isFinite(pct) ||
    pct <= 0 || pct > 100 || !validID(x.size_bytes)) return missing
  const noun = x.planned === 1 ? 'query' : 'queries'
  return 'HypoPG at review · ' + precise(pct) + '% lower estimated planner cost across ' +
    x.planned + ' planned ' + noun + ' · about ' + indexSize(x.size_bytes) +
    ' for the index. Runtime benefit is unproven.'
}

export function difference(ms) {
  const sign = ms > 0 ? '+' : ms < 0 ? '−' : ''
  const abs = Math.abs(ms)
  return sign + (abs >= 1000 ? precise(abs / 1000) + ' s' : duration(abs))
}

export function interval(c) {
  return formatTime(c.from) + ' – ' + formatTime(c.to)
}

export function summary(b, planner = '') {
  const link = reviewHref(b.database) + '&run=' + b.run_id
  const c = b.comparison
  const lines = [
    b.database + ' · Deep Review #' + b.run_id + ' · ' + changes[b.change],
    b.heading + ' · ' + (b.owner === 'none' ? owners.none : 'Next owner is ' + b.owner),
    b.detail,
    planner,
    b.plan_id && 'Plan #' + b.plan_id,
    b.action_id && 'Action #' + b.action_id,
    b.target && 'Index target ' + indexLabel(b),
    b.check_at && b.check_label + ' ' + formatTime(b.check_at),
    c && 'Before any plan · Query ' + c.query_id + ' · ' + interval(c),
    c && 'Mean per call ' + mean(c, 'prior_ms') + ' → ' + mean(c, 'recent_ms') +
      ' (' + ratioText(c.ratio) + ') · ' + c.prior_calls + ' → ' + c.recent_calls + ' calls',
    c && volume(c),
    c && 'Total from the change in speed ' + difference(c.time_change_ms) + ' at recent volume.',
    c && 'Total from call count ' + difference(c.volume_change_ms) + ' at the prior mean.',
    c?.recent_ms === 0 && 'Exact zero recorded in the recent hour.',
    clue(b) || b.missing,
    window.location.origin + window.location.pathname + link,
  ]
  return lines.filter(Boolean).join('\n')
}
