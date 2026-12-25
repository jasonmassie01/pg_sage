import { useState } from 'react'
import { CheckCircle2, CircleAlert, Clock3, History } from 'lucide-react'
import { formatTime } from '../../lib/time'
import { localID } from '../actions/actionFocus'
import { actionLabel, blockerText, hasReasonLabel } from '../actions/workflow'
import { caseID, caseLink, FINDING_SOURCES } from './casePresentation'

const muted = { color: 'var(--text-secondary)' }
const accent = { color: 'var(--accent)' }
const visibleRecords = 3
const tones = {
  normal: ['text-secondary', Clock3],
  warning: ['yellow', CircleAlert],
  failed: ['red', CircleAlert],
  verified: ['green', CheckCircle2],
}

function result(action) {
  const { status, verification_status: verification } = action
  if (status === 'rollback_failed') return ['Rollback failed', 'failed']
  if (status === 'failed') return ['Change failed', 'failed']
  if (status === 'rolled_back') return ['Rolled back', 'warning']
  if (status === 'reverted' || verification === 'reverted') return ['Reverted', 'warning']
  if (status === 'pending') return ['Pending']
  if (status === 'monitoring') return ['Monitoring']
  if (status !== 'success') return ['Outcome unknown']
  if (verification === 'verified') return ['Verified', 'verified']
  if (verification === 'failed') return ['Verification failed', 'failed']
  if (verification === 'inconclusive') return ['Inconclusive', 'warning']
  if (verification === 'pending') return ['Verification pending']
  return ['Applied, unverified']
}

function proposalState(action) {
  const { status, lifecycle_state: state } = action
  if (status === 'failed') return ['Failed', 'failed']
  if (status === 'rejected') return ['Rejected']
  if (state === 'expired' || status === 'expired') return ['Expired']
  if (state === 'blocked') return ['Blocked', 'warning']
  if (status === 'pending') return ['Awaiting review']
  return [typeof status === 'string' ? status.replaceAll('_', ' ') : 'Status unknown']
}

// The server concatenates proposals and executions. Both store their respective
// event times in proposed_at. Go zero dates and missing dates have no known order.
function event(action) {
  const parsed = typeof action.proposed_at === 'string' ? Date.parse(action.proposed_at) : 0
  const at = parsed >= Date.UTC(1971, 0) ? parsed : 0
  const match = /^(log|queue):(.+)$/.exec(action.id)
  const id = localID(match?.[2])
  const kind = match?.[1] === 'log' ? 'Change' : match?.[1] === 'queue' ? 'Request' : 'Record'
  const [label, tone = 'normal'] = kind === 'Change' ? result(action) : proposalState(action)
  const type = typeof action.type === 'string' ? action.type : ''
  const title = type && !Object.hasOwn(Object.prototype, type)
    ? actionLabel(type) : 'Unknown action'
  return { action, at, id, kind, title, label, tone }
}

function Outcome({ item }) {
  const [token, Icon] = tones[item.tone]
  return <span className="inline-flex items-center gap-1 font-medium text-xs"
    style={{ color: `var(--${token})` }}>
    <Icon size={14} aria-hidden="true" />{item.label}
  </span>
}

function EventTime({ item }) {
  return item.at ? <time dateTime={item.action.proposed_at}>{formatTime(item.at)}</time>
    : <span>Time unknown</span>
}

function Latest({ items }) {
  const item = items.find(row => row.kind === 'Change') || items[0]
  const dated = items.every(row => row.kind !== item.kind || row.at)
  return <div className="mt-3 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs"
    data-testid="case-latest" style={muted}>
    <span>{dated ? 'Latest' : 'Recorded'} {item.kind.toLowerCase()}</span>
    <span className="font-medium" style={{ color: 'var(--text-primary)' }}>{item.title}</span>
    <Outcome item={item} />
    <EventTime item={item} />
  </div>
}

function RecordLink({ item, database, canReview }) {
  const { id, kind, action } = item
  if (!database || database === 'all' || !id) return null
  const change = kind === 'Change'
  if (!change && (!canReview || action.status !== 'pending' ||
    action.lifecycle_state === 'expired')) return null
  const params = change ? { action: id, database } : { tab: 'pending', queue: id, database }
  return <a className="inline-block py-1 text-xs underline" style={accent}
    href={`#/changes?${new URLSearchParams(params)}`}>
    {change ? 'Open change' : 'Review request'} {id}
  </a>
}

