import { useState } from 'react'
import { aliasProblem } from './databaseAlias'

function currentRegistration(db) {
  return Number.isSafeInteger(db.id) && db.id > 0 && db.id_text === String(db.id)
    && typeof db.name === 'string' && aliasProblem(db.name)
    && Number.isFinite(Date.parse(db.updated_at))
}

function confirmed(db, name, record) {
  return record?.id === db.id && record.id_text === db.id_text && record.name === name
    && !record.alias_error && record.enabled === false && record.host === db.host
    && record.database_name === db.database_name && record.updated_at !== db.updated_at
    && Number.isFinite(Date.parse(record.updated_at))
}

const refresh = 'Rename unconfirmed. Refresh Fleet before trying again.'

async function saveAlias(db, name) {
  const alias_repair = {
    name, previous_name: db.name, updated_at: db.updated_at, keep_offline: true,
  }
  try {
    const response = await fetch('/api/v1/databases/managed/' + db.id_text, {
      method: 'PUT', credentials: 'include', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ alias_repair }),
    })
    const record = await response.json()
    if (response.ok && response.status === 200 && confirmed(db, name, record)) return ''
    if (response.status === 409) return 'Registration changed or name taken. Refresh Fleet.'
    return refresh
  } catch (error) {
    if (error instanceof TypeError || error instanceof SyntaxError || error.name === 'AbortError') {
      return refresh
    }
    throw error
  }
}

export function AliasRepair({ db, onClose, onError, onSaved }) {
  const [name, setName] = useState('')
  const [locked, setLocked] = useState(false)
  const problem = aliasProblem(name)
  if (!currentRegistration(db)) {
    return <section>
      <p role="alert">Cannot verify the registration. Refresh Fleet.</p>
      <button type="button" onClick={onClose}>Close</button>
    </section>
  }
  async function repair(event) {
    event.preventDefault()
    if (locked || problem) return
    setLocked(true)
    const error = await saveAlias(db, name)
    if (error) onError(error)
    else (onSaved || onClose)()
  }
  return <form onSubmit={repair} className="rounded-lg p-4 mb-4 space-y-3">
    <h2 className="font-semibold">Rename registration #{db.id}</h2>
    <p>{db.host} / {db.database_name} · Current alias “{db.name}”</p>
    <p>Only the displayed name changes. The PostgreSQL database and credentials stay
      unchanged. Monitoring stays off until an administrator reviews pending actions,
      permissions and handoffs and re-enables this registration.</p>
    <label className="block">New display name
      <input className="block border rounded p-2 mt-1" required autoComplete="off" value={name}
        aria-describedby="alias-help" disabled={locked} onChange={e => setName(e.target.value)} />
    </label>
    <p id="alias-help" className="text-sm">{problem || 'Use a unique name for this database.'}</p>
    <div className="flex gap-4">
      <button type="submit" disabled={locked || Boolean(problem)}
        className="rounded border px-3 py-2 disabled:opacity-50">Rename and keep offline</button>
      <button type="button" onClick={onClose}>Close</button>
    </div>
  </form>
}
