import { useEffect, useState } from 'react'
import { useAPI } from '../hooks/useAPI'
import { apiSend } from '../lib/api'
import { formatTime } from '../lib/time'
import { EmptyState } from '../components/EmptyState'
import { QueryState } from '../components/QueryState'
import { ErrorBanner } from '../components/ErrorBanner'

const labels = {
  to_fix: 'To fix', cant_tell: 'Could not check', not_needed: 'Does not apply',
  ok: 'Checked', good: 'Good',
}
const rank = { to_fix: 0, cant_tell: 1, good: 2, ok: 2, not_needed: 3 }
const muted = { color: 'var(--text-secondary)' }
const sorted = rows => [...(rows || [])].sort((a, b) => rank[a.state] - rank[b.state])

export function CheckupPage({ database, user, children }) {
  if (!database || database === 'all') {
    return <div role="status"><EmptyState message="Choose a database to see its check-up." /></div>
  }
  return <div className="space-y-6">
    <Current key={database} database={database} role={user?.role} />
    {children}
  </div>
}

function Current({ database, role }) {
  const [running, setRunning] = useState(false)
  const [problem, setProblem] = useState('')
  const path = '/api/v1/databases/' + encodeURIComponent(database) + '/checkup'
  const query = useAPI(path, 60000)
  const { data, refetch, error } = query
  useEffect(() => {
    if (!data?.running || error || running) return
    const timer = window.setInterval(() => { refetch() }, 3000)
    return () => window.clearInterval(timer)
  }, [data?.running, error, running, refetch])
  async function refresh() {
    if (running) return
    setRunning(true)
    setProblem('')
    try {
      await apiSend('POST', path + '/run', {})
      await refetch()
    } catch (err) {
      setProblem(err.message || 'Could not start this check. Check the connection.')
    } finally {
      setRunning(false)
    }
  }
  return <>
    {problem && <ErrorBanner message={problem} onRetry={refresh} />}
    <QueryState query={query}>
      {data => <CheckupBody data={data} database={database} onRun={refresh}
        pending={running} canRun={!query.error && ['admin', 'operator'].includes(role)} />}
    </QueryState>
  </>
}

export function CheckupBody({ data, database, canRun, onRun, pending }) {
  if (!Array.isArray(data?.areas) || data.areas.some(a => !Array.isArray(a?.checks))) {
    return <p role="status">The current check-up is unavailable. Refresh to try again.</p>
  }
  const busy = pending || data.running
  const when = data.checked_at ? 'Last result ' + formatTime(data.checked_at) : 'No results yet'
  return <section aria-label="Database check-up" className="space-y-4">
    <div className="flex flex-wrap gap-3 items-center justify-between">
      <div>
        <h2 className="font-semibold text-lg break-all">Check-up of {database}</h2>
        <p className="text-xs" style={muted}>{when}</p>
      </div>
      {canRun && <button type="button" disabled={busy} onClick={onRun}
        title="Refresh the database checks. No restore test or AI review will start."
        className="btn btn-secondary">{busy ? 'Checking…' : 'Check again'}</button>}
    </div>
    {data.run?.failed && <p role="alert">The last check did not finish.
      Check collection access and try again.</p>}
    <p role="status">{data.sentence}</p>
    {data.since && <p className="text-sm" style={muted}>
      Over {data.since.days} {data.since.days === 1 ? 'day' : 'days'} ·
      {' '}{data.since.fixed?.length ?? 0} closed · {data.since.new?.length ?? 0} new
    </p>}
    <div className="space-y-3">
      {sorted(data.areas).map(area => <Area key={area.id} area={area} db={database} />)}
    </div>
  </section>
}

function Area({ area, db }) {
  const needs = area.checks.filter(c => c.state === 'to_fix' || c.state === 'cant_tell')
  const state = area.state === 'good' && needs.length ? 'Core checks passed' : labels[area.state]
  return <details open={area.state !== 'good'} className="rounded-lg border p-3"
    style={{ borderColor: 'var(--border)', background: 'var(--bg-card)' }}>
    <summary className="cursor-pointer">
      <strong>{area.name}</strong> · {state}
      {needs.length > 0 && <span className="ml-1 text-sm" style={muted}>({needs.length})</span>}
    </summary>
    <ul className="mt-3 space-y-4">
      {sorted(area.checks).map(c => <Check key={c.id} check={c} db={db} />)}
    </ul>
  </details>
}

function Check({ check: c, db }) {
  return <li className="space-y-1 text-sm break-words">
    <p><strong>{c.name}</strong> · {labels[c.state]}</p>
    {c.state !== 'ok' && <p>{c.text}</p>}
    {c.fix && !c.issue_ids?.length && <p>{c.fix}</p>}
    {c.notes?.map((note, index) => <p key={index} style={muted}>{note}</p>)}
    {c.issue_ids?.map((id, i) => <a key={id} className="underline block"
      href={'#/issue?' + new URLSearchParams({ database: db, id })}>
      Open issue {c.issue_ids.length > 1 ? i + 1 : ''} · {c.name}
    </a>)}
    {c.id === 'backup' && c.state !== 'ok' && <a className="underline"
      href={'#/databases?' + new URLSearchParams({ database: db })}>Review backup details</a>}
    {c.checked_at && <p className="text-xs" style={muted}>Checked {formatTime(c.checked_at)}</p>}
  </li>
}
