import { useState } from 'react'
import { CircleHelp, Database, ListFilter } from 'lucide-react'
import { kindLabel } from '../../lib/inbox'
import { Term } from '../../components/Term'
import { NeedsYou } from './NeedsYou'

function RequestFilter({ items, field, label, value, onChange }) {
  const values = [...new Set(items.map(item => item[field]).filter(Boolean))].sort()
  if (values.length < 2 && !value) return null
  if (value && !values.includes(value)) values.push(value)
  const byType = field === 'kind'
  const Icon = byType ? ListFilter : Database
  return (
    <label className="relative min-w-0 max-w-full">
      <Icon size={15} aria-hidden="true" className="absolute top-3 left-3 pointer-events-none"
        style={{ color: 'var(--text-secondary)' }} />
      <select aria-label={label} value={value} onChange={e => onChange(e.target.value)}
        className="h-10 max-w-full rounded-lg border pl-9 pr-2 text-sm"
        style={{ background: 'var(--bg-card)', borderColor: 'var(--border)' }}>
        <option value="">{byType ? 'All types' : 'All databases'}</option>
        {values.map(v => <option key={v} value={v}>
          {byType ? kindLabel(v) : v} ({items.filter(item => item[field] === v).length})
        </option>)}
      </select>
    </label>
  )
}

function ReviewHelp() {
  return <details className="text-sm" style={{ color: 'var(--text-secondary)' }}>
    <summary className="w-fit cursor-pointer py-1">
      <CircleHelp aria-hidden="true" size={15} className="inline mr-1" />
      How to review
    </summary>
    <div className="max-w-2xl space-y-1 py-2 leading-relaxed">
      <p>Risk describes the potential harm if a change goes wrong. A reviewer checks the
        evidence, SQL and recovery options. Bulk approval requires low risk.</p>
      <p>View-only requests name the role that decides. Prepare handoff creates a short
        note for a colleague. It never grants approval or sends a message.</p>
      <p>Filters narrow the requests shown here and clear selections. They leave your
        database view and recent history unchanged.</p>
      <p>Use <kbd>J</kbd> and <kbd>K</kbd> to move between requests.
        Press <kbd>Enter</kbd> to open the selected request.</p>
    </div>
  </details>
}

export function RequestList({ items, onDecided }) {
  const [db, setDb] = useState('')
  const [kind, setKind] = useState('')
  const shown = items.filter(it => (!db || it.database === db) && (!kind || it.kind === kind))
  const filtered = Boolean(db || kind)
  const count = shown.filter(item => item.actionable).length
  return <div className="space-y-3">
    <div className="flex flex-wrap items-baseline justify-between gap-x-4 text-sm">
      <p style={{ color: 'var(--text-secondary)' }}>
        {count ? `You can review ${count} of ${shown.length} shown. ` : 'View only. '}
        Check the database and <Term id="risk-tier">risk tier</Term>.</p>
      <ReviewHelp />
    </div>
    <div className="flex flex-wrap items-center gap-2 empty:hidden">
      <RequestFilter items={items} field="database" label="Filter by database"
        value={db} onChange={setDb} />
      <RequestFilter items={items} field="kind" label="Filter by type"
        value={kind} onChange={setKind} />
      {filtered && <button type="button" style={{ color: 'var(--accent)' }}
        className="px-2 py-2 text-sm underline" onClick={() => { setDb(''); setKind('') }}>
        Clear filters
      </button>}
    </div>
    <p role="status" className="text-xs empty:hidden" style={{ color: 'var(--text-secondary)' }}>
      {filtered && (shown.length ? `Showing ${shown.length} of ${items.length} loaded requests`
        : 'No requests match these filters. Clear filters to see the other requests.')}
    </p>
    {shown.length > 0 && <NeedsYou key={JSON.stringify([db, kind])}
      items={shown} onDecided={onDecided} />}
  </div>
}
