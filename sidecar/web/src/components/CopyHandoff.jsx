import { useRef, useState } from 'react'
import { Copy } from 'lucide-react'

// A late clipboard promise belongs only to the exact text the person chose.
// Replacing the evidence discards its pending state and manual copy field.
export function CopyHandoff({ text, label = 'Copy handoff' }) {
  return text ? <ClipboardControl text={text} key={text} label={label} /> : null
}

function ClipboardControl({ text, label }) {
  const active = useRef(false)
  const [state, setState] = useState('ready')
  async function copy() {
    if (active.current) return
    if (!navigator.clipboard?.writeText) {
      setState('manual')
      return
    }
    active.current = true
    setState('copying')
    try {
      await navigator.clipboard.writeText(text)
      setState('copied')
    } catch (error) {
      if (!(error instanceof Error || error instanceof DOMException)) throw error
      setState('manual')
    } finally {
      active.current = false
    }
  }
  return <div className="min-w-0">
    <div className="flex flex-wrap gap-2 items-center">
      <button type="button" disabled={state === 'copying'} onClick={copy}
        className="inline-flex gap-2 items-center rounded border px-3 py-2">
        <Copy size={14} aria-hidden="true" />{label}
      </button>
      {state === 'copied' && <span role="status">Copied</span>}
    </div>
    {state === 'manual' && <label className="block mt-2">
      Select and copy the text below. Your browser could not copy it automatically.
      <textarea aria-label={label === 'Copy handoff' ? 'Handoff text' : label + ' manually'}
        value={text} readOnly rows={5}
        className="block p-2 mt-1 w-full font-mono text-sm"
        onFocus={event => event.target.select()} />
    </label>}
  </div>
}