function ActivityRow({ item, database, canReview }) {
  const attempts = item.action.attempt_count
  // A failed queue item may carry raw server text in place of a policy code.
  const code = item.action.blocked_reason
  const reason = item.tone === 'failed' && !hasReasonLabel(code) ? '' : blockerText(code)
  return <li className="relative border-l pl-4 pb-4 last:pb-0 last:border-l-0"
    style={{ borderColor: 'var(--border)' }}>
    <span aria-hidden="true" className="absolute top-1.5 -left-1 size-2 rounded-full"
      style={{ background: `var(--${tones[item.tone][0]})` }} />
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
      <span className="font-medium text-sm">{item.title}</span>
      <Outcome item={item} />
    </div>
    <div className="flex flex-wrap items-center gap-x-3 text-xs" style={muted}>
      <span>{item.kind} · <EventTime item={item} /></span>
      {Number.isInteger(attempts) && attempts > 0 &&
        <span>{attempts} {attempts === 1 ? 'attempt' : 'attempts'}</span>}
      <RecordLink item={item} database={database} canReview={canReview} />
    </div>
    {reason && <p className="mt-1 text-xs">{reason}</p>}
  </li>
}

function Timeline({ caseRow, items, canReview, standalone }) {
  const [expanded, setExpanded] = useState(false)
  const Heading = standalone ? 'h3' : 'h4'
  const title = standalone ? 'What happened before' : 'Recent activity'
  const database = caseRow.database_name
  const extra = items.length - visibleRecords
  const rows = expanded ? items : items.slice(0, visibleRecords)
  const hiddenChange = !rows.some(row => row.kind === 'Change') &&
    items.some(row => row.kind === 'Change')
  return <section className="mt-3 rounded-lg border p-3 [overflow-wrap:anywhere]"
    style={{ borderColor: 'var(--border)', color: 'var(--text-primary)' }}
    aria-label={title}>
    <div className="flex flex-wrap items-center justify-between gap-2">
      <Heading className="flex items-center gap-2 font-semibold text-sm">
        <History size={16} aria-hidden="true" style={accent} />{title}
      </Heading>
      {database && database !== 'all' && caseID(caseRow) &&
        <a className="py-1 text-xs underline" style={accent}
          href={caseLink('changes', caseRow) + '&tab=executed'}>Issue history</a>}
    </div>
    {hiddenChange && <Latest items={items} />}
    <ol className="mt-3 ml-2">
      {rows.map((item, i) => <ActivityRow key={item.action.id || i} item={item}
        database={database} canReview={canReview} />)}
    </ol>
    {extra > 0 && <button type="button" aria-expanded={expanded}
      className="py-2 text-sm underline" style={accent} onClick={() => setExpanded(!expanded)}>
      {expanded ? 'Show fewer records' : `Show ${extra} older record${extra === 1 ? '' : 's'}`}
    </button>}
    <details className="mt-2 text-xs" style={muted}>
      <summary className="cursor-pointer py-2">What does verified mean?</summary>
      <p>Applied means the database accepted the change. Verified means a follow-up check passed.
        An attempt alone does not tell you whether the change took effect.</p>
    </details>
  </section>
}

export function CaseActivity({ caseRow, focused, canReview, standalone }) {
  const rows = Array.isArray(caseRow.actions) ? caseRow.actions : []
  const items = rows.filter(Boolean).map(event).sort((a, b) => b.at - a.at)
  if (!items.length && !caseRow.actions_unavailable) {
    return focused && (standalone || FINDING_SOURCES.has(caseRow.source_type))
      ? <p className="mt-3 text-sm" style={muted}>No linked changes or requests to show.</p>
      : null
  }
  return <>
    {caseRow.actions_unavailable && <p role="status" data-testid="case-actions-unavailable"
      className="mt-3 text-sm" style={{ color: 'var(--yellow)' }}>
      Some action history could not be read. Check prior attempts before making another change.
    </p>}
    {items.length > 0 && (focused
      ? <Timeline caseRow={caseRow} items={items} canReview={canReview} standalone={standalone} />
      : <Latest items={items} />)}
  </>
}
