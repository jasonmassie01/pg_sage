import { useState } from 'react'
import { apiSend } from '../../lib/api'

const choices = [
  ['core', 'Core', 'Read status and issues and ask for changes.'],
  ['dba', 'Database tools', 'Examine performance and query plans.'],
  ['incidents', 'Incidents', 'Inspect outages and their history.'],
  ['ask', 'Ask', 'Ask questions about a database. AI may use your token budget.'],
]

export function Toolsets({ value, setValue, disabled }) {
  return <fieldset disabled={disabled} className="space-y-2 text-sm">
    <legend className="font-medium">Tools this key can see</legend>
    <p>Each database still enforces its own permissions.</p>
    {choices.map(([id, label, hint]) => <label key={id} className="block">
      <input type="checkbox" disabled={id === 'core'} aria-label={label}
        checked={value.includes(id)} onChange={e => {
          const next = e.target.checked ? [...value, id] : value.filter(item => item !== id)
          setValue(choices.map(([key]) => key).filter(key => next.includes(key)))
        }} /> {label} · {hint}
    </label>)}
  </fieldset>
}

export function KeyTools({ token, reload }) {
  const [choice, set] = useState(token.toolsets)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  if (!Array.isArray(token.toolsets) || !token.toolsets.includes('core')) return null
  async function save() {
    setBusy(true)
    setError('')
    try {
      const got = await apiSend('PUT', '/api/v1/mcp/tokens/' +
        encodeURIComponent(token.id) + '/toolsets', { toolsets: choice })
      if (got?.id !== token.id || got?.principal_id !== token.principal_id ||
        JSON.stringify(got.toolsets) !== JSON.stringify(choice)) {
        throw new Error('Save unconfirmed. Reload this key before trying again.')
      }
      await reload()
    } catch (err) { setError(err.message) } finally { setBusy(false) }
  }
  return <details className="mt-2">
    <summary>Tools for {token.name} · {token.toolsets.join(', ')}</summary>
    <Toolsets value={choice} setValue={set} disabled={busy} />
    <button type="button" onClick={save} className="min-h-11 underline"
      disabled={busy || JSON.stringify(choice) === JSON.stringify(token.toolsets)}>
      Save tools</button>
    {error && <p role="alert">{error}</p>}
  </details>
}
