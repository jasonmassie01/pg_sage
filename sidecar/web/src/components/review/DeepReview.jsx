import { useEffect, useRef, useState } from 'react'
import { ComparisonDetails, RegressionDecision } from './RegressionDecision'
import { ReviewEvidence, ReviewPlan } from './ReviewEvidence'
import { isSignalStage, reviewHref, reviewRunID } from '../../lib/review'
import { apiSend } from '../../lib/api'
import { GradeTriggers } from './GradeCard'
import { QueryIDLink } from './QueryIDLink'
import { formatTime } from '../../lib/time'
import { useConfirm } from '../../hooks/useConfirm'
import { Handoff } from './Handoff'
import { Maintenance } from './Maintenance'
import { ratioText, scopedBrief, scopedPilot } from './handoffText'

const secondary = { color: 'var(--text-secondary)' }
const labels = {
  investigating: 'Investigating', waiting_observation: 'Waiting for observations',
  failed: 'Failed', expired: 'Expired', cancelled: 'Cancelled', inconclusive: 'Inconclusive',
  concluded: 'Concluded', queued: 'Queued',
  waiting_operator: 'Paused · Administrator decision required',
}
// ACTIVE are the states with work left; a finished run has no budget or deadline to show.
const ACTIVE = new Set(['queued', 'investigating', 'waiting_observation', 'waiting_operator'])
const receipts = {
  pause: 'Investigation paused.',
  resume: 'A fresh evidence check is scheduled.',
  cancel: 'Cancellation recorded.',
}

function InvestigationControls({ run, database, refresh }) {
  const active = useRef(false)
  // A late refresh from an unmounted run would abort the new database's grade request.
  useEffect(() => () => { active.current = false }, [])
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [receipt, setReceipt] = useState('')
  const { askConfirm, dialog } = useConfirm()
  async function cancel() {
    const id = reviewRunID(run)
    const ok = await askConfirm({ title: `Cancel investigation #${id} on ${database}?`,
      action: `Cancel investigation #${id}`, database,
      consequence: 'Collected observations are discarded and the run cannot be resumed. '
        + 'Existing plans are unchanged.' })
    if (ok) await send('cancel')
  }
  async function send(action) {
    if (active.current) return
    active.current = true
    setBusy(true)
    setError('')
    setReceipt('')
    const path = '/api/v1/databases/' + encodeURIComponent(database) + '/review/runs/'
    try {
      await apiSend('POST', path + encodeURIComponent(reviewRunID(run)) + '/' + action, {})
      if (!active.current) return
      setReceipt(receipts[action])
      refresh()
    } catch (err) {
      if (!active.current) return
      setError(err instanceof Error ? err.message : String(err))
      if (err?.status === 409) refresh()
    } finally {
      if (active.current) setBusy(false)
      active.current = false
    }
  }
  const canPause = ['queued', 'investigating', 'waiting_observation'].includes(run.state)
  const canResume = ['waiting_operator', 'waiting_observation'].includes(run.state)
  if (!canPause && !canResume) return null
  return <div className="space-y-2">
    <div className="flex gap-2 flex-wrap">
      {canPause && <button type="button" className="rounded border px-3 py-1" disabled={busy}
        onClick={() => send('pause')}>Pause investigation</button>}
      {canResume && <button type="button"
        className="rounded border px-3 py-1" disabled={busy} onClick={() => send('resume')}>
        Resume investigation</button>}
      <button type="button" className="rounded border px-3 py-1" disabled={busy}
        onClick={cancel}>Cancel investigation</button>
    </div>
    <p style={secondary}>Pausing stops investigation reads until resumed or expired.
      Resuming checks for new evidence. Cancelling ends this investigation for good
      and leaves existing plans unchanged.</p>
    {dialog}
    {error && <p role="alert">{error}</p>}
    {receipt && <p role="status">{receipt}</p>}
  </div>
}

function Evidence({ run, database }) {
  const d = run.discovery || {}
  const o = run.observation
  return <div className="space-y-1">
    {d.query_id && <p>Query <QueryIDLink id={d.query_id} database={database} />
      {d.calls > 0 && <> · {d.calls} calls</>}
      {Number.isFinite(d.ratio) && d.ratio >= 0 &&
        <> · {ratioText(d.ratio)} baseline</>}</p>}
    {d.from && d.to && <p>Compared hours: {formatTime(d.from)} – {formatTime(d.to)}
      <span style={secondary}> (prior hour, then recent hour)</span></p>}
    {d.formula && <p style={secondary}>{d.formula}</p>}
    <ComparisonDetails data={d} />
    {d.alternative && <p>Alternative explanation — {d.alternative}</p>}
    {d.followup && <p>Next check — {d.followup}</p>}
    {o && <p>{o.target} · {o.required_hours} hours required · {o.profile} · {o.state}
      {o.expires_at && <> · expires {formatTime(o.expires_at)}</>}</p>}
    {o?.collection && <p style={secondary}>
      Collection {o.collection.id} · {o.collection.state} · {o.collection.observed_hours} of{' '}
      {o.required_hours} hours observed from existing query rollups
      {o.collection.observed_until && <> · through {formatTime(o.collection.observed_until)}</>}
    </p>}
    {o?.last_error && <p>{o.last_error}</p>}
    {run.pack_hash && <p style={secondary} className="break-all font-mono text-xs">
      Evidence pack {run.pack_hash}</p>}
  </div>
}

