import { useEffect, useRef, useState } from 'react'
import {
  UNCONFIRMED, releaseBody, releaseFreeze, releaseMessage, reviewKey,
  unfreezeAgent, unfreezeMessage, validRelease,
} from './agentsApi'
import { Button, ErrorBox, TextInput, muted, when } from './ui'

const testID = (k, part) => k ? `agents-freeze-${part}-${k}` : `agent-unfreeze-${part}`

// A pending request can expire while an admin is typing. Recheck at submission too.
function useExpired(freeze) {
  const until = freeze.pending_release?.expires_at
  const [elapsed, setElapsed] = useState(() => Date.parse(until) <= Date.now() ? until : null)
  useEffect(() => {
    if (!until) return
    let timer
    function check() {
      clearTimeout(timer)
      const left = Date.parse(until) - Date.now()
      if (left > 0) timer = setTimeout(check, Math.min(left, 2147483647))
      else setElapsed(until)
    }
    check()
    document.addEventListener('visibilitychange', check)
    return () => {
      clearTimeout(timer)
      document.removeEventListener('visibilitychange', check)
    }
  }, [until])
  return !!until && elapsed === until
}

export function PendingRelease({ freeze, k }) {
  const expired = useExpired(freeze)
  const p = freeze.pending_release
  if (!p) return null
  return <p data-testid={testID(k, 'pending')} className="text-xs mt-1" style={muted}>
    Release #{p.request_id} requested by {p.requested_by}.{' '}
    {expired ? 'The request expired. Refresh to check the current freeze.'
      : <>Waiting for a second admin until {when(p.expires_at)}.</>}
  </p>
}

export function RefreshFreeze({ k, refresh, children }) {
  return <div className="space-y-2 mt-2">
    <p role="status" className="text-sm" style={muted}>{children}</p>
    <Button testId={testID(k, 'refresh')} onClick={refresh}>Refresh freeze</Button>
  </div>
}

async function sendVote(freeze, agent, reason) {
  if (agent) {
    if (freeze.scope !== 'principal' || freeze.target !== agent.id) throw new Error(UNCONFIRMED)
    return unfreezeAgent(agent.id, reason, reviewKey(freeze))
  }
  const body = releaseBody(freeze, reason)
  if (!body) throw new Error(UNCONFIRMED)
  return releaseFreeze(body)
}

function useVote({ freeze, agent, record }) {
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(null)
  const current = useRef(null)
  useEffect(() => () => { current.current = null }, [])
  async function submit() {
    if (current.current || !reason.trim() || error) return
    const request = {}
    current.current = request
    setBusy(true)
    setError(null)
    record(null)
    try {
      const result = await sendVote(freeze, agent, reason.trim())
      if (!validRelease(result)) throw new Error(UNCONFIRMED)
      if (current.current === request) {
        setReason('')
        record(result)
      }
    } catch (err) {
      if (current.current === request) {
        setReason('')
        setError(err?.status ? err : new Error(UNCONFIRMED))
      }
    } finally {
      if (current.current === request) {
        setBusy(false)
        current.current = null
      }
    }
  }
  return { reason, setReason, busy, error, submit }
}

function VoteForm({ freeze, agent, k, refresh, record }) {
  const s = useVote({ freeze, agent, record })
  const scope = freeze.scope === 'fleet' ? 'the fleet' : freeze.target
  const label = agent ? 'Reason to unfreeze ' + agent.name : 'Reason to release ' + scope
  if (s.error) return <>
    <ErrorBox testId={testID(k, 'error')} error={s.error} />
    <RefreshFreeze k={k} refresh={() => refresh(s.error)}>
      {s.error.reason === 'review_changed'
        ? 'The freeze changed. No vote was recorded. Refresh and review it before deciding again.'
        : 'Check the current freeze before deciding again.'}
    </RefreshFreeze>
  </>
  return <fieldset disabled={s.busy} className="flex flex-wrap gap-2 items-center min-w-0">
    <TextInput testId={testID(k, 'reason')} value={s.reason} onChange={s.setReason}
      label={label} placeholder="Reason" />
    <Button testId={k ? testID(k, 'release') : 'agent-unfreeze'} onClick={s.submit}
      disabled={s.busy || !s.reason.trim()}>
      {agent ? 'Unfreeze agent' : 'Release'}
    </Button>
  </fieldset>
}

export function ReleaseDecision({ freeze, agent, k, fresh, refresh, applied }) {
  const [receipt, setReceipt] = useState(null)
  const [rejected, setRejected] = useState(null)
  const expired = useExpired(freeze)
  if (!fresh) return <p role="status">Checking the freeze…</p>
  const key = reviewKey(freeze)
  if (!key || expired) return <RefreshFreeze k={k} refresh={refresh}>
    Cannot verify this freeze. Refresh and review it. If it persists, check the sidecar version.
  </RefreshFreeze>
  if (key === rejected) return <RefreshFreeze k={k} refresh={refresh}>
    The server still shows the previous freeze. Refresh to see the new decision.
  </RefreshFreeze>
  function retry(error) {
    if (error?.status === 409) setRejected(key)
    refresh()
  }
  function record(result) {
    setReceipt(result && { key, result })
    if (result?.applied) applied()
    else if (result?.pending) refresh()
  }
  const current = receipt && (receipt.key === key ||
    (receipt.result.pending && receipt.result.request_id === freeze.pending_release?.request_id))
  return <div className="mt-2">
    <VoteForm key={key} freeze={freeze} agent={agent} k={k} refresh={retry} record={record} />
    {current && <p data-testid={testID(k, 'result')} className="text-sm mt-2"
      role="status" style={{ color: 'var(--text-primary)' }}>
      {agent ? unfreezeMessage(receipt.result) : releaseMessage(receipt.result)}
    </p>}
  </div>
}
