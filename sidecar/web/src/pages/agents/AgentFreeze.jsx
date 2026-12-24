// Freeze (an operator, narrowing, at any trust level) and unfreeze (an
// admin; after a kill a second admin must repeat it, never the sponsor).
import { useCallback, useState } from 'react'
import { freezeAgent } from './agentsApi'
import { readPrincipalFreeze, useAgentRead } from './useAgentRead'
import { PendingRelease, RefreshFreeze, ReleaseDecision } from './ReleaseDecision'
import { Button, ErrorBox, Section, TextInput, muted, when } from './ui'
import { ContainmentReport } from './ContainmentReport'

function useSubmit(run, onDone) {
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(null)
  async function submit() {
    setBusy(true)
    setError(null)
    try {
      const res = await run(reason.trim())
      setReason('')
      onDone?.(res)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }
  return { reason, setReason, busy, error, submit }
}

function Freeze({ agent, onChanged, uncertain }) {
  const s = useSubmit(async reason => {
    const report = await freezeAgent(agent.id, reason)
    return { report, request: { scope: 'principal', id: agent.id, reason }, freeze: true }
  }, onChanged)
  return (
    <div className="flex flex-wrap gap-2 items-center
      max-sm:[&>input]:flex-1 max-sm:[&>input]:min-w-32 max-sm:[&>input]:min-h-11">
      <p className="w-full text-sm" style={muted}>
        Operators and admins can freeze {agent.name} across databases.
        This tries to end sessions, block new logins and cancel open approvals.
        Tokens stay. Check the report for any gaps.
      </p>
      <TextInput testId="agent-freeze-reason" value={s.reason} onChange={s.setReason}
        label="Reason to freeze this agent" placeholder="Reason" />
      <Button testId="agent-freeze" danger onClick={s.submit}
        disabled={s.busy || !s.reason.trim()}>
        {uncertain ? 'Attempt freeze' : 'Freeze agent'}
      </Button>
      <ErrorBox testId="agent-freeze-error" error={s.error} />
    </div>
  )
}

function PrincipalReview({ agent, onChanged }) {
  const read = useCallback(signal => readPrincipalFreeze(signal, agent.id), [agent.id])
  const query = useAgentRead(read)
  if (query.error) return <RefreshFreeze refresh={onChanged}>
    Could not verify the current freeze for {agent.name} ({agent.id}).
    Check agent status before releasing access.
  </RefreshFreeze>
  const row = query.data
  if (!row) return <p role="status">Checking the freeze for {agent.name}…</p>
  return <>
    {query.fresh && <div data-testid="agent-unfreeze-evidence" className="text-sm mb-2">
      <p>Freeze for <strong>{agent.name}</strong> (<bdi>{agent.id}</bdi>).</p>
      <p>{row.reason}. Set by {row.set_by}, {when(row.set_at)}.</p>
      <PendingRelease freeze={row} />
    </div>}
    <ReleaseDecision freeze={row} agent={agent} fresh={query.fresh}
      refresh={query.reload} applied={onChanged} />
  </>
}

function Unfreeze({ agent, isAdmin, onChanged }) {
  return (
    <div>
      <p data-testid="agent-unfreeze-note" className="text-xs mb-2" style={muted}>
        An admin can unfreeze this agent. After a kill a second admin normally confirms.
        The agent&apos;s sponsor cannot give that second approval. Single-operator mode
        allows one admin with a reason. Broker credentials rotate on release.
      </p>
      {isAdmin && <PrincipalReview key={agent.id} agent={agent} onChanged={onChanged} />}
    </div>
  )
}

export function AgentFreeze({ agent, user, onChanged, control = 'ready', databases = [] }) {
  const [receipt, setReceipt] = useState(null)
  if (agent.status === 'retired') return null
  const isAdmin = user?.role === 'admin'
  const uncertain = control === 'uncertain'
  const frozen = agent.status === 'frozen'
  const available = control === 'ready' || (uncertain && !frozen)
  function afterFreeze(result) {
    setReceipt({ ...result, databases })
    onChanged?.()
  }
  return (
    <Section title={frozen ? 'Frozen' : 'Freeze'} testId="agent-freeze-section">
      {receipt && <ContainmentReport receipt={receipt} />}
      {control === 'unavailable' && <p>Freeze controls unavailable. Check agent status above.</p>}
      {uncertain && <p>Freeze status unknown. Refresh before releasing access.</p>}
      {control === 'checking' && <p>Checking freeze controls…</p>}
      {available && (frozen
        ? <Unfreeze agent={agent} isAdmin={isAdmin} onChanged={onChanged} />
        : <Freeze agent={agent} uncertain={uncertain} onChanged={afterFreeze} />)}
    </Section>
  )
}
