import { useCallback } from 'react'
import { auditVerdict, appendAudit } from './activityData'
import { agentActivity } from './agentsApi'
import { useAgentRead } from './useAgentRead'
import { Button, muted, when } from './ui'

function AuditRow({ entry }) {
  const { at, id_text: id, reason, row_count: total, step, task_id: task } = entry
  return (
    <li className="mb-2">
      <time dateTime={at} title={at}>{when(at)}</time> · #{id} · <strong>
        {auditVerdict(entry)}
      </strong>
      {task && <> · Task <bdi>{task}</bdi></>}
      {reason && <> · <code>{reason}</code></>}
      {step && <> · Gate {step}</>}
      {total != null && <> · {total} {total === 1 ? 'row' : 'rows'}</>}
    </li>
  )
}

function AuditTrail({ snapshot, item }) {
  const { id, from, to, range } = snapshot
  const { database, database_id: binding } = item
  const read = useCallback(async (signal, prior) => {
    const previous = prior || item
    const params = { database, from, to, cursor: previous.cursor }
    const data = await agentActivity(id, signal, params)
    return appendAudit(data, snapshot, item, previous)
  }, [database, from, id, item, snapshot, to])
  const pages = useAgentRead(read, false)
  const { rows, cursor } = pages.data || item
  const canPage = range && binding && !pages.error
  return (
    <>
      <h5 className="font-semibold">Audited requests · newest first</h5>
      {!rows.length && <p>No requests returned for this interval.</p>}
      <ol className="mt-2">
        {rows.map(q => <AuditRow key={q.id_text} entry={q} />)}
      </ol>
      {cursor && canPage && <Button onClick={pages.more} disabled={pages.pending}>
        {pages.pending ? 'Reading…' : `Older requests for ${database}`}
      </Button>}
      {cursor && !canPage && <p role="alert">
        Older records could not be verified. Use Refresh activity above to start again.
      </p>}
    </>
  )
}

function Sessions({ rows }) {
  return (
    <div className="mb-3">
      <h5 className="font-semibold">Session snapshot · {rows.length}</h5>
      <ul>
        {rows.map(s => (
          <li key={s.pid}>
            PID {s.pid} · {s.role} · {s.state || 'state unknown'}
            {s.query_start && <>
              {s.state === 'active' ? ' · started ' : ' · last query started '}
              {when(s.query_start)}
            </>}
          </li>
        ))}
      </ul>
    </div>
  )
}

function Statements({ item }) {
  const a = item.attribution
  return (
    <div>
      <h5 className="font-semibold">Cumulative role statistics · since the statistics reset</h5>
      <p style={muted}>
        Role totals span a different period. They cannot establish the cause of an incident.
      </p>
      {(!a.complete || a.dropped) && <p data-testid={`agent-activity-dropped-${item.database}`}>
        Statement attribution may be incomplete{a.reason && <> · {a.reason}</>}.
        Use the audit for individual requests.
      </p>}
      <ul className="mt-1">
        {item.statements.map((s, i) => (
          <li key={`${s.role}/${s.query_id}/${i}`} className="mt-2">
            <div>{s.role} · {s.calls} calls · {s.rows} rows</div>
            <code className="text-xs">{s.query}</code>
          </li>
        ))}
      </ul>
    </div>
  )
}

export function ActivityEvidence({ snapshot }) {
  return (
    <details className="mt-2">
      <summary className="cursor-pointer py-2" style={{ color: 'var(--accent)' }}>
        Inspect database evidence ({snapshot.items.length})
      </summary>
      {snapshot.range && <p style={muted}>
        Audit window · {when(snapshot.from)} to {when(snapshot.to)}, end excluded
      </p>}
      {snapshot.items.map(item => (
        <div key={item.database} data-testid={`agent-activity-${item.database}`}
          className="border-t py-3 mt-3" style={{ borderColor: 'var(--border)' }}>
          <h4 className="font-semibold mb-2">{item.database}</h4>
          <AuditTrail snapshot={snapshot} item={item} />
          <Sessions rows={item.sessions} />
          <Statements item={item} />
        </div>
      ))}
    </details>
  )
}
