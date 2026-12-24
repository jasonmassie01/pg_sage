// The server verifies sessions separately from control-store state. An HTTP
// 200 can carry a failed freeze, missing token revocation or unreachable replica.
import { card, muted, when } from './ui'

const text = value => typeof value === 'string' && !!value.trim()
const count = value => Number.isSafeInteger(value) && value >= 0
const date = value => text(value) && Number.isFinite(Date.parse(value))
const distinct = names => new Set(names).size === names.length
const failure = { color: 'var(--red)' }

function replicaOK(row) {
  return text(row?.name) && row.configured === true && row.logins_blocked === true &&
    row.verified === true && !row.error && count(row.backends_terminated)
}

function databaseOK(row) {
  return text(row?.name) && row.verified === true && !row.error &&
    count(row.roles_disabled) && count(row.backends_terminated) &&
    count(row.statements_cancelled) && count(row.approvals_cancelled) &&
    Array.isArray(row.replicas) && row.replicas.every(replicaOK) &&
    distinct(row.replicas.map(r => r.name))
}

function controlOK(r, request, freeze) {
  if (!r || r.control_error || (!freeze && (!count(r.kill_id) || !r.kill_id)) ||
    !count(r.tokens_revoked) || !count(r.approvals_cancelled) ||
    !Array.isArray(r.principals) || !distinct(r.principals) ||
    !r.principals.every(id => text(id) && /^agp_[a-z2-7]{20}$/.test(id))) return false
  if (request.scope === 'principal') {
    return r.principals.length === 1 && r.principals[0] === request.id &&
      (!freeze || r.tokens_revoked === 0)
  }
  return request.scope === 'all' || (!r.principals.length && r.tokens_revoked === 0)
}

function evidence({ report: r, request, databases, freeze }) {
  const target = r?.scope === request.scope && (r.id ?? '') === (request.id ?? '')
  const bound = target && [request.reason, (freeze ? 'freeze: ' : 'kill: ') + request.reason]
    .includes(r.reason)
  const rows = bound && Array.isArray(r.databases) ? r.databases : []
  const expected = request.scope === 'database' ? [request.id] : databases
  const names = rows.map(d => d?.name)
  const complete = rows.length > 0 && rows.length === expected.length &&
    distinct(names) && distinct(expected) && expected.every(name => names.includes(name))
  const control = bound && controlOK(r, request, freeze)
  const finished = bound && date(r.started_at) && date(r.finished_at) &&
    Date.parse(r.finished_at) >= Date.parse(r.started_at)
  const runsKnown = bound && (!Object.hasOwn(r, 'runs_ended') || count(r.runs_ended)) &&
    (!Object.hasOwn(r, 'runs_unconfirmed') || r.runs_unconfirmed === false)
  const verified = runsKnown && control && finished && complete && r.verified === true &&
    rows.every(databaseOK) &&
    rows.reduce((sum, db) => sum + db.approvals_cancelled, 0) === r.approvals_cancelled &&
    (request.scope !== 'database' || rows[0].roles_disabled === 0)
  return { verified, control, rows, finished, bound, runsKnown }
}

function ReplicaLine({ row: r, databaseOnly }) {
  if (!text(r?.name)) return <li>Replica unconfirmed</li>
  return <li data-testid={`kill-replica-${r.name}`} className="text-xs">
    {r.name} ({r.configured ? 'configured replica' : 'unconfigured standby'}) ·{' '}
    {count(r.backends_terminated) && <>{r.backends_terminated} sessions ended · </>}
    {!databaseOnly && (r.logins_blocked === true ? 'logins blocked · ' : 'logins unconfirmed · ')}
    {replicaOK(r) ? 'verified' : 'not verified'}
    {r.configured === false && <span style={muted}> — Check for remaining sessions.</span>}
  </li>
}

function DatabaseLine({ row: db, databaseOnly }) {
  if (!text(db?.name)) return <li>Database unconfirmed</li>
  const details = [
    [db.roles_disabled, 'roles disabled'], [db.backends_terminated, 'sessions ended'],
    [db.statements_cancelled, 'statements cancelled'],
    [db.approvals_cancelled, 'approvals cancelled'],
  ]
  return <li data-testid={`kill-db-${db.name}`} className="text-sm mb-2">
    <strong>{db.name}</strong> · {details.filter(([n]) => count(n))
      .map(([n, label]) => n + ' ' + label).join(', ')} ·{' '}
    {databaseOK(db) ? 'verified' : 'not verified'}
    {db.error && <span style={failure}> — {db.error === 'connection refused'
      ? 'connection refused' : 'Check the database action log.'}</span>}
    {Array.isArray(db.replicas) && db.replicas.length > 0 && <ul className="ml-4 mt-1">
      {db.replicas.map((r, i) => <ReplicaLine key={i} row={r} databaseOnly={databaseOnly} />)}
    </ul>}
  </li>
}

function Summary({ report, request, freeze, verified, control }) {
  if (!verified) return <>
    <strong>{freeze ? 'Freeze' : 'Kill'} not verified everywhere.</strong>{' '}
    {!control && <>Control database steps are unconfirmed. Check freezes and token access. </>}
    {control && !freeze && <>{report.tokens_revoked} tokens revoked. </>}
    Check agent sessions and the action log before deciding what to do next.
  </>
  if (freeze) return <>Freeze verified for {request.id}. Tokens stay valid.</>
  if (request.scope === 'database') return <>Kill verified on {request.id}. Tokens stay valid.</>
  const n = report.principals.length
  return <>Kill verified {request.scope === 'all' ? 'everywhere' : 'for ' + request.id}:{' '}
    {n} {n === 1 ? 'agent' : 'agents'} frozen, {report.tokens_revoked} tokens
    revoked, {report.approvals_cancelled} approvals cancelled.</>
}

export function ContainmentReport({ receipt }) {
  const { report, request, freeze } = receipt
  const { verified, control, rows, finished, bound, runsKnown } = evidence(receipt)
  return <section data-testid={freeze ? 'agent-freeze-report' : 'agents-kill-report'}
    role="status" className="rounded-lg p-3 mb-3 text-sm space-y-2" style={{
      ...card, borderColor: verified ? 'var(--border)' : 'var(--red)' }}>
    <div className="text-xs" style={muted}>Last attempt · {request.id || 'all agents'}
      {finished && <> · <time dateTime={report.finished_at}>{when(report.finished_at)}</time></>}
    </div>
    <p style={{ color: 'var(--text-primary)' }}>
      <Summary {...{ report, request, freeze, verified, control }} />
    </p>
    {bound && count(report.runs_ended) && <p>
      {report.runs_ended} {report.runs_ended === 1 ? 'run' : 'runs'} ended.
    </p>}
    {bound && !runsKnown && <p style={failure}>
      Some runs could still be active. Check agent activity before restoring access.
    </p>}
    <ul>{rows.map((db, i) => <DatabaseLine key={i} row={db}
      databaseOnly={request.scope === 'database'} />)}</ul>
  </section>
}
