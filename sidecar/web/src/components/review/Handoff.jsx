import { ArrowUpRight } from 'lucide-react'
import { planHref, reviewHref } from '../../lib/review'
import { formatTime } from '../../lib/time'
import { CopyHandoff } from '../CopyHandoff'
import { Followup } from './Followup'
import { checkedFollowup, followupSummary } from './reviewFollowup'
import { QueryIDLink } from './QueryIDLink'
import { changes, clue, difference, indexLabel, interval, mean, owners, ratioText,
  plannerSummary, scopedBrief, summary, volume } from './handoffText'
import './handoff.css'

function Owner({ brief: b, role }) {
  const human = b.owner === 'operator' || b.owner === 'admin'
  const refer = human && (role === 'viewer' || b.owner === 'admin' && role === 'operator')
  return <div className="handoff-owner">
    <strong>{owners[b.owner]}{b.owner !== 'none' && ' acts next'}</strong>
    <span>{changes[b.change]}</span>
    {refer && <span>Read-only for you · pass this to the {owners[b.owner].toLowerCase()}</span>}
  </div>
}

function Comparison({ data: c, database, change }) {
  const historical = ['monitoring', 'settled', 'reverted'].includes(change)
  return <div className="handoff-measure">
    {historical && <p className="font-semibold">Before the change</p>}
    <div className="flex items-center gap-x-3 flex-wrap">
      <strong>{ratioText(c.ratio)}</strong>
      <span>{c.doubled ? 'Per-call regression' : 'Below 2× per call'}</span>
    </div>
    <p>Prior hour · {mean(c, 'prior_ms')} / call · {c.prior_calls} calls</p>
    <p>Latest measured hour · {mean(c, 'recent_ms')} / call · {c.recent_calls} calls</p>
    <p className="mt-1">Query <QueryIDLink id={c.query_id} database={database} /></p>
    {c.recent_ms === 0 && <p>Exact zero recorded in the recent hour</p>}
    {c.time_change_ms !== 0 && <p>
      Total from {c.time_change_ms > 0 ? 'slower' : 'faster'} calls ·{' '}
      {difference(c.time_change_ms)} at recent volume
    </p>}
    {volume(c) && <p>Total from call count · {difference(c.volume_change_ms)} at the prior mean</p>}
    {volume(c) && <p className="font-medium">{volume(c)} · separate from time per call</p>}
    <p className="text-xs mt-1">{interval(c)}</p>
    <details className="mt-2">
      <summary data-testid="handoff-calculation">How to read these numbers</summary>
      <p>Each hour needs at least 10 calls, usable samples and no reset. Twice the prior
        mean or more flags a regression. The comparison predates any linked change.</p>
      <p>Difference in total execution time from the per-call change at recent volume
        {' '}<strong>{difference(c.time_change_ms)}</strong>. Difference from call count at
        the prior mean <strong>{difference(c.volume_change_ms)}</strong>.</p>
      <p>These describe observed work, not predicted savings. They cannot prove a cause.</p>
    </details>
  </div>
}

function Decision({ brief: b, role, followup, run, planner, pinned }) {
  const plan = run.plan
  const refresh = b.task === 'refresh'
  const failed = run.stages?.find(s => s.name === 'failure' && s.state === 'failed')?.finished_at
  return <div className="handoff-decision">
    <Owner brief={b} role={role} />
    <h3>{b.heading}</h3>
    {b.target && <p>Target <code>{indexLabel(b)}</code></p>}
    <p>{b.detail}</p>
    {planner && <p>{planner}</p>}
    {Number.isFinite(Date.parse(failed)) && <p>Failure recorded {formatTime(failed)}</p>}
    {b.change === 'reverted' && !followup?.recovery &&
      <p>No post-reversal comparison is attached to this review.</p>}
    {!b.check_at && b.change === 'monitoring' && b.task === 'observe' &&
      ['executed', 'judging'].includes(plan?.step_state) &&
      !plan.action_outcome?.includes('roll') &&
      <p>Watch deadline unavailable · check the plan for updates.</p>}
    {b.check_at && <p>{b.check_label} <strong>{formatTime(b.check_at)}</strong></p>}
    <div className="flex items-start flex-wrap gap-2 mt-3">
      {refresh && pinned && <a className="handoff-link" href={reviewHref(b.database)}>
        Check latest evidence<ArrowUpRight size={16} aria-hidden="true" /></a>}
      {b.plan_id && <a className={refresh ? 'underline px-2 py-2' : 'handoff-link'}
        href={planHref(b.plan_id, b.database)}>
        View plan #{b.plan_id}<ArrowUpRight size={16} aria-hidden="true" /></a>}
      <CopyHandoff text={summary(b, planner) + followupSummary(followup)} />
    </div>
  </div>
}

export function Handoff({ run, database, role, pinned = true }) {
  const b = scopedBrief(run, database)
  if (!b) return <p role="alert">Refresh the investigation. Its handoff does not match
    the current evidence.</p>
  const f = checkedFollowup(run, b)
  return <section aria-label="Next step" className="review-handoff" data-task={b.task}>
    <Decision brief={b} role={role} followup={f} run={run} pinned={pinned}
      planner={plannerSummary(run, b)} />
    {b.comparison
      ? <Comparison data={b.comparison} database={database} change={b.change} />
      : <div className="handoff-measure">
        <strong>No reliable comparison</strong><p>{b.missing}</p>
      </div>}
    {clue(b) && <p className="handoff-clue">
      <strong>Evidence check</strong> {clue(b)}</p>}
    <Followup report={f} database={database} />
  </section>
}
