// An agent's grants and grant requests on one database (spec §6.6; G1:
// every grant is L2, operator-approved). Operators approve or deny a
// request and revoke a grant; a refusal shows its reason and the exact
// statement to run.
import { useEffect, useRef, useState } from 'react'
import { useAPI } from '../../hooks/useAPI'
import { useConfirm } from '../../hooks/useConfirm'
import { agentGrantsURL, decideRequest, grantRequestsURL, revokeGrant } from './agentsApi'
import { Button, ErrorBox, Section, inputStyle, muted, when } from './ui'

function useGrants(agentID, database) {
  const grants = useAPI(agentGrantsURL(agentID, database), 0)
  const requests = useAPI(grantRequestsURL(agentID, database), 0)
  return {
    grants: grants.data?.items || [], requests: requests.data?.items || [],
    error: grants.error || requests.error,
    loaded: !grants.loading && !requests.loading,
    reload: () => Promise.all([grants.refetch(), requests.refetch()]),
  }
}

function objectsText(objects) {
  return (objects || []).map(o => (o.columns?.length
    ? `${o.object} (${o.columns.join(', ')})` : o.object)).join('; ')
}

function GrantRow({ g, onRevoke, busy }) {
  return (
    <li data-testid={`agent-grant-${g.id}`} className="text-sm mb-1"
      style={{ color: 'var(--text-primary)' }}>
      {g.capability}: {g.privileges.join(', ')} on {g.object}
      {g.columns?.length ? ` (${g.columns.join(', ')})` : ''}, {g.state}, expires{' '}
      {when(g.expires_at)}
      {g.revoke_detail && <span style={muted}> — {g.revoke_detail}</span>}
      {g.state === 'active' && (
        <span className="ml-2">
          <Button testId={`agent-grant-revoke-${g.id}`} onClick={() => onRevoke(g)}
            disabled={busy}>
            Revoke
          </Button>
        </span>
      )}
    </li>
  )
}

function RequestRow({ r, onDecide, busy }) {
  const reviewed = /^[a-f0-9]{64}$/.test(r.request_hash)
  return (
    <li tabIndex={-1} data-testid={`agent-request-${r.id}`} className="text-sm mb-1"
      style={{ color: 'var(--text-primary)' }}>
      #{r.id} {r.capability} on {objectsText(r.objects)} for {r.duration_minutes} min:{' '}
      &ldquo;{r.reason}&rdquo; ({r.status})
      {r.status === 'pending' && (
        <span className="ml-2 inline-flex gap-2">
          <Button testId={`agent-request-approve-${r.id}`} disabled={busy || !reviewed}
            onClick={() => onDecide(r, 'approve')}>Approve</Button>
          <Button testId={`agent-request-deny-${r.id}`} disabled={busy || !reviewed}
            onClick={() => onDecide(r, 'deny')}>Deny</Button>
          {!reviewed && <span>Reload to review this request.</span>}
        </span>
      )}
    </li>
  )
}

function useActions(agent, database, reload) {
  const agentID = agent.id
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(null)
  const { askConfirm, dialog } = useConfirm()
  async function run(fn) {
    setBusy(true)
    setError(null)
    try {
      await fn()
      await reload()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }
  const revoke = async g => {
    const ok = await askConfirm({
      title: `Revoke grant #${g.id} on ${g.object}`, action: 'Revoke', database,
      consequence: 'The agent loses this grant now.',
    })
    if (ok) run(() => revokeGrant(agentID, database, g.id))
  }
  const decide = async (r, verb) => {
    const approve = verb === 'approve'
    const title = `${approve ? 'Give' : 'Deny'} agent ${agent.name} ${r.capability} access to ` +
      `${objectsText(r.objects)} on ${database} for ${r.duration_minutes} minutes?`
    const ok = await askConfirm({
      title, action: approve ? 'Approve' : 'Deny', database,
      consequence: approve ? 'Access starts immediately.' : 'This closes the access request.',
    })
    if (ok) run(() => decideRequest(agentID, database, r.id, verb, r.request_hash))
  }
  return { busy, error, revoke, decide, dialog }
}

function GrantLists({ list, actions }) {
  if (list.error) {
    return (
      <p data-testid="agent-grants-unavailable" className="text-sm" style={muted}>
        Grants are unavailable here: {list.error}
      </p>
    )
  }
  if (!list.loaded) return null
  return (
    <>
      <ErrorBox testId="agent-grants-error" error={actions.error} />
      <h4 className="text-xs mb-1" style={muted}>Grants</h4>
      {list.grants.length === 0
        ? <p className="text-sm mb-2" style={muted}>No grants on this database.</p>
        : (
          <ul data-testid="agent-grants" className="mb-3">
            {list.grants.map(g => <GrantRow key={g.id} g={g} busy={actions.busy}
              onRevoke={actions.revoke} />)}
          </ul>
        )}
      <h4 className="text-xs mb-1" style={muted}>Requests</h4>
      {list.requests.length === 0
        ? <p className="text-sm" style={muted}>No requests on this database.</p>
        : (
          <ul data-testid="agent-requests">
            {list.requests.map(r => <RequestRow key={r.id} r={r} busy={actions.busy}
              onDecide={actions.decide} />)}
          </ul>
        )}
    </>
  )
}

function GrantsOn({ agent, databases, link }) {
  const [selected, setDatabase] = useState(link?.database || databases[0])
  if (link?.database && !databases.includes(link.database)) {
    return <p role="alert">The linked database is unavailable.</p>
  }
  const database = databases.includes(selected) ? selected : databases[0]
  return (
    <>
      <select data-testid="agent-grants-database" value={database} aria-label="Database"
        onChange={e => setDatabase(e.target.value)}
        className="px-2 py-1 rounded text-sm mb-3" style={inputStyle}>
        {databases.map(d => <option key={d} value={d}>{d}</option>)}
      </select>
      <GrantsFor key={database} database={database} agent={agent}
        request={database === link?.database ? link.request : ''} />
    </>
  )
}

function GrantsFor({ agent, database, request }) {
  const list = useGrants(agent.id, database)
  const actions = useActions(agent, database, list.reload)
  const region = useRef(null)
  const match = request && list.requests.some(r => String(r.id) === request)
  useEffect(() => {
    if (!match || !list.loaded || list.error) return
    const row = [...region.current.querySelectorAll('li[data-testid]')].find(
      li => li.dataset.testid === 'agent-request-' + request)
    row?.focus()
  }, [request, match, list.loaded, list.error])
  return <div ref={region}>
    {request && !match && list.loaded && !list.error &&
      <p role="status">That access request is unavailable on this database.</p>}
    <GrantLists list={list} actions={actions} />{actions.dialog}
  </div>
}

export function AgentGrants({ agent, databases, link }) {
  return (
    <Section title="Grants" testId="agent-grants-section">
      {databases.length === 0 ? (
        <p data-testid="agent-grants-unavailable" className="text-sm" style={muted}>
          No monitored database to show grants for.
        </p>
      ) : <GrantsOn link={link} key={agent.id} agent={agent} databases={databases} />}
    </Section>
  )
}
