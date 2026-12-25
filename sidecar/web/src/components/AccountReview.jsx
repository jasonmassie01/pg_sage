import { useState } from 'react'
import { apiGet, apiSend } from '../lib/api'
import { formatTime } from '../lib/time'

const button = 'inline-flex min-h-11 items-center underline text-sm disabled:opacity-60'

export function SessionReview() {
  const [confirm, setConfirm] = useState(false)
  const [result, set] = useState({})
  async function revoke() {
    set({ busy: true })
    try {
      const receipt = await apiSend('DELETE', '/api/v1/auth/sessions')
      const count = receipt?.revoked
      if (!Number.isSafeInteger(count) || count < 0) {
        throw new Error('Could not confirm how many sessions ended. Try again.')
      }
      set({ text: count ? 'Other sessions ended · ' + count : 'No other sessions were active.' })
      setConfirm(false)
    } catch (err) { set({ error: err.message }) }
  }
  return <section className="mt-4 text-sm">
    {confirm ? <>
      <p>This signs you out of other browsers and devices. This session stays open.</p>
      <div className="flex gap-5">
        <button type="button" className={button} disabled={result.busy}
          onClick={revoke}>Confirm sign out</button>
        <button type="button" className={button} disabled={result.busy}
          onClick={() => { set({}); setConfirm(false) }}>Cancel</button>
      </div>
    </> : <button type="button" className={button}
      onClick={() => setConfirm(true)}>Sign out other sessions</button>}
    {result.text && <p role="status">{result.text}</p>}
    {result.error && <p role="alert">{result.error}</p>}
  </section>
}

export function ConfigChanges() {
  const [state, set] = useState({})
  async function load() {
    if (state.rows) { set({}); return }
    set({ busy: true })
    try {
      const res = await apiGet('/api/v1/config/audit?limit=50')
      if (!Array.isArray(res?.audit) ||
        res.audit.some(row => !row?.key || !Number.isSafeInteger(row.id))) {
        throw new Error('The settings history could not be read. Try again.')
      }
      set({ rows: res.audit.slice(0, 50) })
    } catch (err) { set({ error: err.message }) }
  }
  return <section className="text-sm">
    <button className={button} type="button" aria-expanded={!!state.rows}
      onClick={load} disabled={state.busy}>Who changed what</button>
    {state.busy && <p role="status">Loading recent changes…</p>}
    {state.error && <p role="alert">{state.error}</p>}
    {state.rows && <>
      <p>{state.rows.length ? 'Latest changes across all databases. Values are hidden.'
        : 'No saved settings changes yet.'}</p>
      <ol className="space-y-2 max-h-80 overflow-auto">
        {state.rows.map(row => <li key={row.id} className="break-words">
          <strong>{row.key}</strong>
          <p>{row.changed_by ? 'User ' + row.changed_by : 'No user recorded'}
            {' · '}{row.database_id ? 'database ' + row.database_id : 'shared settings'}
            {' · '}{formatTime(row.changed_at)}</p>
        </li>)}
      </ol>
    </>}
  </section>
}

function verificationSummary(result, database) {
  const reports = result?.reports
  if (result?.database !== database || !Array.isArray(reports) ||
    typeof result.ok !== 'boolean' || reports.some(r =>
      !Number.isSafeInteger(r?.rows_checked) || r.rows_checked < 0)) {
    throw new Error('The report does not match this database. Reload and try again.')
  }
  if (!result.ok) {
    const failed = reports.filter(r => r.problems?.length).map(r => r.chain)
    throw new Error('The saved record could not be verified. Review the audit report for ' +
      (failed.join(', ') || database) + ' before relying on it.')
  }
  const rows = reports.reduce((n, r) => n + r.rows_checked, 0)
  const legacy = reports.reduce((n, r) => n + (r.legacy_rows || 0), 0)
  return (rows ? 'Records checked · ' + rows + '. No breaks detected.'
    : 'No signed records were available to check.') +
    (legacy ? ' Older rows outside verification · ' + legacy : '')
}

export function VerifyLog({ database }) {
  const [result, set] = useState({})
  if (!database || database === 'all') return <p>Choose one database to check its record.</p>
  async function verify() {
    set({ busy: true })
    try {
      const report = await apiGet('/api/v1/audit/verify?' + new URLSearchParams({ database }))
      set({ text: verificationSummary(report, database) })
    } catch (err) { set({ error: err.message }) }
  }
  return <section className="text-sm space-y-1">
    <button className={button} type="button" disabled={result.busy}
      onClick={verify}>Check that nothing was altered</button>
    <p>Checks the stored audit records for {database} against their recorded history.</p>
    {result.busy && <p role="status">Checking records…</p>}
    {result.text && <p role="status">{result.text}</p>}
    {result.error && <p role="alert">{result.error}</p>}
  </section>
}