function Conclusions({ report }) {
  const analysis = report?.analysis || {}
  const decision = report?.decision || {}
  return <div className="space-y-1">
    <h3 className="font-semibold">Advisory issues</h3>
    {decision.message && <p>{decision.message}</p>}
    {(analysis.ranked || []).map(r => <p key={r.candidate_id}>{r.kind} · {r.target}
      <span style={secondary}> · {(r.evidence_ids || []).join(', ')}</span></p>)}
    {(analysis.hypotheses || []).map((h, i) =>
      <p key={i}>Hypothesis — {h.title} {h.rationale}</p>)}
    {(decision.advice || []).map((a, i) => <div key={i}>
      <p>{a.title || a.kind} · {a.target}</p>
      <p style={secondary}>{a.detail || a.reason} {(a.evidence_ids || []).join(', ')}</p>
    </div>)}
    {(decision.plan?.steps || []).map(step => <details key={step.ordinal}>
      <summary>Draft stage {step.ordinal} · {step.action_type || step.kind}</summary>
      <pre className="whitespace-pre-wrap break-all">{step.proposed_sql}</pre>
      <p>{step.metric} · {(step.evidence_ids || []).join(', ')}</p>
    </details>)}
    <p style={secondary}>This review cannot execute changes.</p>
  </div>
}

function EvidenceDetails({ run, database }) {
  const observations = <>
    <Evidence run={run} database={database} />
    <RegressionDecision pilot={scopedPilot(run, database)} linked={Boolean(run.plan)} />
    <ReviewEvidence run={run} />
  </>
  if (!run.handoff) return observations
  return <details className="space-y-3">
    <summary className="cursor-pointer font-semibold">
      Measurements, alternatives and safety checks
    </summary>
    {observations}
  </details>
}

export function DeepReview({ run, database, admin, role, refresh, permalink }) {
  const id = reviewRunID(run)
  const brief = scopedBrief(run, database)
  if (run.handoff && !brief) return <Handoff database={database} run={run} role={role} />
  return <section data-testid="deep-review" className="rounded border p-4 text-sm space-y-3"
    style={{ borderColor: 'var(--border)', background: 'var(--bg-card)',
      overflowWrap: 'anywhere' }}>
    <div>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="font-semibold">Deep Review #{id || 'unavailable'} ·{' '}
          {database && <>{database} · </>}
          {labels[run.state] || run.state}</h2>
        {permalink && id && <a className="underline" style={{ color: 'var(--accent)' }}
          href={reviewHref(database) + '&run=' + id}>Investigation link</a>}
      </div>
      {!brief && <p>{run.objective?.replaceAll('_', ' ')}</p>}
      {!brief && run.reason && <p>{run.reason}</p>}
    </div>
    {brief && <Handoff run={run} database={database} role={role} pinned={!permalink} />}
    <Maintenance stages={run.stages} />
    <GradeTriggers run={{ database, id: run.run_id }} triggers={run.why_now}
      title="Why this investigation ran" />
    <ReviewPlan plan={run.plan} pilot={run.discovery?.pilot} database={database} brief={brief} />
    {admin && id &&
      <InvestigationControls run={run} database={database} refresh={refresh} />}
    <EvidenceDetails run={run} database={database} />
    <ReviewStages run={run} />
    {ACTIVE.has(run.state) && <p style={secondary} className="text-xs">
      Remaining budget · {run.remaining_calls} calls · {run.remaining_tokens} tokens
      {!brief && run.next_wake && <> · next check {formatTime(run.next_wake)}</>}
      {run.deadline && <> · deadline {formatTime(run.deadline)}</>}
    </p>}
  </section>
}

function ReviewStages({ run }) {
  const conclusions = run.report?.analysis || run.report?.decision
  return <>
    <ul className="space-y-1">
      {(run.stages || []).filter(s => !isSignalStage(s)).map(s => <li key={s.name}>
        {s.name.replaceAll('_', ' ')} · {s.state}{s.reason && <> — {s.reason}</>}
        {s.state === 'failed' && typeof s.output?.error_class === 'string' &&
          <span style={secondary}>
            {' · '}{s.output.phase && <>{s.output.phase} · </>}
            {s.output.error_class.replaceAll('_', ' ')}
            {s.output.retryable === true && ' · retryable'}
            {s.output.retryable === false && ' · resolve before retrying'}
          </span>}
      </li>)}
    </ul>
    {conclusions && (run.handoff
      ? <details><summary className="cursor-pointer font-semibold">
        Advisory issues and draft steps</summary><Conclusions report={run.report} /></details>
      : <Conclusions report={run.report} />)}
  </>
}
