import { useEffect, useState } from 'react'
import { useToast } from '../../components/Toast'
import { apiGet } from '../../lib/api'
import { reviewedTarget, rollbackTier } from '../actions/rollbackReview'
import { localID } from '../actions/actionFocus'

// The execution is immutable. A later registration may reuse a local bigint,
// so neither a success reason nor an open confirmation may follow that ID alone.
function execution(row) {
  return JSON.stringify([row.database, row.action_id, row.executed_at,
    row.action_type, row.finding_id])
}

export function actionSnapshot(row) {
  return JSON.stringify([execution(row), row.rollback_state, row.rollback_candidate,
    row.recovered_at, row.verdict, row.decided_at, row.activity_at])
}

function candidate(row) {
  const id = row.action_id
  const at = row.executed_at
  return row.rollback_candidate === true && row.rollback_state === 'available'
    && row.recovered_at == null && row.database !== 'all'
    && /^[a-zA-Z0-9_.-]{1,63}$/.test(row.database)
    && typeof id === 'string' && localID(id) === id && !!id && row.action_id_text === id
    && (row.finding_id == null || localID(row.finding_id) === row.finding_id_text)
    && typeof row.action_type === 'string' && row.action_type.trim().length > 0
    && typeof at === 'string' && /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(at)
    && Number.isFinite(Date.parse(at)) && new Date(at).toISOString().startsWith(at.slice(0, 19))
}

// Both endpoints read the same PostgreSQL instant. Keep the submillisecond
// digits which Date.parse drops, even when the original detail has a UTC offset.
function sameTime(at, detail) {
  if (detail.executed_at_utc != null && detail.executed_at_utc !== at) return false
  const original = detail.executed_at
  if (original === at) return true
  if (typeof original !== 'string' || Date.parse(original) !== Date.parse(at)) return false
  const fraction = value => /\.(\d{1,9})(?:Z|[+-]\d\d:\d\d)$/.exec(value)?.[1] || ''
  return /(?:Z|[+-]\d\d:\d\d)$/.test(original)
    && fraction(original).padEnd(9, '0') === fraction(at).padEnd(9, '0')
}

function matches(row, detail) {
  return reviewedTarget(detail, row.database) === row.database
    && detail.id === row.action_id && detail.database_name === row.database
    && detail.action_type === row.action_type && sameTime(row.executed_at, detail)
    && (detail.finding_id ?? null) === (row.finding_id ?? null)
    && ['success', 'monitoring', 'pending'].includes(detail.outcome)
}

async function loadAction(row, signal) {
  const path = `/api/v1/actions/${row.action_id}?database=${encodeURIComponent(row.database)}`
  try {
    const detail = await apiGet(path, { signal })
    if (matches(row, detail)) return { detail, riskTier: rollbackTier(detail) }
    if (detail?.id === row.action_id && detail.database_name === row.database &&
      sameTime(row.executed_at, detail) && typeof detail.rollback_unavailable === 'string' &&
      detail.rollback_unavailable.trim()) {
      return { error: detail.rollback_unavailable + ' Check the action ledger.' }
    }
    return { error: `Action ${row.action_id} on ${row.database} no longer matches this record. `
      + 'Refresh the ledger before reviewing a rollback.' }
  } catch (err) {
    if (err.name === 'AbortError' && signal.aborted) return null
    return { error: `Could not load action ${row.action_id} on ${row.database}. `
      + 'Refresh the ledger and check your access.' }
  }
}

// Only a click loads a record. The dialog owns the POST and the human's
// reason. A receipt suppresses duplicate offers until the ledger catches up.
export function useInboxUndo(rows, allowed, query) {
  const toast = useToast()
  const [request, setRequest] = useState(null)
  const [reasons, setReasons] = useState({})
  const ctrl = request?.ctrl
  useEffect(() => () => ctrl?.abort(), [ctrl])
  const reason = row => reasons[execution(row)]
  const eligible = row => allowed && candidate(row) && !reason(row)
  const current = request && rows.some(row =>
    eligible(row) && actionSnapshot(row) === request.snapshot)
  // Discard during render so a revoked dialog is never interactive for one
  // extra frame and cannot reappear when a later read becomes healthy.
  if (request && !current) setRequest(null)
  const busy = Boolean(current && !request.error)
  async function open(row) {
    if (busy || !eligible(row)) return
    const controller = new AbortController()
    const pending = { ctrl: controller, snapshot: actionSnapshot(row) }
    setRequest(pending)
    const result = await loadAction(row, controller.signal)
    if (!controller.signal.aborted) {
      setRequest(prev => prev === pending ? { ...pending, ...result } : prev)
    }
  }
  function done(record, text) {
    if (!current || ctrl.signal.aborted || record !== request.detail) return
    const row = rows.find(r => actionSnapshot(r) === request.snapshot)
    setReasons(prev => ({ ...prev, [execution(row)]: text }))
    setRequest(null)
    toast.success(`Action ${record.id} rolled back`)
    query.refetch?.()
  }
  return { eligible, reason, open, done, busy, close: () => setRequest(null),
    dialog: current && request.detail, risk: current && request.riskTier,
    error: current && request.error, loading: busy && !request.detail }
}
