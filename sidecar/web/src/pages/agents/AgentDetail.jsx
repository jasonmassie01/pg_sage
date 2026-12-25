// One agent (spec §8.4 drawer): identity, edit and retire (admins),
// freeze and unfreeze, tokens, OAuth identities, grants with their
// requests, and activity. A retired agent offers no edit, retire, freeze
// or new token.
import { useCallback, useEffect, useRef, useState } from 'react'
import { AgentActivity } from './AgentActivity'
import { AgentEdit } from './AgentEdit'
import { AgentFreeze } from './AgentFreeze'
import { AgentRole } from './AgentRole'
import { AgentGrants } from './AgentGrants'
import { AgentIdentities } from './AgentIdentities'
import { AgentRetire } from './AgentRetire'
import { AgentTokens } from './AgentTokens'
import { getAgent, sponsorLabel } from './agentsApi'
import { Button, ErrorBox, card, muted, when } from './ui'
import { isIdentity } from './useAgentRead'

function useAgent(id) {
  const [state, setState] = useState({ agent: null, error: null })
  const load = useCallback(async () => {
    try {
      const agent = await getAgent(id)
      if (!isIdentity(agent) || agent.id !== id) {
        throw new Error('Could not confirm this identity. Refresh the agent list.')
      }
      setState({ agent, error: null })
    } catch (err) {
      setState(prev => ({ ...prev, agent: null, error: err }))
    }
  }, [id])
  useEffect(() => { load() }, [load])
  return { ...state, reload: load }
}

function Fact({ label, children, testId }) {
  return (
    <div className="min-w-0 [overflow-wrap:anywhere]">
      <div className="text-xs" style={muted}>{label}</div>
      <div data-testid={testId} className="text-sm" style={{ color: 'var(--text-primary)' }}>
        {children}
      </div>
    </div>
  )
}

function Identity({ agent, users }) {
  return (
    <div className="flex flex-wrap gap-x-4 gap-y-1 mb-3 sm:gap-x-6 sm:gap-y-2 sm:mb-4">
      <Fact label="Status" testId="agent-detail-status">{agent.status}</Fact>
      <Fact label="Sponsor">{sponsorLabel(agent, users)}</Fact>
      <Fact label="Environment ceiling">{agent.env_ceiling}</Fact>
      <Fact label="Profile">{agent.profile}</Fact>
      <Fact label="Taint">{agent.tainted ? 'tainted: changes wait for a person' : 'none'}
      </Fact>
      {agent.tenant && <Fact label="Tenant">{agent.tenant}</Fact>}
      <Fact label="Created">{agent.created_by}, {when(agent.created_at)}</Fact>
      {agent.frozen_reason && (
        <Fact label="Frozen because" testId="agent-detail-frozen-reason">
          {agent.frozen_reason}
        </Fact>
      )}
    </div>
  )
}

export function AgentDetail({ agentId, link, user, databases = [], users = [], profiles = null,
  retireGraceDays = null, onChanged, onClose, control = 'ready' }) {
  const { agent, error, reload } = useAgent(agentId)
  const heading = useRef(null)
  useEffect(() => {
    heading.current?.focus({ preventScroll: true })
    heading.current?.scrollIntoView?.({ block: 'start' })
  }, [agentId])
  const changed = () => {
    reload()
    onChanged?.()
  }
  const editable = agent && user?.role === 'admin' && agent.status !== 'retired'
  return (
    <div data-testid="agent-detail" className="rounded-lg p-3 sm:p-4 mb-4"
      style={{ ...card, borderColor: 'var(--accent)', minHeight: 'calc(100svh - 1rem)' }}>
      <div className="flex justify-between items-center gap-3 mb-3">
        <h2 data-testid="agent-detail-name" className="text-lg font-semibold"
          tabIndex={-1} ref={heading}
          style={{ color: 'var(--text-primary)', scrollMarginTop: 24 }}>
          {agent ? agent.name : agentId}
        </h2>
        <Button testId="agent-detail-close" onClick={onClose}>Close</Button>
      </div>
      {!agent && !error && <p role="status" style={muted}>Checking identity…</p>}
      <ErrorBox testId="agent-detail-error" error={error} />
      {agent && (
        <>
          <Identity agent={agent} users={users} />
          <AgentActivity agent={agent} databases={databases} />
          <AgentFreeze agent={agent} user={user} control={control}
            databases={databases} onChanged={changed} />
          {editable && <AgentEdit agent={agent} users={users} profiles={profiles}
            onChanged={changed} />}
          <AgentTokens agent={agent} user={user} />
          <AgentIdentities agent={agent} user={user} />
          {editable && agent.status === 'active' &&
            <AgentRole key={agent.id} agent={agent} databases={databases} />}
          <AgentGrants link={link} agent={agent} databases={databases} />
          {editable && <AgentRetire agent={agent} graceDays={retireGraceDays}
            onChanged={changed} />}
        </>
      )}
    </div>
  )
}
