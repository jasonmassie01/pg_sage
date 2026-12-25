import { useState } from 'react'
import { riskLabel } from '../../lib/riskTier'

const field = /^[\p{L}\p{N}_][\p{L}\p{N}_.-]{0,126}$/u
const reference = /^[a-z_]+:[\w.-]{1,96}$/
const tiers = new Set(['safe', 'moderate', 'high', 'high_risk'])
const muted = { color: 'var(--text-secondary)' }

function note(task) {
  if (!task.proposal || typeof task.database !== 'string') return ''
  if (!field.test(task.database) || !reference.test(task.reference)) return ''
  const role = task.owner === 'admin' ? 'Administrator' : 'Operator'
  const risk = tiers.has(task.risk) ? riskLabel(task.risk) + ' risk' : 'Risk unconfirmed'
  return [
    role + ' review requested for ' + task.database + '.',
    'pg_sage Inbox · ' + task.reference + ' · ' + risk,
    task.state,
    'Check the current request and evidence in pg_sage. This note grants no approval.',
  ].join('\n')
}

// The preview is the whole clipboard payload. No SQL, route, model text or source note.
export function Handoff({ task }) {
  const text = note(task)
  return text ? <Draft key={text} text={text} /> : null
}

function Draft({ text }) {
  const [shown, setShown] = useState(false)
  const [status, setStatus] = useState('')
  const [copying, setCopying] = useState(false)
  async function copy() {
    setStatus('')
    setCopying(true)
    try {
      await navigator.clipboard.writeText(text)
      setStatus('Copied. Nothing sent.')
    } catch (error) {
      if (!(error instanceof Error || error instanceof DOMException)) throw error
      setStatus('Select the note and copy it manually.')
    } finally {
      setCopying(false)
    }
  }
  return <div className="text-sm">
    <button type="button" aria-expanded={shown} onClick={() => setShown(!shown)}
      className="underline underline-offset-4 py-1" style={{ color: 'var(--accent)' }}>
      {shown ? 'Close handoff' : 'Prepare handoff'}
    </button>
    {shown && <div className="space-y-2 mt-1">
      <p style={muted}>Share with an authorized colleague. Copying does not send a message.</p>
      <textarea aria-label="Handoff text" rows={5} readOnly value={text}
        className="w-full rounded border p-2" onFocus={event => event.currentTarget.select()}
        style={{ background: 'var(--bg-card)', borderColor: 'var(--border)' }} />
      <div className="flex flex-wrap items-center gap-2">
        <button type="button" className="rounded border px-3 py-2" onClick={copy}
          disabled={copying} style={{ borderColor: 'var(--border)' }}>Copy handoff</button>
        <span role="status" style={muted}>{status}</span>
      </div>
    </div>}
  </div>
}
