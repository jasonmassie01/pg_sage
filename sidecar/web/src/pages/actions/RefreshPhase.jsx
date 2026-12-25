import { useState } from 'react'

const exceptions = new Set(['failed', 'halted', 'skipped', 'reverted'])
const showNow = new Set(['running', 'starting', 'queued', 'judging', 'executed',
  'awaiting_approval', 'awaiting_operator'])

// Only the display is grouped. Every row keeps its exact authorization and evidence.
export function RefreshPhase({ items, rows }) {
  const [expanded, setExpanded] = useState(false)
  const done = items.filter(s => s.runtime?.state === 'kept').length
  const held = items.filter(s => exceptions.has(s.runtime?.state))
  const active = items.filter(s => showNow.has(s.runtime?.state))
  const visible = expanded ? items : [...active, ...held]
  return <li className="rounded-md border p-3" style={{ borderColor: 'var(--border)' }}>
    <h3 className="text-sm font-semibold">Refresh planner statistics</h3>
    <p className="text-sm">{done} of {items.length} refreshed</p>
    <progress aria-label="Tables refreshed" max={items.length} value={done} className="w-full" />
    {held.length > 0 && <p role="status">{held.length} not refreshed</p>}
    <p className="text-xs">Each table is checked separately. A refresh does not
      establish that queries ran faster.</p>
    <button type="button" aria-expanded={expanded} className="py-2 text-sm underline"
      onClick={() => setExpanded(v => !v)}>
      {expanded ? 'Show active and skipped tables' : 'Review all ' + items.length + ' tables'}
    </button>
    {visible.length > 0 && <ul className="space-y-2">{rows(visible)}</ul>}
  </li>
}
