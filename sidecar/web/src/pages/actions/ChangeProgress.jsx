import { useCallback, useEffect, useRef, useState } from 'react'
import { useAPI } from '../../hooks/useAPI'
import { uncachedGet } from '../../lib/api'
import { aliasProblem } from '../databases/databaseAlias'
import { localID } from './actionFocus'
import { queueID } from './cardBinding'
import { progressEvent } from './progressNotice'

const LIMIT_MS = 120000
const PERIOD_MS = 5000
const MAX_ACTIVE = 4

// Remount this panel alone when scope changes. Never reset a page's form
// state or allow an earlier account's notification to survive navigation.
export function ChangeProgress({ route, database, databases, user }) {
  if (!['admin', 'operator'].includes(user?.role) || !Array.isArray(databases)) return null
  const allowed = new Map()
  for (const db of databases) {
    const name = db?.name
    if (aliasProblem(name) || (database !== 'all' && name !== database)) continue
    const registration = JSON.stringify([db.registration_key, db.id, db.database_id])
    allowed.set(name, allowed.has(name) ? null : registration)
  }
  if (!allowed.size) return null
  const key = JSON.stringify([route, database, user.id, user.user, user.role])
  return <ActiveChanges key={key} allowed={allowed} />
}

function ActiveChanges({ allowed }) {
  const [rows, setRows] = useState([])
  useEffect(() => {
    function track({ detail }) {
      const { id, database } = detail ?? {}
      const registration = allowed.get(database)
      if (!registration || !Number.isSafeInteger(id) || !queueID(id)) return
      const key = JSON.stringify([database, registration, id])
      setRows(old => old.some(row => row.key === key) ? old :
        [{ database, registration, id, key }, ...old].slice(0, MAX_ACTIVE))
    }
    window.addEventListener(progressEvent, track)
    return () => window.removeEventListener(progressEvent, track)
  }, [allowed])
  // Unmount stale polls and forget their receipts even if the old alias returns.
  const active = rows.filter(row => allowed.get(row.database) === row.registration)
  if (active.length !== rows.length) setRows(active)
  if (!active.length) return null
  return <section aria-label="Approved changes" className="space-y-2 mb-4">
    {active.map(row => <ProgressRow key={row.key} target={row}
      dismiss={() => setRows(list => list.filter(other => other.key !== row.key))} />)}
  </section>
}

const uncertain = { error: true, label: 'Could not confirm the result. Check before retrying.' }
const timeout = { label: 'Still waiting for a result. Follow it in Changes.' }

// Only use recognized failure codes. Details and errors may contain server text.
function failureHint(code) {
  switch (code) {
    case 'no_access': return 'PostgreSQL denied permission. Check the role used for changes.'
    case 'lock_timeout': return 'A lock timed out. Check for blocking sessions.'
    case 'cancelled': return 'PostgreSQL cancelled the change. Review History before retrying.'
    case 'restarted': return 'A restart interrupted the index build. Check cleanup before retrying.'
    default: return 'Review History before retrying.'
  }
}

function failureLabel(code) {
  switch (code) {
    case 'validation_nulls':
      return 'Ask the data owner to supply correct values for existing NULLs before trying again.'
    case 'validation_busy':
      return 'Retry validation when the table is no longer busy.'
    case 'validation_changed':
      return 'Check the migration again because the validation target changed.'
    case 'validation_timeout':
      return 'Validation reached its time limit, so check the scan cost before trying again.'
    case 'validation_held':
      return 'Validation was held. Check free connections and policy before a new review.'
    case 'validation_stopped':
      return 'Validation stopped. Check the stop switch with the operator before a new review.'
    default:
      return 'Did not run. ' + failureHint(code)
  }
}

function observed(data, target) {
  if (data?.database !== target.database || data.id !== target.id || data.queue_id !== target.id) {
    return uncertain
  }
  const action = localID(data.action_log_id)
  if (data.status === 'failed' && data.run_state === 'failed' &&
    data.ok === false && data.executed === false) {
    return { label: failureLabel(data.failure?.code),
      error: true, action, tab: 'executed' }
  }
  if (data.ok !== true || data.error || data.failure != null) return uncertain
  if (data.status === 'executing' && data.run_state === 'running' &&
    data.execution_started === true && !data.executed) return null
  if (data.status !== 'executed' || data.run_state !== 'done' || data.executed !== true ||
    typeof data.label !== 'string' || !data.label.trim() || !action) {
    return uncertain
  }
  return { label: data.label, action }
}

function useChangeReceipt(target) {
  const [result, setResult] = useState(null)
  const finished = useRef(false)
  const finish = useCallback(value => {
    if (finished.current) return
    finished.current = true
    setResult(value)
  }, [])
  // Close on the response itself. A delayed browser render must never cause
  // the shared polling timer to retry a refused or already finished read.
  const read = useCallback(async (url, options) => {
    if (finished.current) return null
    try {
      const next = observed(await uncachedGet(url, options), target)
      if (!options.signal.aborted && next) finish(next)
      return next
    } catch (error) {
      if (!options.signal.aborted) finish(uncertain)
      throw error
    }
  }, [target, finish])
  const url = '/api/v1/changes/' + target.id + '?database=' + encodeURIComponent(target.database)
  useAPI(result ? null : url, result ? 0 : PERIOD_MS, read)
  useEffect(() => {
    if (result) return
    const timer = setTimeout(() => finish(timeout), LIMIT_MS)
    return () => clearTimeout(timer)
  }, [result, finish])
  return result
}

function ProgressRow({ target, dismiss }) {
  const result = useChangeReceipt(target)
  const params = result?.action ? { action: result.action } : { tab: result?.tab || 'progress' }
  const href = '#/changes?' + new URLSearchParams({ ...params, database: target.database })
  return <div className="flex items-center flex-wrap gap-x-4 rounded border px-3 text-sm">
    <p role={result?.error ? 'alert' : 'status'} className="py-2">
      Change #{target.id} on <bdi>{target.database}</bdi> · {result?.label || 'Working'}
    </p>
    <a className="underline inline-flex min-h-11 items-center" href={href}>
      {params.tab === 'executed' ? 'Open History' : 'Open Changes'}
    </a>
    <button type="button" className="underline min-h-11" onClick={dismiss}
      aria-label={'Dismiss status of change ' + target.id + ' on ' + target.database}>
      Dismiss
    </button>
  </div>
}
