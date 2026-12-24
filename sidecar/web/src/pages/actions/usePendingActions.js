import { useLayoutEffect, useRef, useState } from 'react'
import { useToast } from '../../components/Toast'
import { announceProgress } from './progressNotice'
import { sendPendingDecision } from './pendingDecision'

// Both the table and its expanded card share the same lock. A user may still
// review a different row while a confirmed request is in flight.
function useRowLock() {
  const active = useRef(false)
  const locks = useRef(new Set())
  const [busy, setBusy] = useState(new Set())
  useLayoutEffect(() => {
    active.current = true
    return () => { active.current = false }
  }, [])
  const run = async (key, task) => {
    if (!active.current || locks.current.has(key)) return
    locks.current.add(key)
    setBusy(new Set(locks.current))
    try {
      await task()
    } finally {
      locks.current.delete(key)
      if (active.current) setBusy(new Set(locks.current))
    }
  }
  return { busy, run, live: () => active.current }
}

export function usePendingActions(targets, onDecided) {
  const [review, setReview] = useState(null)
  const [actionMsg, setActionMsg] = useState(null)
  const lock = useRowLock()
  const toast = useToast()
  if (review && ![...targets.values()].some(t => !t.problem && t.version === review.version)) {
    setReview(null)
  }
  const forRow = row => {
    const target = targets.get(row)
    const current = review?.version === target.version ? review : null
    const busy = lock.busy.has(target.key)
    const open = (verb, expectedHash) => {
      if (target.problem || busy) return
      setActionMsg(null)
      setReview(current?.verb === 'reject' && verb === 'reject'
        ? null : { version: target.version, verb, expectedHash })
    }
    const guard = task => lock.run(target.key, task)
    const send = (card, verb, reason) => guard(async () => {
      setReview(null)
      setActionMsg(null)
      const body = verb === 'reject' ? { reason: reason.trim() } : {}
      const msg = await sendPendingDecision(card, verb, body)
      if (!lock.live()) return
      announceProgress(msg.progress)
      if (msg.ok) toast.success(msg.text)
      else toast.error(msg.text)
      setActionMsg({ type: msg.ok ? 'success' : 'error', text: msg.text })
      onDecided()
    })
    return { target, current, busy, open, guard, send, live: lock.live,
      cancel: () => setReview(null) }
  }
  return { actionMsg, forRow, busy: lock.busy.size > 0 || !!review, reviewing: !!review }
}
