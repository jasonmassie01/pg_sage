import { useCallback } from 'react'
import { ActivityEvidence } from './ActivityEvidence'
import { agentSnapshot, auditVerdict, summarizeActivity } from './activityData'
import { agentActivity } from './agentsApi'
import { Button, muted, when } from './ui'
import { useAgentRead } from './useAgentRead'

function nextStep(q) {
  if (q.verdict === 'blocked') {
    return q.reason === 'agent_classification'
      ? 'Check data classification and the task with the sponsor before retrying.'
      : 'Check the policy and task with the sponsor before retrying.'
  }
  if (q.reason) return 'Check the failure with the sponsor before retrying.'
  return 'Match the task and time with the sponsor before taking action.'
}

function Latest({ latest }) {
  if (!latest) return <p>No audited requests returned for this interval.</p>
  const { item, q } = latest
  const next = nextStep(q)
  const status = auditVerdict(q)
  return (
    <>
      <p className="text-xs mb-1" style={muted}>Latest observed request · {when(q.at)}</p>
      <p className="font-semibold text-base">
        {item.database} · <strong>{status}</strong>
        {' · '}{q.task_id
          ? <>Task <bdi>{q.task_id}</bdi></> : <>Request #{q.id_text}</>}
      </p>
      <p className="mt-1">{next}</p>
    </>
  )
}

function Missing({ gaps }) {
  if (!gaps.length) return null
  return (
    <div className="mt-2 border-l-2 pl-2" style={{ borderColor: 'var(--accent)' }}>
      <strong>Partial coverage</strong> · {gaps.slice(0, 3).map(g =>
        `${g.database} (${g.reason})`).join(', ')}
      {gaps.length > 3 && <details>
        <summary className="cursor-pointer">Show {gaps.length - 3} more gaps</summary>
        <ul>{gaps.slice(3).map(g =>
          <li key={g.database}>{g.database} ({g.reason})</li>)}</ul>
      </details>}
    </div>
  )
}

function Summary({ snapshot, databases }) {
  const { items, confirmed } = snapshot
  const { latest, live, lost, gaps } = summarizeActivity(snapshot, databases)
  const subject = items.length === 1
    ? `on ${items[0].database}` : `across ${items.length} databases`
  return (
    <div data-testid="agent-activity-summary">
      {!items.length ? (
        <p data-testid="agent-activity-empty">
          No database evidence available. Check the database binding and refresh activity.
        </p>
      ) : (
        <>
          <Latest latest={latest} />
          <p className="mt-2">
            {live} live {live === 1 ? 'session' : 'sessions'} {subject}
          </p>
          <p className="mt-1 text-xs" style={muted}>
            Sessions alone cannot establish cause.
            {snapshot.range && <> Audit as of {when(snapshot.to)}.</>}
          </p>
          {lost > 0 && <p>Role statistics incomplete. See the audited requests.</p>}
        </>
      )}
      {!confirmed && <p>Coverage unconfirmed. The server did not return a complete window.</p>}
      <Missing gaps={gaps} />
    </div>
  )
}

function Snapshot({ id, databases }) {
  const load = useCallback(async signal =>
    agentSnapshot(await agentActivity(id, signal), id), [id])
  const { data, error, fresh, pending, reload } = useAgentRead(load)
  return (
    <section className="rounded-lg p-3 mb-4 text-sm" data-testid="agent-activity"
      style={{ color: 'var(--text-primary)', border: '1px solid var(--border)' }}>
      <div className="flex flex-wrap items-center gap-2 justify-between mb-2">
        <h3 className="font-semibold">Activity</h3>
        <Button onClick={reload} disabled={pending}>Refresh activity</Button>
      </div>
      <div aria-live="polite">
        {pending && <p>Checking audited requests and live sessions…</p>}
        {error && <p role="alert" data-testid="agent-activity-error">
          {error === 'denied' ? 'Activity unavailable. Check your operator access.'
            : 'Could not confirm activity. Check the connection and refresh activity.'}
        </p>}
        {fresh && <Summary snapshot={data} databases={databases} />}
      </div>
      {fresh && data.items.length > 0 && <ActivityEvidence snapshot={data} />}
    </section>
  )
}

export function AgentActivity({ agent, databases = [] }) {
  const key = [agent.id, agent.status, agent.updated_at].join('/')
  return <Snapshot key={key} id={agent.id} databases={databases} />
}
