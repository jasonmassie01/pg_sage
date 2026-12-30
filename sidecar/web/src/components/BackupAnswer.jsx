import { useEffect, useRef, useState } from 'react'
import { useAPI } from '../hooks/useAPI'
import { jsonWrite, uncachedGet } from '../lib/api'
import { RecoverabilityPanel } from './RecoverabilityPanel'

const label = { ok: 'OK', unchecked: 'Not checked', unknown: 'Not known', plan: 'Plan' }
const people = { host: 'My host does it', own: 'My own script or tool does it',
  nobody: 'Nobody does it', unsure: 'I am not sure' }
const field = 'rounded border p-2 bg-transparent'
const button = 'rounded border px-3 py-2 text-sm font-medium disabled:opacity-50'
const today = () => new Date().toISOString().slice(0, 10)
const canReport = who => ['own', 'host'].includes(who)
const bytesPerGiB = 2 ** 30

function validAnswer(row, database) {
  return row?.database === database && Number.isSafeInteger(row.version) && row.version >= 0
    && Object.hasOwn(label, row.state)
}

const unconfirmed = 'Could not confirm these details for this database. Refresh and check.'

async function request(database, path, body) {
  const url = '/api/v1/databases/' + encodeURIComponent(database) + '/' + path
  const method = path === 'restore-tests' ? 'POST' : 'PUT'
  const res = await jsonWrite(method, url, body, { cache: 'no-store' })
  const data = await res.json()
  if (path === 'restore-tests' && data?.code === 'costs_money' && data.estimate) {
    return { estimate: data.estimate }
  }
  if (!res.ok) throw new Error(data?.error || 'Could not confirm the change. Refresh and check.')
  if (data?.database !== database || (path === 'restore-tests'
    ? data.running !== true
    : !validAnswer(data, database))) {
    throw new Error(unconfirmed)
  }
  return data
}

function answer(row) {
  return { who: row.who, tested_on: row.tested_on || '', note: row.note || '',
    remind_months: row.remind_months || 3 }
}

function Questions({ row, save, busy }) {
  const [draft, set] = useState(() => answer(row))
  const change = patch => set(prev => ({ ...prev, ...patch }))
  return <fieldset disabled={busy} className="space-y-3">
    <legend className="font-semibold">Who backs up {row.database}?</legend>
    <p>Backups outside this database may be invisible to pg_sage.</p>
    <label className="grid gap-1">Who makes the backups?
      <select className={field} value={draft.who} onChange={e =>
        change({ who: e.target.value, tested_on: '' })}>
        <option value="">Choose one</option>
        {Object.entries(people).map(([id, text]) => <option key={id} value={id}>
          {text}</option>)}
      </select>
    </label>
    {canReport(draft.who) && <RestoreDate draft={draft} change={change} save={save} />}
    {draft.who === 'nobody' && <p>Enable automated backups with your host or schedule a
      backup to separate storage. Then try a restore on a different database.</p>}
    {draft.who === 'unsure' && <p>Look for the last successful backup and retention
      period in your hosting console, or ask the person who set up the database.</p>}
    <label className="grid gap-1">Private admin note (optional, no passwords)
      <textarea className={field} maxLength={500} value={draft.note}
        onChange={e => change({ note: e.target.value })} />
    </label>
    <button className={button} type="button" disabled={!draft.who || draft.tested_on > today()}
      onClick={() => save('backup', draft)}>Save answer</button>
  </fieldset>
}

function RestoreDate({ draft, change, save }) {
  return <>
    <label className="grid gap-1">Last successful test restore
      <input className={field} type="date" max={today()} value={draft.tested_on}
        onChange={e => change({ tested_on: e.target.value })} />
    </label>
    <p>Leave blank if you have never tested a restore. Your answer cannot enable agent writes.</p>
    <label className="grid gap-1">Remind me to test again
      <select className={field} value={draft.remind_months}
        onChange={e => change({ remind_months: Number(e.target.value) })}>
        <option value={3}>Every three months</option>
        <option value={6}>Every six months</option>
      </select>
    </label>
    <button className={button} type="button" disabled={draft.tested_on > today()}
      onClick={() => save('backup', { ...draft, tested_on: draft.tested_on || today() })}>
      I tested it{draft.tested_on ? ' on ' + draft.tested_on : ' today'}
    </button>
  </>
}

