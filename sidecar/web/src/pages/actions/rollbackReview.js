import { undoWithheld } from './ledger'
import { actionRisk } from './actionFormat'
import { localID } from './actionFocus'
import { rowDatabase } from './workflow'

const tiers = ['safe', 'moderate', 'high']

export function rollbackTier(row) {
  const forward = actionRisk(row)
  const reversal = Object.hasOwn(row, 'rollback_risk') ? row.rollback_risk : forward
  if (!tiers.includes(forward) || !tiers.includes(reversal)) return 'high'
  return tiers[Math.max(tiers.indexOf(forward), tiers.indexOf(reversal))]
}

export function reviewedTarget(row, scope) {
  if (undoWithheld(row)) return ''
  const target = rowDatabase(row, scope)
  if (typeof target !== 'string' || target === 'all' || !/^[a-zA-Z0-9_.-]{1,63}$/.test(target)) {
    return ''
  }
  if (scope && scope !== 'all' && scope !== target) return ''
  if (row?.database != null && row.database !== target) return ''
  if (row?.database_name != null && row.database_name !== target) return ''
  if (!row || row.record_kind !== 'executed' || typeof row.id !== 'string' ||
    !row.id || localID(row.id) !== row.id || row.ledger_key !== 'log:' + row.id) return ''
  if (typeof row.rollback_review !== 'string' || !/^[a-f0-9]{64}$/.test(row.rollback_review) ||
    typeof row.rollback_sql !== 'string' || !row.rollback_sql.trim()) return ''
  if (Object.hasOwn(row, 'rollback_preview_sql') &&
    (typeof row.rollback_preview_sql !== 'string' || !row.rollback_preview_sql.trim())) return ''
  return target
}

export function rollbackSnapshot(row, database, user) {
  const target = reviewedTarget(row, database)
  if (!target) return ''
  return JSON.stringify([user?.id, user?.role, database, target, row.id, row.executed_at,
    row.action_type, row.finding_id, row.outcome, row.rollback_reason, row.sql_executed,
    row.rollback_sql, row.rollback_review, row.action_risk, row.risk_tier, row.risk,
    row.rollback_risk, row.rollback_preview_sql, row.undo_available, row.index_target,
    row.run_state])
}

const recheck = 'Check the action ledger before trying again.'

async function receipt(res, row, target) {
  let body
  try {
    body = await res.json()
  } catch (err) {
    if (!(err instanceof SyntaxError || err instanceof TypeError)) throw err
    return { error: `Rollback failed (${res.status}). Outcome unknown. ${recheck}`, locked: true }
  }
  if (!res.ok) {
    const message = typeof body?.error === 'string' ? body.error : `Rollback failed (${res.status})`
    if (res.status === 400 || (body?.ok === false && res.status === 409)) {
      return { error: message, locked: false }
    }
    return { error: `${message} ${recheck}`, locked: true }
  }
  if (res.status !== 200 || body?.status !== 'rolled_back' || body.ok !== true ||
    body.action_id !== row.id || body.database !== target) {
    return { error: `The server did not confirm this rollback. ${recheck}`, locked: true }
  }
  return null
}

// A missing response cannot distinguish a failed request from a committed rollback.
export async function postRollback(row, scope, reason, surface = 'history') {
  const target = reviewedTarget(row, scope)
  if (!target) return { error: 'Refresh the ledger and review this action.', locked: true }
  const url = `/api/v1/actions/${row.id}/rollback?database=${encodeURIComponent(target)}`
  try {
    const res = await fetch(url, {
      method: 'POST', credentials: 'include',
      headers: { 'Content-Type': 'application/json', 'X-Sage-Surface': surface,
        'If-Match': `"${row.rollback_review}"` },
      body: JSON.stringify({ reason, record_kind: row.record_kind }),
    })
    return await receipt(res, row, target)
  } catch (err) {
    const message = err instanceof TypeError ? err.message : 'Connection interrupted.'
    return { error: `${message} Outcome unknown. ${recheck}`, locked: true }
  }
}
