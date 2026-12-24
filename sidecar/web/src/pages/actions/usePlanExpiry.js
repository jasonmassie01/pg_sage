import { useEffect, useReducer } from 'react'
import { exactTime } from '../../lib/inboxActivity'
import { reviewRunID } from '../../lib/review'

const prefix = 'review-pilot:'
const pilotMarker = value => typeof value === 'string' && value.startsWith(prefix)

// ProposeReview reserves this origin and writes the exact run as decimal
// text. A newer grade or a different database can have an unrelated run.
export function sourceRun(plan) {
  if (plan.origin !== 'generator' || !pilotMarker(plan.origin_ref)) return null
  return reviewRunID({ run_id: plan.origin_ref.slice(prefix.length) })
}

// The server treats either marker as a review proposal. A missing deadline
// can mean no matching proposal, plan hash or physical database was found.
function closeAt(plan) {
  if (plan?.status !== 'proposed') return null
  if (!pilotMarker(plan.origin_ref) && !pilotMarker(plan.created_by)) return null
  if (!sourceRun(plan) || !Array.isArray(plan.steps) || plan.steps.length !== 1 ||
      !pilotMarker(plan.created_by) || !/^review-pilot:[0-9a-f]{64}$/.test(plan.created_by) ||
      exactTime(plan.evidence_expires_at) === null) return NaN
  return Date.parse(plan.evidence_expires_at)
}

export function approvalWindowError(plan, now = Date.now()) {
  const time = closeAt(plan)
  if (time == null) return ''
  if (!Number.isFinite(time)) return 'Approval deadline unavailable. Refresh the plan.'
  return now < time ? '' : 'The evidence expired. Refresh the plan before making a decision.'
}

export function showApprovalWindow(plan, now = Date.now()) {
  const at = closeAt(plan)
  return Number.isFinite(at) && now < at
}

// Wake only on the expiry edge or when returning to a suspended tab. Recheck
// the wall clock on render and click. The server makes the authoritative check.
export function usePlanExpiry(plan) {
  const at = closeAt(plan)
  const [, refresh] = useReducer(count => count + 1, 0)
  useEffect(() => {
    if (!Number.isFinite(at)) return
    let timer
    const tick = () => {
      clearTimeout(timer)
      const delay = at - Date.now()
      if (delay > 0) timer = setTimeout(tick, Math.min(delay, 2147483647))
      refresh()
    }
    timer = setTimeout(tick, Math.max(0, Math.min(at - Date.now(), 2147483647)))
    document.addEventListener('visibilitychange', tick)
    return () => {
      clearTimeout(timer)
      document.removeEventListener('visibilitychange', tick)
    }
  }, [at])
  return approvalWindowError(plan)
}