function DiskSize({ row, save, busy }) {
  const [size, set] = useState(row.disk_bytes ? String(row.disk_bytes / bytesPerGiB) : '')
  const bytes = Math.floor(Number(size) * bytesPerGiB)
  const [asOf] = useState(Date.now)
  const expires = Date.parse(row.disk_host_at) + 180 * 86400000
  return <details>
    <summary>Disk space for {row.database}</summary>
    <fieldset className="mt-2 space-y-2" disabled={busy}>
      <p>Enter the total capacity in GiB. Measured capacity and file settings take priority.</p>
      {expires >= asOf && <p>You said your host watches this disk.
        Check again on {new Date(expires).toISOString().slice(0, 10)}.</p>}
      <label className="grid gap-1">Disk size in GiB
        <input type="number" min="0" step="any" max="1048576" className={field} value={size}
          onChange={e => set(e.target.value)} />
      </label>
      <div className="flex flex-wrap gap-2">
        <button type="button" className={button} disabled={!(bytes > 0 && bytes <= 2 ** 50)}
          onClick={() => save('disk-size', { bytes })}>Save size</button>
        <button type="button" className={button} onClick={() => save('disk-size', { host: true })}>
          My host watches it</button>
        {(row.disk_bytes || row.disk_host_at) && <button type="button" className={button}
          onClick={() => save('disk-size', { host: false })}>Clear disk answer</button>}
      </div>
    </fieldset>
  </details>
}

function RestoreSteps({ row, save, estimate, busy, editable, recheck }) {
  const [history, open] = useState(false)
  const restoreFailed = row.issue === 'test_restore_failed'
  const wasRunning = useRef(row.running)
  useEffect(() => {
    const finished = wasRunning.current && !row.running
    wasRunning.current = row.running
    if (!finished || !history || !restoreFailed) return
    // A final five-second poll can move the next idle read past the history refresh.
    // Recheck once at that refresh unless the card already read in the last five seconds.
    const id = setTimeout(() => {
      if (!document.hidden) recheck({ since: Date.now() - 5000 })
    }, 60000)
    return () => clearTimeout(id)
  }, [history, restoreFailed, row.running, recheck])
  return <div className="space-y-2">
    {editable && row.can_test && !row.running && <>
      {estimate && <p role="alert">A full copy can incur charges. {estimate}</p>}
      <button className={button} disabled={busy} type="button" onClick={() =>
        save('restore-tests', { accept_cost: Boolean(estimate), estimate })}>
        {estimate ? 'Accept cost and test restore' : 'Start a test restore'}
      </button>
    </>}
    {row.running && <p role="status">Testing a restore. This view will update.</p>}
    <details>
      <summary>How to test a restore yourself</summary>
      <ol className="list-decimal pl-5">
        <li>Restore a recent backup to a new, isolated database. Keep the original running.</li>
        <li>Connect to the copy and confirm its address. Check for recent records you recognize.</li>
        <li>Compare with known totals from the backup time. Investigate anything missing.</li>
        <li>Remove the temporary copy when finished. Record the date only if the checks passed.</li>
      </ol>
      {row.compare?.length > 0 && <>
        <p>Optional row counts for the restored copy only. These can take time.</p>
        <pre className="overflow-auto">{row.compare.join('\n')}</pre>
      </>}
    </details>
    <details onToggle={e => open(e.currentTarget.open)}>
      <summary>Restore history and backup isolation</summary>
      {history && <RecoverabilityPanel key={String(restoreFailed)}
        database={row.database} restoreFailed={restoreFailed} />}
    </details>
  </div>
}

