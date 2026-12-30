import { useEffect, useRef, useState } from 'react'
import { CopyHandoff } from '../components/CopyHandoff'
import { jsonWrite, parseError } from '../lib/api'
import { queueID } from './actions/cardBinding'
import { aliasProblem } from './databases/databaseAlias'

const verdict = { risky: 'Risky', review: 'Needs a look', safe: 'Safe' }
const items = rows => Array.isArray(rows) ? rows.filter(Boolean) : []

function Statement({ row, children }) {
  const known = row.status === 'known'
  const hazards = items(row.hazards)
  const advice = [...hazards, ...items(row.annotations)]
  const missing = hazards.some(h => h.size_known === false)
  const safe = known && !missing && row.verdict === 'safe' &&
    !row.lock_timeout_missing && !row.validation
  const label = row.verdict === 'risky' ? verdict.risky : safe ? verdict.safe : verdict.review
  const alternative = known && !children && (row.guarded_rewrite ||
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
    {children}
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
  return { ...result, reviewedSQL: sql }
}

function pendingValidation(report, database, sql) {
  if (!database || report?.requested_database !== database || report.reviewedSQL !== sql ||
      report.statements.length !== 1 || !Number.isInteger(report.pg_version) ||
      report.pg_version < 180000 || report.pg_version >= 200000) return null
  const [row] = report.statements
  const v = row.validation
  const text = value => typeof value === 'string' && value.trim()
  if (row.index !== 1 || row.status !== 'known' || v?.state !== 'pending' ||
      !text(v.target) || !text(v.column) || !Number.isInteger(v.bytes) ||
      v.bytes < 0 || v.bytes > 16 * 1024 * 1024 ||
      typeof v.proof !== 'string' || !/^[a-f0-9]{64}$/.test(v.proof)) return null
  return v
}

const uncertain = 'Could not confirm the request. Check Changes before trying again.'

async function requestValidation(report, proof, signal) {
  const { requested_database: database, reviewedSQL: sql } = report
  const res = await jsonWrite('POST', '/api/v1/migrations/validation',
    { database, sql, proof }, { signal, cache: 'no-store' })
  if (!res.ok) throw await parseError(res)
  const body = await res.json()
  const queue = queueID(body?.queue_id)
  if (res.status !== 201 || body?.database !== database || !queue ||
      body.error != null || body.executed || body.execution_started) throw new Error(uncertain)
  return { report, queue }
}

function requestFailure(err) {
  if (err.status >= 400 && err.status < 500 && err.serverMessage) {
    return err.retryAfterMs ? err.message : err.serverMessage
  }
  return uncertain
}

function useReview(database, sql) {
  const [state, set] = useState({})
  const latest = useRef(null)
  const { report } = state
  const validation = pendingValidation(report, database, sql)
  function clear() {
    latest.current?.abort()
    latest.current = null
    set({})
  }
  useEffect(() => () => {
    latest.current?.abort()
    latest.current = null
  }, [])
  async function run(task, prior) {
    if (latest.current) return
    const controller = new AbortController()
    latest.current = controller
    const timer = setTimeout(() => controller.abort(), 30000)
    set({ busy: true, report: prior })
    try {
      const result = await task(controller.signal)
      if (controller.signal.aborted) throw new DOMException('Cancelled', 'AbortError')
      if (latest.current === controller) set(result)
    } catch (err) {
      if (latest.current !== controller) return
      const error = controller.signal.aborted ? 'The check did not finish. Try again.' : err.message
      set({ report: prior, error: prior ? requestFailure(err) : error })
    } finally {
      clearTimeout(timer)
      if (latest.current === controller) latest.current = null
    }
  }
  function check() {
    if (!database) return set({ error: 'Choose a database.' })
    if (!sql.trim()) return set({ error: 'Paste some SQL first.' })
    if (new TextEncoder().encode(sql).byteLength > 100000) {
      return set({ error: 'This is too long. Paste at most 100 KB.' })
    }
    return run(async signal => ({ report: await review(database, sql, signal) }))
  }
  function propose() {
    if (!validation || state.queue || state.error) return
    return run(signal => requestValidation(report, validation.proof, signal), report)
  }
  return { ...state, validation, check, clear, propose }
}

function ValidationRequest({ review }) {
  const { validation, report, queue, error, busy, propose } = review
  const database = report.requested_database
  const query = queue && new URLSearchParams({ tab: 'pending', queue, database })
  const column = '"' + validation.column.replaceAll('"', '""') + '"'
  return <div className="space-y-2 border-t pt-3">
    <h4 className="font-semibold">Validate NOT NULL on {database}</h4>
    <pre className="whitespace-pre-wrap break-words">{validation.target}</pre>
    <p>Validation requires separate approval in Changes. If approved, pg_sage scans the table
      ({validation.bytes.toLocaleString()} bytes) for NULLs in{' '}
      <code className="whitespace-pre-wrap break-words">{column}</code>.
      It leaves all rows unchanged.</p>
    <p>pg_sage takes a SHARE UPDATE EXCLUSIVE lock without waiting. Other schema changes may wait.
      The time limit is 1.2 seconds or less under a stricter policy.
      There is no automatic undo.</p>
    {error ? <p role="alert">{error}</p> : queue ? <p role="status">
      Validation requested. <a className="underline" href={'#/changes?' + query}>
        Review in Changes</a>
    </p> : busy ? <p role="status">Requesting validation…</p> :
      <button className="rounded border min-h-11 px-4 font-semibold"
        type="button" onClick={propose}>Request validation</button>}
  </div>
}

function MigrationEditor({ db, sql, setSQL }) {
  const check = useReview(db, sql)
  return <>
    <label className="block">Paste the SQL of your migration
      <textarea className="w-full p-3 rounded border block font-mono mt-2" rows={8}
        value={sql} spellCheck={false} autoComplete="off"
        onChange={e => { check.clear(); setSQL(e.target.value) }} />
    </label>
    <button className="rounded border min-h-11 px-4 font-semibold" onClick={check.check}
      disabled={check.busy} type="button">Check it</button>
    {check.busy && !check.report && <p role="status">Checking table sizes and locks…</p>}
    {check.error && !check.report && <p role="alert">{check.error}</p>}
    {db && check.report?.requested_database === db && <>
      <p role="status">This was checked against {db}, nothing was run.</p>
      {items(check.report.notes).map((note, i) => <p key={i}>{note}</p>)}
      <ol className="space-y-3">{check.report.statements.map(row =>
        <Statement row={row} key={row.index}>
          {check.validation && <ValidationRequest review={check} />}
        </Statement>)}</ol>
    </>}
  </>
}

export function MigrationCheckPage({ database, databases = [] }) {
  const [name, setName] = useState(aliasProblem(database) ? '' : database)
  const [sql, setSQL] = useState('')
  const counts = new Map()
  for (const row of items(databases)) {
    if (!aliasProblem(row.name)) counts.set(row.name, (counts.get(row.name) || 0) + 1)
  }
  const choices = [...counts.keys()].filter(n => counts.get(n) === 1)
  const db = counts.get(name) === 1 ? name : ''
  return <section className="max-w-3xl space-y-4 text-sm">
    <h2 className="text-xl font-semibold">Check a migration</h2>
    <p>Check for locks and other risks against your tables. Checking never runs your SQL.
      Leave out passwords and customer data.</p>
    <label className="block">Database
      <select className="ml-2 rounded border p-2" aria-label="Database" value={db}
        onChange={e => setName(e.target.value)}>
        <option value="">Choose a database</option>
        {choices.map(n => <option key={n}>{n}</option>)}
      </select>
    </label>
    {/* A selection or inventory change retires the review but keeps the pasted SQL. */}
    <MigrationEditor key={db} db={db} sql={sql} setSQL={setSQL} />
    <p>In your deployment checks, use <code>pg_sage lint-migration --file FILE</code>.</p>
  </section>
}
