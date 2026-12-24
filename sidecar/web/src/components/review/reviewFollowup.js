import { difference, duration } from './handoffText'
import { formatTime } from '../../lib/time'

const halfHour = 1800000
const millis = input => typeof input === 'string' ? Date.parse(input) : NaN
const finite = x => Number.isFinite(x) && x >= 0
const count = x => Number.isSafeInteger(x) && x >= 0
const calls = n => typeof n === 'string' && /^[1-9]\d{0,18}$/.test(n) && Number(n) >= 30
const measured = s => finite(s.before_ms) && finite(s.after_ms) &&
  calls(s.before_calls) && calls(s.after_calls)

function peersMatch(p, query) {
  if (!count(p.observed) || !count(p.matched) || !count(p.slower) ||
      p.matched > p.observed || p.slower > p.matched ||
      !Number.isFinite(p.time_change_ms) || !finite(p.slower_ms)) return false
  const s = p.slowest
  if (!s) return true
  return p.slower > 0 && typeof s.query_id === 'string' && /^-?[1-9]\d{0,18}$/.test(s.query_id) &&
    s.query_id !== query && measured(s) && s.before_ms > 0 && s.after_ms >= 2 * s.before_ms &&
    finite(s.time_change_ms) && s.time_change_ms <= p.slower_ms
}

function validWindow(w, plan, query, start) {
  const at = millis(plan.executed_at)
  if (!w || typeof w.detail !== 'string' || !w.detail || millis(w.baseline_to) !== at ||
      at - millis(w.baseline_from) !== halfHour || millis(w.from) !== millis(start) ||
      millis(w.from) < at || millis(w.to) - millis(w.from) !== halfHour) return false
  if (w.state === 'waiting') return !w.target && !w.peers
  if (w.peers && !peersMatch(w.peers, query)) return false
  if (w.state === 'unavailable') return !w.target && !w.peers?.matched
  if (w.state !== 'partial' && w.state !== 'measured') return false
  if (!w.peers || w.state === 'measured' && (!w.target || !w.peers.matched ||
    w.peers.matched !== w.peers.observed)) return false
  const s = w.target
  if (!s) return Boolean(w.target_gap)
  return measured(s) && count(s.before_samples) && count(s.after_samples) &&
    s.before_samples >= 15 && s.after_samples >= 15
}

const invalid = { problem: 'Refresh this review. The samples do not match this action.' }

export function checkedFollowup(run, b) {
  const f = run.followup
  if (!f) return null
  const p = run.plan
  if (!p || !b.plan_id || !b.comparison) return invalid
  if (f.problem && typeof f.problem === 'string' && !f.observation && !f.recovery &&
      !b.action_id && !f.action_id && !p.action_id) return { problem: f.problem }
  if (f.action_id !== b.action_id || !b.action_id || Number(b.action_id) !== p.action_id ||
      f.query_id !== b.comparison.query_id) return invalid
  if (typeof f.problem === 'string' && f.problem && !f.observation && !f.recovery) {
    return { problem: f.problem }
  }
  if (f.problem || !validWindow(f.observation, p, f.query_id, p.executed_at)) return invalid
  const undone = b.change === 'reverted'
  if (undone !== Boolean(f.recovery) || undone !== Boolean(p.rolled_back_at)) return invalid
  if (undone && (!validWindow(f.recovery, p, f.query_id, p.rolled_back_at) ||
      millis(p.rolled_back_at) <= millis(p.executed_at) ||
      millis(p.rolled_back_at) < millis(f.observation.to) && f.observation.state !== 'unavailable'
  )) return invalid
  return f
}

export const shift = s => duration(s.before_ms) + ' → ' + duration(s.after_ms) + ' per call'
export const coverage = p => p.matched + ' of ' + p.observed + ' peers matched · ' +
  p.slower + ' slower'
export const limits = 'Timing changes alone cannot establish cause or confirm recovery.'

function line(w, when) {
  const p = w.peers
  const s = p?.slowest
  return [when, formatTime(w.from) + ' – ' + formatTime(w.to),
    w.target ? shift(w.target) : w.target_gap || w.detail,
    p && coverage(p), s && 'Peer ' + s.query_id + ' ' + shift(s) + ' ' +
      difference(s.time_change_ms)].filter(Boolean).join(' · ')
}

export function followupSummary(f) {
  if (!f) return ''
  if (f.problem) return '\nWorkload check unavailable. ' + f.problem
  const w = f.observation
  return '\n' + ['30-minute baseline ending ' + formatTime(w.baseline_to),
    line(w, 'After change'), f.recovery && line(f.recovery, 'After reversal'), limits]
    .filter(Boolean).join('\n')
}