function useBackup(database) {
  const [receipt, record] = useState(null)
  const current = data => receipt && receipt.basis === data ? receipt.row : data
  const url = '/api/v1/databases/' + encodeURIComponent(database) + '/backup'
  const query = useAPI(url, data => current(data)?.running ? 5000 : 60000, uncachedGet)
  const result = current(query.data)
  const row = !query.error && !query.stale && validAnswer(result, database) ? result : null
  const update = saved => record({ basis: query.data, row: saved })
  const [error, fail] = useState('')
  const [busy, mark] = useState(false)
  const [estimate, quote] = useState('')
  const [saved, message] = useState('')
  const [undo, remember] = useState(null)
  const lock = useRef(false)
  useEffect(() => {
    if (!undo) return
    const id = setTimeout(() => remember(null), 10000)
    return () => clearTimeout(id)
  }, [undo])
  function refresh() {
    record(null)
    fail('')
    quote('')
    remember(null)
    message('')
    query.refetch()
  }
  const problem = query.error || (!query.loading && !row && unconfirmed)
  const controls = { row, busy, error: error || problem, estimate, saved, undo, refresh,
    recheck: query.refetch }
  const setters = { update, fail, mark, quote, message, remember, lock }
  return { ...controls, save: (...args) => saveBackup(row, setters)(...args) }
}

function saveBackup(row, { update, fail, mark, quote, message, remember, lock }) {
  return async (path, values, reversing = false) => {
    if (lock.current || !row?.registration_key) return
    lock.current = true
    mark(true)
    fail('')
    message('')
    remember(null)
    try {
      const testing = path === 'restore-tests'
      const data = await request(row.database, path, { ...values,
        registration_key: row.registration_key, ...(!testing && { version: row.version }) })
      quote(data.estimate || '')
      if (data.estimate) return
      if (testing) {
        update({ ...row, running: true })
        return
      }
      if (data.version !== row.version + 1) throw new Error('Refresh to confirm your answer.')
      if (!reversing && path === 'backup' && row.who && values.tested_on !== row.tested_on) {
        remember(answer(row))
      }
      update(data)
      message(reversing ? 'Previous answer restored.' : 'Answer saved.')
    } catch (err) {
      fail(err.message)
    } finally {
      lock.current = false
      mark(false)
    }
  }
}

function BackupView({ database, canEdit }) {
  const state = useBackup(database)
  const { row, busy, save, estimate, saved, undo } = state
  const editable = Boolean(canEdit && row?.can_edit && row.registration_key && !state.error)
  return <section aria-label={'Backups for ' + database} className="space-y-3 text-sm">
    <h3 className="font-semibold text-base">Backups · {database}</h3>
    {state.error && <div role="alert">{state.error} <button type="button" className={button}
      disabled={busy} onClick={state.refresh}>Refresh details</button></div>}
    {!row && !state.error && <p>Checking backup details…</p>}
    {row && <>
      <strong>{label[row.state]}</strong>
      <p>{row.text}</p>
      {row.hint && <p>{row.hint}</p>}
      {row.next_test_by && <p>Next test by {row.next_test_by}</p>}
      {row.seen?.last_good && <p>Latest backup point from host · {row.seen.last_good}</p>}
      <RestoreSteps {...{ row, busy, save, estimate, editable }} recheck={state.recheck} />
      {editable && <>
        <Questions key={'answer' + row.version} row={row} busy={busy || row.running} save={save} />
        {saved && <p role="status">{saved} {undo && <button className={button} type="button"
          onClick={() => save('backup', undo, true)}>Undo</button>}</p>}
        <DiskSize key={'disk' + row.version} row={row} busy={busy || row.running} save={save} />
      </>}
    </>}
  </section>
}

export function BackupAnswer({ database, canEdit }) {
  if (!database || database === 'all') return null
  return <BackupView key={database} database={database} canEdit={canEdit} />
}
