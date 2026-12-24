import { useEffect, useRef, useState } from 'react'
import { CopyHandoff } from '../components/CopyHandoff'
import { jsonWrite, parseError } from '../lib/api'
import { aliasProblem } from './databases/databaseAlias'

const verdict = { risky: 'Risky', review: 'Needs a look', safe: 'Safe' }
const items = rows => Array.isArray(rows) ? rows.filter(Boolean) : []

function Statement({ row }) {
  const known = row.status === 'known'
  const hazards = items(row.hazards)
  const advice = [...hazards, ...items(row.annotations)]
  const missing = hazards.some(h => h.size_known === false)
  const safe = known && !missing && row.verdict === 'safe' && !row.lock_timeout_missing
  const label = row.verdict === 'risky' ? verdict.risky : safe ? verdict.safe : verdict.review
  const alternative = known && (row.guarded_rewrite ||
    advice.find(item => item.safe_alternative)?.safe_alternative)
  const note = known ? row.note :
    `pg_sage cannot read the statement on line ${row.line || 1}. Check its spelling.`
  return <li className="rounded border p-4 space-y-2">
    <h3 className="font-semibold"><span>{label}</span> · Statement {row.index}</h3>
    {note && <p>{note}</p>}
    {missing && <p>The table size could not be checked.</p>}
    {safe && !advice.length && <p>No known risk found by these checks.</p>}
    {advice.map((item, i) => <p key={i}>{item.description}</p>)}
    {row.statement && <details>
      <summary>Statement</summary><pre className="overflow-auto">{row.statement}</pre>
    </details>}
    {typeof alternative === 'string' && <div className="space-y-2">
      <strong>Review this alternative</strong>
      <pre className="whitespace-pre-wrap break-words">{alternative}</pre>
      <CopyHandoff text={alternative} label="Copy" />
    </div>}
  </li>
}

async function review(database, sql, signal) {
  const res = await jsonWrite('POST', '/api/v1/migrations/lint', { database, sql },
    { signal, cache: 'no-store' })
  if (!res.ok) throw await parseError(res)
  const result = await res.json()
  if (result?.requested_database !== database || result.static !== false ||
    !items(result.statements).length ||
    result.statements.some(row => !row || !Number.isInteger(row.index))) {
    throw new Error('The response did not confirm this database and its statements. Try again.')
  }
  return result
}

function useReview(database, sql) {
  const [state, set] = useState({})
  const latest = useRef(null)
  function clear() {
    latest.current?.abort()
    latest.current = null
    set({})
  }
  useEffect(() => () => latest.current?.abort(), [])
  async function check() {
    clear()
    if (!database) return set({ error: 'Choose a database.' })
    if (!sql.trim()) return set({ error: 'Paste some SQL first.' })
    if (new TextEncoder().encode(sql).byteLength > 100000) {
      return set({ error: 'This is too long. Paste at most 100 KB.' })
    }
    const controller = new AbortController()
    latest.current = controller
    const timer = setTimeout(() => controller.abort(), 30000)
    set({ busy: true })
    try {
      const report = await review(database, sql, controller.signal)
      if (latest.current === controller) set({ report })
    } catch (err) {
      if (latest.current === controller) set({ error: controller.signal.aborted
        ? 'The check did not finish. Try again.' : err.message })
    } finally { clearTimeout(timer) }
  }
  return { ...state, check, clear }
}

export function MigrationCheckPage({ database, databases = [] }) {
  const [name, setName] = useState(aliasProblem(database) ? '' : database)
  const [sql, setSQL] = useState('')
  const names = databases.filter(db => !aliasProblem(db.name)).map(db => db.name)
  const db = names.includes(name) ? name : ''
  const check = useReview(db, sql)
  return <section className="max-w-3xl space-y-4 text-sm">
    <h2 className="text-xl font-semibold">Check a migration</h2>
    <p>Check for locks and other risks against your tables. pg_sage will never run this SQL.
      Leave out passwords and customer data.</p>
    <label className="block">Database
      <select className="ml-2 rounded border p-2" aria-label="Database" value={db}
        onChange={e => { check.clear(); setName(e.target.value) }}>
        <option value="">Choose a database</option>
        {names.map(n => <option key={n}>{n}</option>)}
      </select>
    </label>
    <label className="block">Paste the SQL of your migration
      <textarea className="w-full p-3 rounded border block font-mono mt-2" rows={8}
        value={sql} spellCheck={false} autoComplete="off"
        onChange={e => { check.clear(); setSQL(e.target.value) }} />
    </label>
    <button className="rounded border min-h-11 px-4 font-semibold" onClick={check.check}
      disabled={check.busy} type="button">Check it</button>
    {check.busy && <p role="status">Checking table sizes and locks…</p>}
    {check.error && <p role="alert">{check.error}</p>}
    {db && check.report?.requested_database === db && <>
      <p role="status">This was checked against {db}, nothing was run.</p>
      {items(check.report.notes).map((note, i) => <p key={i}>{note}</p>)}
      <ol className="space-y-3">{check.report.statements.map(row =>
        <Statement row={row} key={row.index} />)}</ol>
    </>}
    <p>In your deployment checks, use <code>pg_sage lint-migration --file FILE</code>.</p>
  </section>
}
