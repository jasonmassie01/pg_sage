import { useState } from 'react'
import { matches, registrationID as validID } from './observeInventory'
import { useDiscovery } from './useDiscovery'
import { Stamp, VisitDetails } from './VisitDetails'

const muted = { color: 'var(--text-secondary)' }
const warning = { color: 'var(--yellow)' }
const field = {
  background: 'var(--bg-card)', border: '1px solid var(--border)', color: 'var(--text-primary)',
}
const batch = 25

export function DiscoveredDatabases({ registrationID = '' }) {
  const invalid = registrationID !== '' && !validID(registrationID)
  return <section className="space-y-3 text-sm" data-testid="discovered-databases">
    {registrationID !== '' && <a className="underline" href="#/manage-databases?tab=discovered">
      All visits</a>}
    {invalid
      ? <p role="alert">Invalid database registration link. Open the visit from the fleet.</p>
      : <Observation key={registrationID} id={registrationID} />}
  </section>
}

function Observation({ id }) {
  const { snapshot, refresh, receipt, ...actions } = useDiscovery(id)
  const [query, setQuery] = useState('')
  const [limit, setLimit] = useState(batch)
  if (snapshot?.unavailable) return <p data-testid="discovery-unavailable" style={muted}>
    Discovery needs a fleet control database with fleet.discovery enabled.
  </p>
  return <>
    <div className="flex items-center gap-3 flex-wrap">
      <h2 className="text-base font-semibold">{id ? 'Registration ' + id : 'Discovery & visits'}</h2>
      {snapshot?.feed && <p style={muted}>As of <Stamp value={snapshot.feed.as_of} /></p>}
      <button className="ml-auto rounded px-3 py-2 disabled:opacity-60" style={field}
        disabled={!snapshot || actions.pending} onClick={refresh}>Refresh</button>
    </div>
    {receipt?.message && <p className="font-medium" role="status">
      {receipt.name} · {receipt.message} {receipt.expires && <Stamp value={receipt.expires} />}
    </p>}
    {receipt?.error && <p role="alert" style={warning}>{receipt.error}</p>}
    {!snapshot && <p role="status">Reading registration records…</p>}
    {snapshot?.error && <p role="alert" style={warning}>{snapshot.error}</p>}
    {snapshot?.incomplete && <p style={warning}>
      Incomplete visit evidence. {snapshot.feed?.truncated && 'Some registrations are omitted.'}
    </p>}
    <SourceErrors sources={snapshot?.sources} />
    {snapshot && <VisitList snapshot={snapshot} pinned={Boolean(id)}
      locked={!!receipt?.error || snapshot.stale}
      {...actions} query={query} setQuery={setQuery} limit={limit} setLimit={setLimit} />}
    <Guide feed={snapshot?.feed} />
  </>
}

function SourceErrors({ sources = [] }) {
  const failing = sources.filter(s => s.last_error)
  if (!failing.length) return null
  return <div data-testid="discovery-source-errors" style={warning}>
    {failing.map(s => <p key={s.source}>
      Discovery failed for {s.source}. Previously discovered records are retained.</p>)}
  </div>
}

function VisitList({ snapshot, pinned, query, setQuery, limit, setLimit, ...props }) {
  if (!snapshot.rows.length) {
    if (snapshot.error || snapshot.incomplete) return null
    return <p data-testid="discovered-empty" style={muted}>Nothing discovered yet.</p>
  }
  const needle = query.toLowerCase().trim()
  const rows = snapshot.rows.filter(item => matches(item, needle))
  const urgent = rows.filter(item => item.weight === 3).length
  return <>
    {!pinned && <div className="flex gap-3 items-center flex-wrap">
      <input type="search" className="rounded-lg px-3 py-2 w-full sm:max-w-xs" style={field}
        aria-label="Search visits and discoveries" placeholder="Database, ID, owner or source"
        value={query} onChange={event => { setQuery(event.target.value); setLimit(batch) }} />
      <span role="status">{rows.length} records · {urgent} high priority</span>
    </div>}
    {!rows.length && <p>No match in the loaded records.</p>}
    <ol data-testid="discovered-table" className="space-y-3">
      {rows.slice(0, limit).map((item, i) =>
        <VisitDetails item={item} pinned={pinned} key={[item.id, item.reg, i].join('-')}
          at={snapshot.feed?.as_of} {...props} />)}
    </ol>
    {rows.length > limit &&
      <button className="px-3 py-2 rounded-lg" style={field} onClick={() => setLimit(limit + batch)}>
        Show more ({rows.length - limit} remaining)</button>}
  </>
}

function Guide({ feed }) {
  return <details style={muted}>
    <summary className="cursor-pointer">How visits, access checks and expiry work</summary>
    <div className="space-y-1 mt-2">
      <p>pg_sage makes periodic read-only visits to databases without a permanent connection.
        Refresh reads stored evidence.
        It never opens a connection to these databases.</p>
      {feed?.interval_seconds > 0 && feed?.stale_after_seconds > 0 &&
        <p>Rounds pause {feed.interval_seconds / 60} minutes between runs.
          Readings become stale after {feed.stale_after_seconds / 60} minutes.</p>}
      <p>Unknown means current exposure could not be confirmed. Earlier access issues stay visible
        until a complete check clears them. Review permissions with the owner.</p>
      <p>At expiry an unadopted registration is disabled. Adoption removes the expiry
        and the discovery trust restriction. It does not raise trust.</p>
    </div>
  </details>
}
