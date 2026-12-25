import { useState } from 'react'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { apiSend } from '../../lib/api'
import { aliasProblem } from '../databases/databaseAlias'

export function CopyRetirement({ details, admin }) {
  const database = details?.database_name
  if (!admin || aliasProblem(database) || details.state !== 'open' ||
    !details.id?.startsWith('finding:' + database + ':copy_gone:replication:')) return null
  const { kind, name, addr } = details.evidence?.[0]?.detail ?? {}
  if (!['standby', 'reader', 'logical'].includes(kind) ||
    ![name, addr].every(v => typeof v === 'string' && v.trim())) return null
  return <RecordRemoval database={database} copy={{ kind, name, addr }}
    key={JSON.stringify([database, kind, name, addr])} />
}

function RecordRemoval({ database, copy }) {
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [confirmed, setConfirmed] = useState(false)
  const [error, setError] = useState('')
  async function submit() {
    if (busy) return
    setBusy(true)
    try {
      const result = await apiSend('POST', '/api/v1/databases/' +
        encodeURIComponent(database) + '/copies/retire', copy)
      if (result?.answer !== 'removed' || result.database !== database) {
        throw new Error('Recording unconfirmed. Refresh and review the missing copy.')
      }
      setConfirmed(true)
    } catch (err) { setError(err.message) } finally { setBusy(false) }
  }
  if (confirmed) return <p role="status">Recorded. The next check will update this issue.</p>
  return <div>
    <button type="button" className="underline min-h-11"
      onClick={() => { setOpen(true); setError('') }}>We removed this copy</button>
    <ConfirmDialog open={open} busy={busy} error={error} action="Record removal"
      title={'Did you remove ' + copy.name + '?'} database={database}
      consequence={'Record that ' + copy.kind + ' ' + copy.name + ' at ' + copy.addr +
        ' was removed on purpose. This does not delete a database or change replication.'}
      onCancel={() => setOpen(false)} onConfirm={submit} />
  </div>
}
