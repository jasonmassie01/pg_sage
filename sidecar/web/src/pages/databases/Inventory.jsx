import { useState } from 'react'
import { aliasProblem } from './databaseAlias'
import { formatTime } from '../../lib/time'

function InventoryRow({ db, summary }) {
  const query = new URLSearchParams({ database: db.name })
  const connection = db.status?.connected === true ? 'Connected' :
    db.status?.connected === false ? 'Disconnected' : 'Connection unknown'
  return <li className="rounded border px-3 py-2 flex flex-wrap gap-x-4 items-center">
    <a className="underline font-semibold" href={'#/database?' + query}>{db.name}</a>
    <span className="grow">{summary?.sentence || connection}</span>
    {summary?.last_check && <span>Checked {formatTime(summary.last_check)}</span>}
    <a className="underline" href={'#/issues?' + query}>Issues for {db.name}</a>
  </li>
}

export function Inventory({ fleet, admin }) {
  const [text, setText] = useState('')
  const list = fleet?.data?.databases
  if (fleet?.loading && !list) return <p role="status">Loading databases…</p>
  if (fleet?.error || fleet?.stale || !Array.isArray(list) || list.some(d => aliasProblem(d?.name))
    || new Set(list.map(db => db.name)).size !== list.length) {
    return <p role="alert">We cannot confirm the database list.{' '}
      <button type="button" className="underline" onClick={() => fleet?.refetch()}>Try again</button>
    </p>
  }
  const summary = fleet.data.home?.databases
  const rows = Array.isArray(summary) ? summary : []
  const byName = new Map(rows.map((row, i) => [row.name, { ...row, rank: i }]))
  const order = db => byName.get(db.name)?.rank ?? rows.length
  const filtered = list.filter(db => db.name.toLowerCase().includes(text.trim().toLowerCase()))
    .sort((a, b) => order(a) - order(b) || a.name.localeCompare(b.name))
  return <section aria-label="Monitored databases" className="space-y-3 text-sm">
    <div className="flex flex-wrap items-center gap-4">
      <label>Find a database{' '}
        <input value={text} type="search" className="border rounded px-2 py-1"
          onChange={e => setText(e.target.value)} />
      </label>
      <span role="status">{filtered.length} of {list.length} databases</span>
      {admin && <a href="#/manage-databases" className="underline">Manage registrations</a>}
    </div>
    {filtered.length === 0 && <p>{list.length ? 'No matching databases.' :
      'No databases are visible to this account.'}</p>}
    <ul className="space-y-2">{filtered.map(db =>
      <InventoryRow key={db.name} db={db} summary={byName.get(db.name)} />)}</ul>
  </section>
}
