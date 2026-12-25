import { useEffect, useRef, useState } from 'react'
import { useAPI } from '../../hooks/useAPI'
import { useConfirm } from '../../hooks/useConfirm'
import { QueryState } from '../../components/QueryState'
import { apiSend } from '../../lib/api'
import { formatTime } from '../../lib/time'
import { aliasProblem } from '../databases/databaseAlias'

const choices = {
  watch: ['Watch only', 'Explain issues and leave changes to me.'],
  ask: ['Ask me first', 'Wait for my approval before making a change.'],
  act: ['Do safe things and tell me', 'Allow eligible work after safety checks.'],
}
const words = {
  run: 'Can run after checks', ask: 'Ask first', tell: 'Advice only', refuse: 'Blocked',
}

function bound(row, database) {
  return row?.database === database && Object.hasOwn(choices, row.level)
    && Number.isSafeInteger(row.version) && row.version > 0
    && typeof row.registration_key === 'string' && !!row.registration_key.trim()
    && typeof row.read_only === 'boolean' && typeof row.executor_enabled === 'boolean'
    && Array.isArray(row.kinds) && row.kinds.length > 0
    && row.kinds.every(k => typeof k?.text === 'string' && !!k.text)
    && Array.isArray(row.always_ask) && row.always_ask.every(x => typeof x === 'string')
}

export function PermissionSummary({ database }) {
  const name = encodeURIComponent(database)
  const supported = database && database !== 'all' && !aliasProblem(database)
  const query = useAPI(supported ? `/api/v1/databases/${name}/permission` : null, 30000)
  if (!supported || query.loading && !query.data) return null
  const row = query.data
  const valid = !query.error && !query.stale && bound(row, database)
  return <p className="flex flex-wrap items-center text-sm gap-x-4">
    {valid ? <>
      <span>Current permission · <strong>{choices[row.level][0]}</strong></span>
      {!row.executor_enabled && <span>Automatic work is inactive.</span>}
      {row.read_only && <span>Set in the configuration file.</span>}
    </> : <span role="status">Could not confirm permission for <bdi>{database}</bdi>.</span>}
    <a href={'#/autonomy?database=' + name} className="inline-flex min-h-11 items-center underline">
      Review permission for <bdi className="ml-1">{database}</bdi>
    </a>
  </p>
}

export function PermissionControl({ database, user, onSaved, onChanged }) {
  if (!database || database === 'all' || aliasProblem(database)) {
    return <p>Choose one database to see what pg_sage may do.</p>
  }
  return <ScopedPermission key={database} database={database} user={user}
    onSaved={onSaved} onChanged={onChanged} />
}

function ScopedPermission({ database, user, onSaved, onChanged }) {
  const url = `/api/v1/databases/${encodeURIComponent(database)}/permission`
  const query = useAPI(url, 60000)
  const [message, setMessage] = useState(null)
  const row = query.data
  const valid = bound(row, database)
  const editable = valid && !row.read_only && !query.stale && !query.error
    && user?.role === 'admin'
  function completed(next) {
    setMessage({ text: `Saved “${choices[next.level][0]}” for ${database}.` })
    query.refetch()
    onChanged?.()
    onSaved?.(next)
  }
  function uncertain(error) {
    const text = error.status === 409
      ? 'This permission or database changed.' : 'The save could not be confirmed.'
    setMessage({ error: true, text: text + ' Review the current permission before trying again.' })
    query.refetch()
    onChanged?.()
  }
  return <section className="rounded border p-4 space-y-3" style={{ borderColor: 'var(--border)' }}>
    <h2 className="font-semibold">What pg_sage may do on {database}</h2>
    {message && <p role={message.error ? 'alert' : 'status'}>{message.text}</p>}
    <QueryState query={query}>
      <div data-testid="permission-state">
        {valid ? <PermissionEditor key={JSON.stringify([row.registration_key, row.version])}
          url={url} row={row} editable={editable} onSaved={completed} onFailure={uncertain}
          setup={!!onSaved} /> :
          <p role="status">Permission could not be confirmed for {database}. Refresh this page.</p>}
      </div>
    </QueryState>
  </section>
}

