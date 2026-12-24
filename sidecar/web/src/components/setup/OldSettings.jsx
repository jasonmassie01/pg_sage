import { useState } from 'react'
import { useAPI } from '../../hooks/useAPI'

const key = 'pg_sage:old-settings'
const month = 30 * 24 * 60 * 60 * 1000

function dismissed() {
  try {
    return JSON.parse(localStorage.getItem(key) || 'null')
  } catch (err) {
    if (err instanceof SyntaxError || err instanceof DOMException) return null
    throw err
  }
}

export function OldSettings() {
  const { data } = useAPI('/api/v1/config/global', 300000)
  const [later, setLater] = useState(dismissed)
  const [opened] = useState(Date.now)
  const notes = data?.old_settings
  if (!Array.isArray(notes) || !notes.length) return null
  const names = notes.map(n => n.Key).sort().join(',')
  const retired = notes.filter(n => n.Fate === 'unread').length
  if (later?.names === names && later.until > opened) return null
  function dismiss() {
    const value = { names, until: Date.now() + month }
    setLater(value)
    try {
      localStorage.setItem(key, JSON.stringify(value))
    } catch (err) {
      if (!(err instanceof DOMException)) throw err
    }
  }

  return <section aria-label="Settings to review" className="rounded border p-3 mb-3">
    <strong>{notes.length} old {notes.length === 1 ? 'setting' : 'settings'} to review</strong>
    <p>{retired} no longer used. Review the rest before upgrading.</p>
    <details>
      <summary>Show the list</summary>
      <ul>{notes.map((n, i) => <li key={n.Key + i}><code>{n.Key}</code> {n.Text}</li>)}</ul>
      <p>Preview file changes with <code>pg_sage config validate --next FILE</code>.</p>
    </details>
    <button className="min-h-11 underline" onClick={dismiss}>Not now</button>
  </section>
}
