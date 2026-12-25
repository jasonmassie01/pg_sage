// Agent identities and the emergency switch have independent stores.
import { useState } from 'react'
import { AgentDetail } from './agents/AgentDetail'
import { ConnectAgent } from './agents/ConnectAgent'
import { CreateAgentForm } from './agents/CreateAgentForm'
import { FreezeBanner } from './agents/FreezeBanner'
import { KillSwitch } from './agents/KillSwitch'
import { sponsorLabel, unknownProfile } from './agents/agentsApi'
import { Button, card, muted } from './agents/ui'
import { readAgents, readFreezes, readSponsors, useAgentRead } from './agents/useAgentRead'

const errors = {
  unavailable: 'Could not load identities — agent store unavailable. Check the pg_sage user store.',
  missing: 'Agent identities are unavailable on this server. Check the sidecar version.',
  denied: 'Access to the agent list was denied. Check your account and fleet permissions.',
  timeout: 'The agent list timed out. Refresh to check its status.',
  unknown: 'The agent list is incomplete. Refresh to check the directory.',
}

function Status({ list, sponsors, freezes, admin, refresh }) {
  const checking = list.pending || freezes.pending || sponsors.pending
  return <section data-testid="agents-explainer" aria-label="Agent governance"
    className="rounded-lg p-3 mb-3 text-sm space-y-2" style={{ ...card, ...muted }}>
    <div className="flex flex-wrap gap-1 items-center justify-between">
      <h2 className="font-semibold" style={{ color: 'var(--text-primary)' }}>
        Agent governance
      </h2>
      <button type="button" data-testid="agents-refresh" onClick={refresh}
        className="min-h-10 px-2 underline" style={{ color: 'var(--accent)' }}>
        Refresh agent status
      </button>
    </div>
    <p>Fleet emergency stop pauses pg_sage changes. It does not end agent sessions.</p>
    {checking && <p role="status">Checking {list.pending ? 'agent identities'
      : freezes.pending ? 'freezes' : 'sponsors'}…</p>}
    {list.error && <p data-testid="agents-error" role="status">
      {!admin && 'Ask an admin to check the installation. '}{errors[list.error]}
      {list.data && ' Last known identities are shown for reference.'}
    </p>}
    {admin && list.fresh && !sponsors.pending && !sponsors.data?.length &&
      <p role="status">Sponsors unavailable. Check for an active admin or operator and refresh.</p>}
    {freezes.fresh && list.fresh && list.data.items.length > 0 &&
      <p>Open an agent to inspect access or freeze it.
        {' '}{admin ? 'Kill can also target a database or all agents.'
          : 'An admin handles wider stops and releases.'}</p>}
    {list.fresh && list.data.next && <p>Only the first {list.data.items.length} shown.
      Load more agents below.</p>}
    <details>
      <summary className="cursor-pointer underline">How agent access works</summary>
      You own the agents you create. Limit each key to specific databases and tools.
      An operator reviews table access. Stopping an agent blocks its keys until a separate
      review. Retire the agent to remove access permanently.
    </details>
  </section>
}

function AgentRow({ agent, users, profiles, onOpen, stale }) {
  const n = agent.name
  return (
    <tr data-testid={`agent-row-${n}`} style={{ borderTop: '1px solid var(--border)' }}
      className="grid grid-cols-2 gap-x-3 gap-y-1 py-2 items-center md:table-row">
      <td className="md:py-2 md:pr-3">
        <button type="button" data-testid={`agent-open-${n}`} disabled={stale}
          onClick={e => onOpen({ id: agent.id, button: e.currentTarget })}
          className="min-h-10 min-w-12 text-left underline disabled:opacity-60"
          style={{ color: 'var(--accent)' }}>
          {n}
        </button>
      </td>
      <td data-testid={`agent-status-${n}`} className="text-right md:text-left md:pr-3">
        {agent.status}
      </td>
      <td data-testid={`agent-sponsor-${n}`} className="col-span-2 md:pr-3">
        <span className="md:hidden" aria-hidden="true" style={muted}>Responsible · </span>
        {sponsorLabel(agent, users)}
      </td>
      <td data-testid={`agent-ceiling-${n}`} className="md:pr-3">
        <span className="md:hidden" aria-hidden="true" style={muted}>Environment limit · </span>
        {agent.env_ceiling}
      </td>
      <td data-testid={`agent-taint-${n}`} className="text-right md:text-left md:pr-3">
        <span className="md:hidden" aria-hidden="true" style={muted}>Extra review · </span>
        {agent.tainted ? 'tainted' : '—'}
      </td>
      <td className="col-span-2 md:pr-3" style={muted}>
        <span className="md:hidden" aria-hidden="true">Allowed work · </span>
        {agent.profile}
        {unknownProfile(agent, profiles) && (
          <span data-testid={`agent-profile-warning-${n}`} className="ml-2 text-xs"
            title="Every agent_* request is refused until an admin sets a shipped profile"
            style={{ color: 'var(--yellow)' }}>
            profile not recognised
          </span>
        )}
      </td>
    </tr>
  )
}

