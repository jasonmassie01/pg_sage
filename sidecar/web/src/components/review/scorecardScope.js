import { reviewRunID } from '../../lib/review'

// A scorecard reads a single database. Its totals and gate can cover different
// time windows, but cannot come from different databases. Validate before display.
const decisions = ['eligible', 'pending_approval', 'granted']

const record = value => value !== null && typeof value === 'object' && !Array.isArray(value)
const named = value => typeof value === 'string' && value.trim() !== ''

const count = n => Number.isSafeInteger(n) && n >= 0
const minimum = n => count(n) && n >= 1 && n <= 10000
const percent = n => Number.isFinite(n) && n >= 0 && n <= 100
const metrics = ['proposed', 'accepted', 'verified_improved', 'no_change', 'regressed',
  'inconclusive', 'unverifiable', 'reverted', 'pending', 'decided']

function validCounts(c) {
  if (!record(c) || !metrics.every(k => count(c[k]))) return false
  const judged = c.verified_improved + c.no_change + c.regressed
  // A reverted step is also decided, but can overlap any other outcome.
  return judged + c.pending + c.unverifiable + c.inconclusive === c.proposed &&
    c.accepted <= c.proposed && c.decided <= c.proposed && c.reverted <= c.decided &&
    c.decided >= judged && c.decided <= judged + c.reverted
}

// The API groups the same steps by run and by origin. Verify the totals even
// when the payload is truncated. The returned rows must still sum to its subset.
function reviewsMatch(card, database) {
  const rows = card.per_review
  if (!record(card.by_origin) || !Array.isArray(rows) || rows.length !== card.reviews) return false
  const ids = new Set()
  const totals = new Map()
  for (const row of rows) {
    const run = row?.run
    if (run?.database !== database || !['done', 'partial'].includes(run.status)) return false
    const id = reviewRunID({ run_id: run.id, run_id_text: run.id_text })
    if (!id || Number(id) !== run.id || ids.has(id) || !record(row.by_origin)) return false
    ids.add(id)
    for (const [origin, c] of Object.entries(row.by_origin)) {
      if (!['generator', 'model', 'person'].includes(origin) || !validCounts(c)) return false
      const sum = totals.get(origin) ?? {}
      for (const key of metrics) sum[key] = (sum[key] ?? 0) + c[key]
      totals.set(origin, sum)
    }
  }
  if (totals.size !== Object.keys(card.by_origin).length) return false
  for (const [origin, sum] of totals) {
    const counts = card.by_origin[origin]
    if (!validCounts(counts) || !metrics.every(key => sum[key] === counts[key])) return false
  }
  return true
}

function gateEvidenceMatches(row) {
  // The latest rules can refer to different models after a model change.
  // Each decision must still identify the model used in its own evidence.
  const { model, evidence, reason, approved_by: approver } = row
  if (!named(model) || model !== evidence?.model || typeof reason !== 'string') return false
  if (approver !== undefined && !named(approver)) return false
  const ratios = ['reviews', 'model_improved', 'generator_improved', 'model_reverts',
    'model_only_accepted']
  return ratios.every(key => {
    const pair = evidence[key]
    return count(pair?.k) && count(pair.n) && pair.k <= pair.n
  })
}

// The server decides eligibility. Check that the displayed decision has the
// required evidence and approval record from that evaluation, even after a
// policy change. A later configuration may have a different minimum.
function qualifiedDecision(row) {
  const { thresholds, evidence, approved_at: at, approved_by: by } = row
  const min = thresholds?.min_reviews
  if (row.revoked_at != null || !minimum(min) || !percent(thresholds.max_gap_points) ||
    !percent(thresholds.max_revert_pct)) return false
  if (evidence.reviews.k < min || evidence.model_improved.n < min ||
    evidence.generator_improved.n < min ||
    evidence.model_improved.n !== evidence.model_reverts.n) return false
  if (row.verdict !== 'granted') return at == null && by == null
  return named(by) && named(at) && Number.isFinite(Date.parse(at))
}

function gateMatches(row, database) {
  if (!row?.scope || !gateEvidenceMatches(row)) return false
  const { rule, verdict, scope } = row
  const qualified = rule === 'G-M1' && decisions.includes(verdict)
  if (qualified && !qualifiedDecision(row)) return false
  const advisory = (rule === 'G-M1' && ['not_eligible', 'revoked'].includes(verdict)) ||
    (rule === 'G-M2' && ['model_on', 'model_off'].includes(verdict))
  if (!qualified && !advisory) return false

  // modelgate.measure leaves qualification at its Go zero value when G-M1
  // does not qualify. That state cannot support a pending or granted decision.
  if (scope.database === '') return advisory && scope.actions === null
  if (scope.database !== database || !Array.isArray(scope.actions)) return false
  if (qualified && scope.actions.length === 0) return false
  return scope.actions.every(named) && new Set(scope.actions).size === scope.actions.length
}

export function scorecardMatches(data, database) {
  const card = data?.scorecard
  if (!card || card.database !== database || card.partial || data.partial || data.errors?.length) {
    return false
  }
  if (card.truncated !== undefined && typeof card.truncated !== 'boolean') return false
  if (data.pending_unavailable !== undefined &&
    typeof data.pending_unavailable !== 'boolean') return false
  if (!reviewsMatch(card, database)) return false

  const min = data.thresholds?.min_reviews
  if (!minimum(min) || !Array.isArray(data.gate)) return false
  const rules = new Set()
  for (const row of data.gate) {
    if (!gateMatches(row, database) || rules.has(row.rule)) return false
    rules.add(row.rule)
  }
  return true
}
