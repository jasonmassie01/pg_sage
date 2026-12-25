import { useState } from 'react'
import { useAPI } from '../../hooks/useAPI'
import { QueryState } from '../../components/QueryState'
import { formatTime } from '../../lib/time'
import { SourceStatus } from './SourceStatus'
import { CasesHealthNotes } from './CasesHealthNotes'

const labels = new Map([['now', 'Act now'], ['plan', 'Plan'], ['tidy', 'Tidy up'], ['note', 'Note']])

export function IssuesByPriority({ database }) {
  const [search, setSearch] = useState('')
  const [filters, setFilters] = useState({ q: '', urgency: '' })
  const [trail, setTrail] = useState([])
  const params = new URLSearchParams({ limit: '100' })
  if (database && database !== 'all') params.set('database', database)
  const list = '#/issues' + (params.has('database')
    ? '?database=' + encodeURIComponent(database) : '')
  if (filters.q) params.set('q', filters.q)
  if (filters.urgency) params.set('urgency', filters.urgency)
  if (trail.length) params.set('after', trail.at(-1))
  const query = useAPI('/api/v1/issues?' + params, 60000)
  const update = value => { setTrail([]); setFilters(value) }
  return <section className="space-y-4">
    <a href={list} className="underline">All issues and investigations</a>
    <form className="flex gap-2 flex-wrap items-end"
      onSubmit={e => { e.preventDefault(); update({ ...filters, q: search.trim() }) }}>
      <label>Search issues
        <input className="block border rounded px-3 min-h-11 w-full"
          value={search} maxLength={200} onChange={e => setSearch(e.target.value)} />
      </label>
      <label>When
        <select value={filters.urgency} className="block border rounded px-3 min-h-11"
          onChange={e => update({ ...filters, urgency: e.target.value })}>
          <option value="">Any time</option>
          {[...labels].map(([key, label]) => <option key={key} value={key}>{label}</option>)}
        </select>
      </label>
      <button className="rounded border px-3 min-h-11">Search</button>
    </form>
    {!!trail.length && <button type="button" className="underline"
      onClick={() => setTrail([])}>First page</button>}
    <QueryState query={query}>{data => <IssueResults data={data} database={database}
      trail={trail} setTrail={setTrail} />}</QueryState>
  </section>
}

function IssueResults({ data, database, trail, setTrail }) {
  const rows = data?.issues
  if (!Array.isArray(rows) || rows.some(row => !row?.database || !row.id ||
    (database !== 'all' && row.database !== database))) {
    return <p role="alert">The issue list is incomplete or belongs to a different database.</p>
  }
  const groups = new Map()
  for (const item of rows) {
    const key = JSON.stringify([item.database, item.urgency, item.title])
    if (!groups.has(key)) groups.set(key, [])
    groups.get(key).push(item)
  }
  return <>
    <CasesHealthNotes unavailable={data.unavailable} truncated={data.truncated} />
    {data.capped && <p role="status">Only the 5,000 most urgent issues are listed.</p>}
    <p role="status">{rows.length} of {data.total} returned issues · Page {trail.length + 1}</p>
    {!rows.length && (data.source_states?.length
      ? <SourceStatus states={data.source_states} />
      : <p>Nothing matched in the checks that answered. Try fewer filters.</p>)}
    {[...groups].map(([key, items]) => <IssueGroup key={key} items={items} />)}
    <div className="flex flex-wrap gap-6">
      {!!trail.length && <button type="button" className="underline"
        onClick={() => setTrail(trail.slice(0, -1))}>Previous page</button>}
      {data.next && <button type="button" className="underline"
        onClick={() => setTrail([...trail, data.next])}>Next page</button>}
    </div>
  </>
}

function IssueGroup({ items }) {
  if (items.length <= 5) return items.map(item => <IssueLink key={item.id} item={item} />)
  return <details className="rounded border p-3" style={{ borderColor: 'var(--border)' }}>
    <summary className="cursor-pointer">
      {items.length} related issues on {items[0].database} · {items[0].title}
    </summary>
    {items.map(item => <IssueLink key={item.id} item={item} />)}
  </details>
}

function IssueLink({ item }) {
  const target = new URLSearchParams({ database: item.database, id: item.id })
  return <article className="py-3 border-b space-y-1" style={{ borderColor: 'var(--border)' }}>
    <p className="text-sm">{item.database} · {labels.get(item.urgency || 'note')}
      {item.by && <> by {formatTime(item.by)}</>}{item.horizon && <> · {item.horizon}</>}</p>
    <a className="underline font-semibold name" href={'#/issue?' + target}>{item.title}</a>
    {item.object && <p className="text-sm name">{item.object}</p>}
    <p>{item.effect}</p>
  </article>
}