function PermissionEditor({ row, editable, url, onSaved, onFailure, setup }) {
  const [choice, setChoice] = useState(row.level)
  const [busy, setBusy] = useState(false)
  const active = useRef(true)
  const { askConfirm, dialog } = useConfirm()
  useEffect(() => {
    active.current = true
    return () => { active.current = false }
  }, [])
  async function save() {
    if (!editable || busy) return
    const body = { level: choice, version: row.version, registration_key: row.registration_key }
    if (choice === 'act') {
      if (!await askConfirm({
        title: `Allow automatic work on ${row.database}?`, database: row.database,
        riskTier: 'high', action: 'Allow automatic work',
        consequence: 'Eligible changes can run without another approval. Review the limits below.',
        details: <PermissionLimits row={row} choice={choice} />,
      }) || !active.current) return
      body.confirm = true
    }
    setBusy(true)
    try {
      const next = await apiSend('PUT', url, body)
      if (!active.current) return
      if (!bound(next, row.database) || next.registration_key !== row.registration_key
        || next.level !== choice || next.version !== row.version + 1) {
        throw new Error('Unexpected permission receipt')
      }
      onSaved(next)
    } catch (error) {
      if (active.current) {
        setChoice(row.level)
        onFailure(error)
      }
    } finally {
      if (active.current) setBusy(false)
    }
  }
  return <PermissionForm {...{ row, editable, choice, busy, setChoice, setup, dialog, save }} />
}

function PermissionForm({ row, editable, choice, busy, setChoice, setup, dialog, save }) {
  const level = editable ? choice : row.level
  return <div className="space-y-3 text-sm">
    {dialog}
    <p>Current permission · <strong>{choices[row.level][0]}</strong>
      {row.updated_at && <> · Saved {formatTime(row.updated_at)}</>}</p>
    {row.notice && <p role="status">{row.notice}</p>}
    {!row.executor_enabled && <p role="status">
      Automatic work is inactive. This saves a preference for when execution is enabled.
      Ask an admin to check the execution setting.
    </p>}
    {row.read_only && <p>Set in the configuration file.</p>}
    {editable && <fieldset disabled={busy}>
      <legend>Choose what to allow</legend>
      {Object.entries(choices).map(([key, [label, detail]]) =>
        <label key={key} className="flex items-center gap-3 min-h-11 py-1">
          <input type="radio" name={`permission-${row.database}`} value={key}
            checked={key === choice} onChange={() => setChoice(key)} />
          <span><strong>{label}</strong> · {detail}</span>
        </label>)}
    </fieldset>}
    <PermissionLimits row={row} choice={level} />
    {editable && <button type="button" onClick={save}
      disabled={busy || (!setup && row.level === choice && !row.notice)}
      aria-label={`Save permission for ${row.database}`}
      className="rounded px-4 py-2 min-h-11 disabled:opacity-70"
      style={{ background: 'var(--accent-solid)', color: '#fff' }}>
      {busy ? 'Saving…' : 'Save permission'}
    </button>}
  </div>
}

function PermissionLimits({ row, choice }) {
  const learning = row.learning
  return <>
    {learning?.day > 0 && learning.day <= learning.of &&
      <p>Learning day {learning.day} of {learning.of}. Work is limited while pg_sage learns.</p>}
    {row.quiet_hours && <p>Change window · {row.quiet_hours}</p>}
    {row.always_ask.length > 0 && <p>Never unattended · {row.always_ask.join(', ')}.</p>}
    <details>
      <summary className="underline cursor-pointer">What this choice allows</summary>
      <p>These examples assume enough space and access. A stop or a safety check can block work.</p>
      <dl>{row.kinds.map(k => <div key={k.kind} className="flex flex-wrap justify-between py-1">
        <dt>{k.text}</dt>
        <dd>{words[k[choice]] || 'Not confirmed'}</dd>
      </div>)}</dl>
    </details>
  </>
}
