import { useRef, useState } from 'react'
import { useAPI } from '../../hooks/useAPI'
import { apiSend } from '../../lib/api'
import { formatTime } from '../../lib/time'
import { aliasProblem } from '../../pages/databases/databaseAlias'
import { ConfirmDialog } from '../ConfirmDialog'

function canReview(user) {
  return user?.role === 'admin' || user?.role === 'operator'
}

function positive(value) {
  return Number.isSafeInteger(value) && value > 0
}

function hasText(value) {
  return typeof value === 'string' && value.trim().length > 0
}

// Only echo an exact server offer. In particular, an arbitrary query, a PID
// in incident prose or a historical script must never create a live button.
function valid(row, database, databases) {
  if (!row || aliasProblem(row.database) || !databases.some(d => d?.name === row.database) ||
    (database !== 'all' && database !== row.database)) return false
  if (![row.finding_id, row.pid, row.waiter_pid, row.waiting].every(positive) ||
    row.pid === row.waiter_pid || !hasText(row.signal_generation) || !hasText(row.role) ||
    ![row.app_name, row.relation].every(v => v == null || typeof v === 'string') ||
    ![row.backend_start, row.query_start].every(v =>
      hasText(v) && Number.isFinite(Date.parse(v))) ||
    Date.parse(row.backend_start) > Date.parse(row.query_start)) return false
  const allowed = row.operation === 'terminate' && row.state === 'idle in transaction' ||
    row.operation === 'cancel' && row.state === 'active'
  return allowed && row.sql === 'SELECT pg_' + row.operation + '_backend(' + row.pid + ');'
}

function sameSession(row, issue) {
  if (!issue) return true
  if (issue.database_name !== row.database || issue.state !== 'open' ||
    !Array.isArray(issue.source_ids) || !issue.source_ids.includes(String(row.finding_id))) {
    return false
  }
  const target = issue.evidence?.[0]?.detail?.signal_target
  return target?.pid === row.pid && target.backend_start === row.backend_start &&
    target.query_start === row.query_start
}

export function IssueSessionReviews({ user, issue }) {
  const database = issue.database_name
  const allowed = canReview(user) && !aliasProblem(database) && issue.state === 'open' &&
    issue.evidence?.[0]?.detail?.signal_target
  const url = allowed ? '/api/v1/home?database=' + encodeURIComponent(database) : null
  const query = useAPI(url, 30000)
  if (!allowed) return null
  if (query.stale || query.error) {
    return <p role="alert">Could not confirm the current session.{' '}
      <button type="button" className="underline" onClick={() => query.refetch()}>
        Check again
      </button>
    </p>
  }
  return <SessionReviews user={user} query={query} issue={issue}
    database={database} databases={[{ name: database }]} />
}

export function SessionReviews({ user, query, database, databases, issue }) {
  const rows = query.data?.session_reviews ?? []
  if (!canReview(user) || query.stale || query.error || !Array.isArray(rows)) return null
  const offers = rows.filter(row => valid(row, database, databases) && sameSession(row, issue))
  const scope = JSON.stringify([database, databases.map(d => d?.name), user.id, issue?.id])
  return <ReviewList key={scope} rows={offers} refetch={query.refetch} />
}

function reviewId(row) {
  return JSON.stringify([row.database, row.finding_id, row.signal_generation])
}

function ReviewList({ rows, refetch }) {
  const [receipts, setReceipts] = useState(new Map())
  function record(row, error) {
    setReceipts(previous => new Map(previous).set(reviewId(row), { database: row.database, error }))
    if (!error) refetch()
  }
  const active = rows.filter(row => !receipts.has(reviewId(row)))
  if (!active.length && !receipts.size) return null
  return <section aria-label="Sessions holding up work" className="space-y-3">
    {[...receipts].map(([id, { database, error }]) => error
      ? <p key={id} role="alert">{database} · {error} Check Changes before trying again.</p>
      : <p key={id} role="status">{database} · Command sent. Check whether sessions are still
        waiting. <a className="underline" href={'#/changes?database=' +
          encodeURIComponent(database)}>Open Changes</a></p>)}
    {active.map(row => <SessionReview row={row} key={JSON.stringify(row)} record={record} />)}
  </section>
}

function SessionReview({ row, record }) {
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const sent = useRef(false)
  const end = row.operation === 'terminate'
  const action = end ? 'End that session' : 'Stop waiting change'
  const risk = end
    ? 'This closes the idle session. Its unsaved work will be lost. You cannot undo this.'
    : 'This cancels the waiting table change and leaves the session open. '
      + 'You cannot undo this. You may need to retry the migration.'
  const { database, finding_id, signal_generation, sql } = row
  async function submitReview() {
    if (!open || sent.current) return
    sent.current = true
    setBusy(true)
    try {
      const receipt = await apiSend('POST', '/api/v1/actions/execute',
        { database, finding_id, signal_generation, sql })
      if (receipt?.ok !== true || !positive(receipt.action_log_id) ||
        (receipt.database != null && receipt.database !== database)) {
        throw new Error('Could not confirm the result.')
      }
    } catch (err) {
      record(row, err.message || 'Could not confirm the result.')
      return
    }
    record(row)
  }
  return <article className="rounded border p-3 space-y-2 [overflow-wrap:anywhere]"
    style={{ borderColor: 'var(--red)' }}>
    <h3 className="font-semibold">{database} · {row.waiting === 1 ? '1 session is blocked'
      : row.waiting + ' sessions are blocked'}</h3>
    <SessionIdentity row={row} />
    <p className="text-sm">{risk}</p>
    <button type="button" className="min-h-11 underline font-medium" disabled={busy}
      onClick={() => setOpen(true)}>{action}</button>
    <ConfirmDialog open={open} title={action + '?'} database={database} action={action}
      riskTier="high" busy={busy} onConfirm={submitReview} onCancel={() => setOpen(false)}
      consequence={risk} details={<SessionDetails row={row} />} />
  </article>
}

function SessionIdentity({ row }) {
  return <div className="space-y-1">
    <p><strong>Session {row.pid}</strong>
      {row.app_name && <> · <bdi>{row.app_name}</bdi></>} · Role <bdi>{row.role}</bdi>
    </p>
    <p>{row.operation === 'terminate'
      ? 'This idle session has an open transaction that blocks work'
      : 'A waiting table change blocks work'}
      {row.relation && <> on <bdi>{row.relation}</bdi></>}.
    </p>
  </div>
}

function SessionDetails({ row }) {
  return <div className="space-y-2 text-sm [overflow-wrap:anywhere]">
    <SessionIdentity row={row} />
    <p>State · {row.state}</p>
    <p>Connected {formatTime(row.backend_start)} · Work began {formatTime(row.query_start)}</p>
    <p>The server checks the session again before it sends this command.</p>
    <code>{row.sql}</code>
  </div>
}
