import { exactID } from '../actions/planSafety'

const validDatabase = name => typeof name === 'string' && name !== 'all' &&
  /^[A-Za-z0-9_.-]{1,63}$/.test(name)
const fields = new Set(['database', 'evidence', 'action', 'plan', 'section'])

// URLSearchParams accepts broken escapes and keeps the first duplicate. A bad
// or currently invisible deep link must never become a broader read.
export function ledgerRequest(hash, selected, since) {
  const at = hash.indexOf('?')
  const raw = at < 0 ? '' : hash.slice(at + 1)
  try {
    decodeURIComponent(raw)
  } catch (error) {
    if (error instanceof URIError) return null
    throw error
  }
  const params = new URLSearchParams(raw)
  for (const name of params.keys()) {
    if (!fields.has(name) || params.getAll(name).length !== 1) return null
  }
  const database = selected && selected !== 'all' ? selected : ''
  if (database && !validDatabase(database)) return null
  if (params.has('database') && (!database || params.get('database') !== database)) return null
  const evidence = params.get('evidence') || ''
  if (params.has('evidence') && (!evidence.trim() || evidence.includes('\0') ||
    new TextEncoder().encode(evidence).length > 200)) return null

  const stage = params.has('action') || params.has('plan')
  const action = exactID(params.get('action'))
  const plan = exactID(params.get('plan'))
  if (stage && (!params.has('database') || !action || !plan || !evidence ||
    params.has('section'))) return null

  const query = stage ? new URLSearchParams({ database, plan_id: plan, action_id: action })
    : new URLSearchParams({ since: evidence ? '9600h' : since })
  if (!stage && database) query.set('database', database)
  if (evidence) query.set('evidence', evidence)
  return { database, action, plan, stage, evidence, section: params.get('section'),
    url: `/api/v1/outcomes?${query}` }
}

const optionalText = value => value == null || typeof value === 'string'
const count = value => Number.isSafeInteger(value) && value >= 0
const completeCount = (s, n) => count(s?.changes) && s.changes >= n &&
  [s.verified, s.reverted, s.inconclusive, s.pending, s.measured].every(
    value => value == null || (count(value) && value <= s.changes))

function readRow(row, request) {
  const { database, action, plan, evidence, stage } = request
  if (!validDatabase(row?.database) || (database && row.database !== database)) return null
  if (typeof row.what !== 'string' || !row.what.trim() ||
    ![row.why, row.verdict, row.origin, row.rollback_state, row.measured_reason, row.tier,
      row.evidence_id, row.matched_evidence_id].every(optionalText) ||
    typeof row.executed_at !== 'string' ||
    !Number.isFinite(Date.parse(row.executed_at))) return null

  // Old servers can prove an ordinary decision match directly. Credited
  // incidents and stage citations require the server's separate match.
  const match = row.matched_evidence_id ?? (stage ? null : row.evidence_id)
  if (evidence && match !== evidence) return null
  const actionID = exactID(row.action_id, row.action_id_text)
  const planID = exactID(row.plan_id, row.plan_id_text)
  if (stage && (row.origin !== 'plan' || actionID !== action || planID !== plan)) return null
  return { ...row, action_id: actionID, plan_id: planID,
    finding_id: exactID(row.finding_id, row.finding_id_text) }
}

// Check the whole response before rendering any title, link or summary.
export function ledgerRows(data, request) {
  if (!Array.isArray(data?.rows) || !Array.isArray(data.errors) ||
    !completeCount(data.summary, data.rows.length)) return null
  if (request.stage && (data.truncated !== false || data.partial || data.errors.length ||
    data.rows.length !== 1 || data.summary.changes !== 1 || data.since !== '')) return null
  if (data.errors.some(e => !validDatabase(e?.database) || typeof e.error !== 'string' ||
    (request.database && e.database !== request.database))) return null
  const rows = data.rows.map(row => readRow(row, request))
  if (!rows.every(Boolean)) return null
  if (request.stage && !consistentResult(rows[0], data.summary)) return null
  return rows
}

// A positive answer needs a matching measurement and a consistent count in
// the same snapshot. A reversal warning always remains visible on its own.
function consistentResult(row, summary) {
  if (!['available', 'not_reversible'].includes(row.rollback_state)) return true
  if (summary.reverted !== 0) return false
  if (row.verdict !== 'improved' || !hasMeasurement(row)) return true
  return summary.verified === 1 && summary.measured === 1 && summary.measured_share === 1 &&
    summary.pending === 0 && summary.inconclusive === 0
}

export function hasMeasurement(row) {
  return Number.isFinite(row.measured?.change_pct) &&
    typeof row.measured.metric === 'string' && !!row.measured.metric.trim()
}
