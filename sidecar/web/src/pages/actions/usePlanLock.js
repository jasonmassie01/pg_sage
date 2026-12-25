import { useRef, useState } from 'react'

// Every decision in one review shares this lock, including stage approvals.
// Refuse even two activations in the same event loop turn. Hold through the
// authoritative read so an old proposal never briefly becomes actionable.
export function usePlanLock(parent) {
  const active = useRef(false)
  const [busy, setBusy] = useState(false)
  function acquire() {
    if (active.current) return false
    active.current = true
    setBusy(true)
    return true
  }
  function release() {
    active.current = false
    setBusy(false)
  }
  return parent || { busy, acquire, release }
}

export function unconfirmedDecision(err) {
  const reason = err instanceof Error ? err.message : String(err)
  return `Could not confirm the decision. ${reason}. Check the latest plan before retrying.`
}
