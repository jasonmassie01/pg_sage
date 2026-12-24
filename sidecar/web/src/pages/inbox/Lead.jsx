import { AlertTriangle, ArrowUpRight, CheckCircle2, Clock, Inbox, UserRound } from 'lucide-react'
import { firstTask, ownsDecision } from '../../lib/inboxTriage'
import { exactTime } from '../../lib/inboxActivity'
import { formatTime } from '../../lib/time'
import { isHighRisk } from '../../lib/riskTier'
import { Handoff } from './Handoff'
import { Measurement, WatchTimes } from './Measurement'

const colors = {
  danger: 'red', warning: 'yellow', good: 'green', info: 'accent', quiet: 'text-secondary',
}
const icons = { good: CheckCircle2, info: Clock, quiet: Inbox }
const labels = {
  sage: 'pg_sage is watching', none: 'No action due', operator: 'Operator', admin: 'Administrator',
}
const muted = { color: 'var(--text-secondary)' }

function Owner({ owner, role }) {
  const canAct = ownsDecision(role, owner)
  const handoff = !canAct && ['admin', 'operator'].includes(owner)
  return <span className="inline-flex items-center gap-1.5 font-medium" style={muted}>
    {owner === 'sage' ? <Clock size={14} aria-hidden="true" /> :
      owner !== 'none' && <UserRound size={14} aria-hidden="true" />}
    {handoff ? 'Hand off to ' : ''}{labels[owner]}
  </span>
}

function Detail({ task, transfer }) {
  if (!task.detail && !task.subject) return null
  return <div className="space-y-1 text-sm">
    {transfer ? <p>Send the reference to the reviewer. Your role cannot decide this request.</p>
      : task.detail && <p>{task.detail}</p>}
    {task.subject && <p style={muted} className="line-clamp-2">{task.subject}</p>}
  </div>
}

function LeadFooter({ task, refresh }) {
  return <div className="flex flex-wrap gap-x-4 items-center text-sm empty:hidden">
    {task.reference && <span className="text-xs min-w-0" style={muted}>
      {task.refLabel}{' '}<code>{task.reference}</code>
    </span>}
    {task.href && <a href={task.href} style={{ color: 'var(--accent)' }}
      className="inline-flex items-center gap-1 underline underline-offset-4 py-2 font-medium">
      {task.link}<ArrowUpRight size={15} aria-hidden="true" /></a>}
    {task.refresh && <button type="button" onClick={refresh}
      className="underline underline-offset-4 py-2 font-medium" style={{ color: 'var(--accent)' }}>
      Refresh Inbox</button>}
  </div>
}

export function Lead({ items, visit, database, role, gap, refresh }) {
  const rows = [...visit.outstanding, ...visit.changes]
  const task = firstTask(items, rows, gap, database)
  const transfer = task.proposal && !ownsDecision(role, task.owner)
  const color = 'var(--' + colors[task.level] + ')'
  const Icon = icons[task.level] || AlertTriangle
  return (
    <section className="rounded-xl border border-l-4 px-4 py-3 sm:px-5 space-y-2 min-w-0
      [overflow-wrap:anywhere]" aria-label="First priority" data-testid="inbox-lead"
      style={{ borderColor: 'var(--border)', borderLeftColor: color,
        background: 'var(--bg-card)', color: 'var(--text-primary)' }}>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm">
        <span className="inline-flex gap-2 items-center font-semibold min-w-0" style={{ color }}>
          <Icon size={17} className="shrink-0" aria-hidden="true" />
          <bdi>{task.database === 'all' ? 'All databases' : task.database}</bdi>
        </span>
        {task.level === 'quiet' ? <span style={muted}>Inbox activity</span>
          : <Owner owner={task.owner} role={role} />}
        {isHighRisk(task.risk) &&
          <span className="font-semibold" style={{ color: 'var(--red)' }}>High risk</span>}
        {exactTime(task.expires) !== null &&
          <span style={muted}>Expires{' '}
            <time dateTime={task.expires}>{formatTime(task.expires)}</time>
          </span>}
      </div>
      <h2 className="text-lg font-semibold leading-tight sm:text-xl">{task.heading}</h2>
      <div className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
        <p>{task.state}</p>
        {task.result && <p className="font-semibold" style={{ color }}>{task.result}</p>}
      </div>
      <Measurement row={task.row} />
      <WatchTimes watch={task.row?.watch} />
      <Detail task={task} transfer={transfer} />
      {gap && !task.refresh &&
        <p className="text-sm" style={{ color: 'var(--yellow)' }}>
          Coverage incomplete · {gap.source}{gap.database && ' · ' + gap.database}
        </p>}
      <LeadFooter task={task} refresh={refresh} />
      {transfer && !gap && <Handoff task={task} />}
    </section>
  )
}
