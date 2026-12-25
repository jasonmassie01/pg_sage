import { useEffect, useState } from 'react'
import { useToast } from '../../components/Toast'
import { useConfirm } from '../../hooks/useConfirm'
import { sendRestart, serviceReady } from './restartApi'

const idle = { status: 'idle' }

// A normal restart waits. Only a second explicit confirmation can interrupt
// a change and the server checks that the displayed work is still current.
export function useRestartNow(initial) {
  const toast = useToast()
  const [busy, setBusy] = useState(false)
  const [last, setLast] = useState(null)
  const [lost, setLost] = useState(false)
  const { askConfirm, dialog } = useConfirm()
  const state = last ?? initial ?? idle
  const waiting = state.status === 'waiting'
  const restarting = state.status === 'restarting'

  useEffect(() => {
    if (!waiting || busy) return
    const controller = new AbortController()
    let active = true
    let timer
    const read = async () => {
      try {
        const next = await sendRestart('GET', undefined, controller.signal)
        if (!active) return
        setLost(false)
        if (state.instance && next.instance && state.instance !== next.instance) {
          setLast({ status: 'restarting' })
          return
        }
        setLast(next)
        if (next.status !== 'waiting') return
      } catch (err) {
        if (!active) return
        setLost(err.message || 'Cannot reach pg_sage.')
      }
      timer = setTimeout(read, 2000)
    }
    timer = setTimeout(read, 2000)
    return () => { active = false; controller.abort(); clearTimeout(timer) }
  }, [waiting, busy, state.instance])

  useEffect(() => {
    if (!restarting) return
    const controller = new AbortController()
    let active = true
    let timer
    const reconnect = async () => {
      try {
        const ready = await serviceReady(controller.signal)
        if (active && ready) return window.location.reload()
      } catch (err) {
        if (active) setLost(err.message || 'Waiting for pg_sage.')
      }
      if (active) timer = setTimeout(reconnect, 2000)
    }
    timer = setTimeout(reconnect, 6000)
    return () => { active = false; controller.abort(); clearTimeout(timer) }
  }, [restarting])

  const request = async (method, body) => {
    setBusy(true)
    try {
      const next = await sendRestart(method, body)
      setLost(false)
      if (next.status === 'waiting' || method === 'DELETE') return setLast(next)
      setLast({ status: 'restarting' })
      toast.success('Restarting — reconnecting in a few seconds…')
    } catch (err) {
      toast.error(err.message || 'Restart failed')
    } finally {
      setBusy(false)
    }
  }

  const restartNow = async () => {
    const force = waiting && state.for?.length
    const ok = await askConfirm({
      title: force ? 'Interrupt these changes?' : 'Restart the pg_sage sidecar now?',
      action: force ? 'Interrupt and restart' : 'Restart',
      consequence: force
        ? `A restart can interrupt ${state.for.join(', ')}. Check the results afterwards.`
        : 'pg_sage waits for running changes, then goes away for about 10 seconds. '
          + 'The database stays online.',
    })
    if (ok) await request('POST', force ? { when: 'now', revision: state.revision } : undefined)
  }
  return {
    restarting: restarting || busy,
    restartNow, dialog, lost,
    waiting: waiting ? state.for : null,
    cancel: () => request('DELETE'),
  }
}