function AgentTable({ list, users, onOpen }) {
  const data = list.data
  if (!data) return null
  if (!data.items.length) {
    if (!list.fresh) return null
    return (
      <div data-testid="agents-empty" className="rounded-lg p-4 text-sm"
        style={{ ...card, ...muted }}>
        No agents yet. A coding agent can read what pg_sage knows and ask for changes.
        It can never approve one.
      </div>
    )
  }
  return (
    <div className="rounded-lg p-4 mb-4 overflow-x-auto" style={card}>
      <table data-testid="agents-table" className="block md:table w-full text-sm text-left"
        style={{ color: 'var(--text-primary)' }}>
        <thead className="sr-only md:not-sr-only" style={muted}>
          <tr><th scope="col">Name</th>
            <th scope="col">Status</th>
            <th scope="col">Responsible person</th>
            <th scope="col">Environment limit</th>
            <th scope="col">Extra review</th>
            <th scope="col">Allowed work</th></tr>
        </thead>
        <tbody className="block md:table-row-group">
          {data.items.map(a => <AgentRow key={a.id} agent={a} users={users}
            stale={!list.fresh} profiles={data.profiles} onOpen={onOpen} />)}
        </tbody>
      </table>
      {list.fresh && data.next && (
        <div className="mt-3">
          <Button testId="agents-more" onClick={list.more}>Load more</Button>
        </div>
      )}
    </div>
  )
}

function Workspace({ user, databases, link }) {
  const admin = user.role === 'admin'
  const list = useAgentRead(readAgents)
  const sponsors = useAgentRead(readSponsors, admin)
  const freezes = useAgentRead(readFreezes)
  const [open, setOpen] = useState(link?.id ? link : null)
  const users = sponsors.fresh ? sponsors.data : []
  const directory = list.data
  const control = freezes.fresh ? 'ready' : ['timeout', 'unknown'].includes(freezes.error)
    ? 'uncertain' : freezes.pending ? 'checking' : 'unavailable'
  const changed = () => {
    list.reload()
    freezes.reload()
  }
  const refresh = () => {
    setOpen(null)
    changed()
    if (admin) sponsors.reload()
  }
  const close = () => {
    setOpen(null)
    open?.button?.focus()
  }
  return <div data-testid="agents-page" className="break-words"
    style={{ overflowWrap: 'anywhere' }}>
    <Status list={list} sponsors={sponsors} freezes={freezes} admin={admin} refresh={refresh} />
    {admin && <ConnectAgent access={directory?.connection} databases={databases}
      onChange={list.reload} />}
    {admin && <KillSwitch agents={list.fresh ? directory.items : []} control={control}
      databases={databases} partial={!!directory?.next} onKilled={refresh} />}
    <FreezeBanner freezes={freezes} isAdmin={admin} onChanged={changed} />
    <AgentTable list={list} users={users} onOpen={setOpen} />
    {open && list.fresh && !directory.items.some(a => a.id === open.id) &&
      <p data-testid="agent-link-problem" role="status">{directory.next
        ? 'This agent is outside this page. Load more to continue.'
        : 'This agent does not exist.'}</p>}
    {open && !list.error && directory?.items.some(a => a.id === open.id) &&
      <AgentDetail key={open.id} agentId={open.id} link={open} user={user} databases={databases}
        users={users} profiles={directory.profiles} retireGraceDays={directory.retireGraceDays}
        control={control} onChanged={changed} onClose={close} />}
    {admin && directory && !directory.connection && !list.error && users.length > 0 &&
      <fieldset disabled={list.pending} className="min-w-0">
        {control !== 'ready' && <p className="text-sm mb-2" style={muted}>
          Create registers an identity only. It cannot enable agent controls or grant access.
        </p>}
        <CreateAgentForm users={users} profiles={directory.profiles} onCreated={list.reload} />
      </fieldset>}
  </div>
}

export function AgentsPage({ user, databases = [], link }) {
  if (!['admin', 'operator'].includes(user?.role)) return null
  return <Workspace link={link} key={user.role + '/' + user.id} user={user} databases={databases} />
}
