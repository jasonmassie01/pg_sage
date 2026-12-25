import { useState } from 'react'
import { Dialog } from '../../components/Dialog'
import { registrationID } from './observeInventory'

const unconfirmed = 'Removal unconfirmed. Refresh Fleet to check before trying again.'

function verified(db) {
  return registrationID(db?.id_text) && Number(db.id_text) === db.id &&
    typeof db.removal_key === 'string' && /^[0-9a-f]{64}$/.test(db.removal_key) &&
    [db.name, db.host, db.database_name].every(s => typeof s === 'string' && s.trim()) &&
    Number.isInteger(db.port) && db.port > 0 && db.port <= 65535
}

async function remove(db) {
  try {
    const response = await fetch('/api/v1/databases/managed/' + db.id_text, {
      method: 'DELETE', credentials: 'include', signal: AbortSignal.timeout(20000),
      headers: { 'If-Match': '"' + db.removal_key + '"' },
    })
    if (response.status === 412) return 'Registration changed. Refresh Fleet to review it again.'
    if (response.status === 404) return 'Registration no longer listed. Refresh Fleet to check.'
    if ([401, 403].includes(response.status)) return 'Check your permission to remove registrations.'
    if (response.status !== 200) return unconfirmed
    const body = await response.json()
    return body?.ok === true && body.id === db.id ? '' : unconfirmed
  } catch (error) {
    if (error instanceof TypeError || error instanceof SyntaxError ||
        ['TimeoutError', 'AbortError'].includes(error.name)) return unconfirmed
    throw error
  }
}

function Registration({ db }) {
  return <div className="text-sm space-y-2 [overflow-wrap:anywhere]">
    <p><strong>{db.name}</strong> · Registration #{db.id}</p>
    <p className="font-mono">{db.host}:{db.port}/{db.database_name}</p>
    <p>This removes the registration and stops monitoring it.
      The PostgreSQL database stays in place.</p>
  </div>
}

export function DeleteConfirm({ db, onCancel, onRemoved, onRefresh }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const valid = verified(db)
  const message = valid ? error : 'Cannot verify the registration. Refresh Fleet before removal.'
  async function removeRegistration() {
    if (busy || message) return
    setBusy(true)
    const problem = await remove(db)
    if (!problem) {
      onRemoved()
      return
    }
    setError(problem)
    setBusy(false)
  }
  return <Dialog open title="Remove from Fleet?" busy={busy}
    onClose={onCancel} testId="delete-confirm">
    {valid && <Registration db={db} />}
    {message && <p role="alert" className="text-sm" style={{ color: 'var(--red)' }}>
      {message}
    </p>}
    <div className="flex gap-3 justify-end">
      <button type="button" onClick={onCancel} disabled={busy} data-autofocus
        data-testid="delete-confirm-cancel" className="px-3 py-3 rounded text-sm border">
        {message ? 'Close' : 'Cancel'}
      </button>
      {message && <button type="button" onClick={onRefresh}
        className="px-3 py-3 rounded text-sm" style={{ color: 'var(--accent)' }}>
        Refresh Fleet
      </button>}
      {!message && <button type="button" onClick={removeRegistration} disabled={busy}
        data-testid="delete-confirm-yes" className="px-3 py-3 rounded text-sm font-medium"
        style={{ background: 'var(--red-solid)', color: '#fff' }}>
        {busy ? 'Removing…' : 'Remove'}
      </button>}
    </div>
  </Dialog>
}
