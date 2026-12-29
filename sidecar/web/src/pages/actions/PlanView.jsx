import { splitPhase } from './refreshItems'
import { RefreshPhase } from './RefreshPhase'
import { useLayoutEffect, useRef, useState } from 'react'
import { unconfirmedDecision, usePlanLock } from './usePlanLock'
import { actionKey, bindPlan, exactID, planBlocker, planEffects } from './planSafety'
import { stageGates } from './planGates'
import { planRisk, riskText } from './planRisk'
import { showApprovalWindow, sourceRun, usePlanExpiry } from './usePlanExpiry'
import { ledgerHref } from './actionFocus'
import { PlanDecisions } from './PlanDecisions'
import { useAPI } from '../../hooks/useAPI'
import { reviewHref } from '../../lib/review'
import { ErrorBanner } from '../../components/ErrorBanner'
import { formatTime } from '../../lib/time'
import { PlanApproval, VOIDED } from './PlanApproval'
import { PlanResults } from './PlanResults'
import { PlanStageRow } from './PlanStageRow'
import { QueryIDLinks } from '../../components/review/QueryIDLink'
import {
  PLAN_STATUS, exactQueryIDs, expectedText, haltSummary, originText, postPlanDecision,
  priorStepNumbers, receiptDigest, sortedSteps, stagesText,
} from './plans'

// PlanView is one plan at #/changes?tab=plans&plan=<id>&database=<db>
// (ux-03): the header (goal, scope, expected effect, risk, origin,
// evidence pack), a halted plan's summary, the approval controls and the
// ordered stages, polled from plan-03a's GET /api/v1/plans/{id}. Measured
// effects come from ux-02a's outcome ledger, read only once a stage ran.

const muted = { color: 'var(--text-secondary)' }
const STEP_APPROVABLE = new Set(['pending', 'awaiting_approval'])

function dbQuery(db) {
  return db && db !== 'all' ? `?database=${encodeURIComponent(db)}` : ''
}

function Scope({ scope, database }) {
  const objects = scope?.objects?.length ? scope.objects.join(', ') : ''
  const q = exactQueryIDs(scope?.queryids, scope?.queryids_text) || []
  if (!objects && !q.length) return 'not stated'
  return <>{objects}{objects && q.length > 0 && ' · '}
    {q.length > 0 && <>{q.length === 1 ? 'query' : 'queries'}{' '}
      <QueryIDLinks ids={q} database={database} /></>}</>
}

function approvalText(detail) {
  const prior = priorStepNumbers(detail)
  if (!prior) return 'Refresh the plan to check prior approvals.'
  if (prior.length) return `Already approved separately · ${stagesText(prior)}`
  const { coverage } = detail
  const never = (coverage || []).filter(c => c.needs_own_approval).map(c => c.ordinal)
  if (!coverage.length) return ''
  if (!never.length) return coverage.length === 1
    ? 'One stage to approve' : `One approval can cover all ${coverage.length} stages`
  return `${stagesText(never)} always ${never.length === 1 ? 'needs its' : 'need their'} `
    + 'own approval'
}

function ReviewOrigin({ detail, id, database }) {
  const { plan, database: db } = detail
  if (typeof db !== 'string' || !db.trim() || db === 'all') return null
  if (database && database !== 'all' && database !== db) return null
  if (exactID(plan.id) !== exactID(id)) return null
  const run = sourceRun(plan)
  if (!run) return null
  return <a className="underline" style={{ color: 'var(--accent)' }}
    href={reviewHref(db) + '&run=' + run}>Source investigation #{run}</a>
}

function ApprovalWindow({ plan }) {
  if (!showApprovalWindow(plan)) return null
  const deadline = plan.evidence_expires_at
  return <details className="min-w-0">
    <summary className="cursor-pointer text-[13px] leading-snug" style={{ color: 'var(--yellow)' }}>
      Approval closes <time dateTime={deadline}>{formatTime(deadline)}</time> at the latest,
      sooner if the issue clears.</summary>
    <p>pg_sage checks the evidence again before approval and execution.
      If the evidence has changed, open the latest review.</p>
  </details>
}

function PlanRisk({ steps }) {
  const risk = planRisk(steps)
  const text = riskText(risk)
  const color = risk.tier === 'high' ? 'var(--red)' : 'var(--yellow)'
  return <>
    {text && <strong className="text-[13px]"
      style={{ color: risk.tier === 'safe' ? 'var(--text-primary)' : color }}>
      {text}{risk.manual && risk.tier && ' SQL'}</strong>}
    {risk.manual && <strong className="text-[13px]">Operator task</strong>}
  </>
}

function PlanReferences({ detail, steps }) {
  const p = detail.plan
  const expected = steps.map(s => `stage ${s.ordinal} ${expectedText(s)}`).join('; ')
  return <div className="grid grid-cols-3 gap-1 sm:flex sm:flex-wrap sm:gap-x-3 text-xs"
    style={muted}>
    <details className="min-w-0 open:col-span-full">
      <summary className="cursor-pointer py-1">Scope &amp; impact</summary>
      <p>Scope: <Scope scope={p.scope} database={detail.database} /></p>
      <p>Expected: {expected || 'no stages'}</p>
      <p>Origin: {originText(p)}</p>
      {steps.some(s => s.kind === 'action') && <p>
        The highest reported SQL risk covers automated stages. Review operator tasks separately.
      </p>}
    </details>
    {p.pack_hash && <details className="min-w-0 open:col-span-full">
      <summary className="cursor-pointer py-1">Evidence pack</summary>{' '}
      <code className="break-all">{p.pack_hash}</code>
    </details>}
    {receiptDigest(p) && <details className="min-w-0 open:col-span-full">
      <summary className="cursor-pointer py-1">Receipt digest</summary>{' '}
      <code className="break-all">{receiptDigest(p)}</code>
    </details>}
  </div>
}

function PlanHeader({ detail, steps, id, database, blocked, outcomes }) {
  const p = detail.plan
  return <div data-testid="plan-header" className="rounded border px-3 py-2 space-y-1 text-sm"
    style={{ borderColor: 'var(--border)', background: 'var(--bg-card)',
      overflowWrap: 'anywhere' }}>
    <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
      <span className="text-sm font-semibold" style={{ color: 'var(--accent)' }}>
        <bdi>{detail.database}</bdi> · Plan #{p.id}</span>
      <span className="text-[13px] rounded px-2 font-medium"
        style={{ background: 'var(--bg-hover)' }}>{PLAN_STATUS[p.status] || p.status}</span>
      <PlanRisk steps={steps} />
    </div>
    <h3 className="text-base sm:text-lg font-semibold leading-tight">{p.goal}</h3>
    <PlanResults plan={p} steps={steps} results={outcomes.byAction} />
    <div className="flex flex-wrap gap-x-3 gap-y-1">
      {!blocked && p.status === 'proposed' && steps.length > 0 &&
        <p>{approvalText(detail)}</p>}
      <ReviewOrigin detail={detail} id={id} database={database} />
      <ApprovalWindow plan={p} />
    </div>
    <PlanReferences detail={detail} steps={steps} />
    {p.pause_reason && <p style={{ color: 'var(--yellow)' }}>Paused: {p.pause_reason}</p>}
  </div>
}

// voided: the plan has approvals but none live at its current hash.
function voided(detail) {
  const list = Array.isArray(detail.approvals) ? detail.approvals : []
  const hash = detail.plan_hash || detail.plan.plan_hash
  return list.length > 0 && !list.some(a => !a.voided_at && a.plan_hash === hash)
}

// The detail endpoint orders approvals by ID, oldest first. A stale review
// can void an unchanged plan. Never attribute it to an older approval or
// display a free-form void_reason supplied by the server.
function lastVoidedApproval({ approvals, plan, plan_hash: hash }) {
  const fingerprint = value => typeof value === 'string' && /^[0-9a-f]{64}$/.test(value)
  if (!fingerprint(hash) || hash !== plan.plan_hash) return null
  let previous = 0n
  for (const approval of approvals) {
    const id = exactID(approval.id)
    if (!id || BigInt(id) <= previous || exactID(approval.plan_id) !== plan.id) return null
    previous = BigInt(id)
  }
  const last = approvals.at(-1)
  if (!last || !fingerprint(last.plan_hash)) return null
  const time = value => typeof value === 'string' && /^\d{4}-\d\d-\d\dT/.test(value)
    ? Date.parse(value) : NaN
  return time(last.decided_at) <= time(last.voided_at) ? last : null
}

function inactiveUpgrade({ plan, database }) {
  const prefix = `post_upgrade:${database}:`
  const held = plan.status === 'proposed' && Boolean(plan.pause_reason)
  return (plan.status === 'voided' || held) && plan.origin === 'generator' &&
    typeof plan.origin_ref === 'string' && plan.origin_ref.startsWith(prefix) &&
    /^\d+$/.test(plan.origin_ref.slice(prefix.length)) &&
    !sortedSteps(plan).some(step => step.runtime?.action_log_id)
}

function voidExplanation(detail) {
  if (inactiveUpgrade(detail) && detail.plan.status === 'voided') {
    return 'Check the upgraded database again before planning maintenance. This proposal is closed.'
  }
  const approval = lastVoidedApproval(detail)
  if (!approval) return null
  const { plan, database } = detail
  const reason = approval.void_reason
  if (approval.plan_hash !== detail.plan_hash) {
    if (plan.status === 'proposed' && (reason == null || reason === 'edited')) return VOIDED
    if (plan.status === 'voided' && reason === 'hash_mismatch') return VOIDED
    return null
  }
  if (plan.status === 'cancelled' && reason === 'cancelled') {
    return 'Approval voided when this plan was cancelled. Check the stage results before acting.'
  }
  if (plan.status !== 'voided' || !sourceRun(plan)) return null
  if (reason !== 'review_stale' && reason !== 'review_expired') return null
  return <>Approval voided. {reason === 'review_expired'
    ? 'The review evidence expired.' : 'The review could not be revalidated.'}{' '}
    <a className="underline" href={reviewHref(database)}>Open latest review</a></>
}

const uncertain = reason => reason?.startsWith('interrupted_unknown')

function ReconcileSteps({ steps, database }) {
  const held = steps.filter(({ runtime }) =>
    !runtime?.resumed_at && uncertain(runtime?.state_reason))
  if (held.length === 0) return null
  return <div data-testid="plan-reconciliation" className="min-w-0 space-y-2 break-words">
    <ul className="space-y-1">
      {held.map(({ ordinal, runtime }) => {
        const queue = exactID(runtime.queue_id)
        const reference = queue ? `Queue #${queue}` : 'Queue reference unavailable'
        const reason = runtime.state_reason.replace(/^interrupted_unknown:?\s*/, '')
        return <li key={ordinal}>
          <strong>Stage {ordinal} · {reference}</strong>
          <p>{reason || 'An outcome is still unknown.'}</p>
        </li>
      })}
    </ul>
    <p><strong>Do not retry.</strong> The database owner needs to match the attempt to the
      approval, database logs and current object. This plan cannot resume.</p>
    <p>The absence of an entry does not prove that a change failed.
      {' '}<a className="underline" href={ledgerHref(database)}
        style={{ color: 'var(--accent)' }}>Open Ledger for {database}</a></p>
  </div>
}

function HaltSummary({ plan, database }) {
  const h = haltSummary(plan)
  if (!h) return null
  const line = (label, list) => list.length > 0 && <p>{label}: {stagesText(list)}</p>
  return <div data-testid="plan-halted" role="status" className="rounded border p-3 text-sm
    space-y-1" style={{ borderColor: 'var(--yellow)', color: 'var(--text-primary)' }}>
    <p className="font-medium">{h.halted ? `Halted at stage ${h.halted}` : 'Halted'}
      {h.reason && !uncertain(h.reason) ? `: ${h.reason}` : ''}</p>
    <ReconcileSteps steps={sortedSteps(plan)} database={database} />
    {line('Reverted', h.reverted)}
    {line('Kept', h.kept)}
    {line('Never started', h.notStarted)}
  </div>
}

function useOutcomes(detail, pollMs) {
  const ran = sortedSteps(detail?.plan).some(s => s.runtime?.action_log_id)
  const db = detail?.database
  const id = detail?.plan?.id
  const url = ran && db && id ? `/api/v1/outcomes?${new URLSearchParams({
    database: db, plan_id: id })}` : null
  const res = useAPI(url, pollMs)
  const rows = res.data ? res.data.rows : []
  // A failed read says so on each stage that ran, never "not measured yet".
  const errors = Array.isArray(res.data?.errors) ? res.data.errors : []
  const partial = errors.find(e => !e?.database || e.database === db)
  const failure = res.error || partial?.error || (partial || res.data?.truncated
    ? 'The ledger response was incomplete' : '')
  const effects = planEffects(detail, rows)
  return { byAction: effects.byAction, error: url ? String(failure || effects.error || '') : '' }
}

// A decision may return after navigation. A second read of the old plan
// must never cancel or replace the read of the newly opened plan.
function useDecisionRefresh(refetch) {
  const open = useRef(false)
  useLayoutEffect(() => {
    open.current = true
    return () => { open.current = false }
  }, [])
  return () => open.current && refetch()
}

function useStepApproval(detail, refetch, lock) {
  const [error, setError] = useState('')
  const approve = async step => {
    if (!lock.acquire()) return
    setError('')
    const report = message => setError(`Stage ${step.ordinal} · ${message}`)
    const stepID = exactID(step.id, step.id_text)
    const url = `/api/v1/plans/${detail.plan.id}/steps/${stepID}/approve`
      + dbQuery(detail.database)
    try {
      const res = await postPlanDecision(url, { plan_hash: detail.plan_hash })
      if (!res.ok) report(res.code === 'content_changed' ? VOIDED : res.message)
      if (res.ok || res.status === 409 || res.code === 'content_changed') await refetch()
    } catch (err) {
      report(unconfirmedDecision(err))
      await refetch()
    } finally {
      lock.release()
    }
  }
  return { busy: lock.busy, error, approve }
}

function stepApprovable(detail, step, cov, canReview) {
  const live = !voided(detail) && (detail.approvals || []).length > 0
  return canReview && live && ['approved', 'running'].includes(detail.plan.status)
    && step.kind === 'action' && cov && !cov.covered
    && STEP_APPROVABLE.has(step.runtime?.state)
}

function Stages({ detail, steps, outcomes, canReview, stepApproval, observation, gates, cov }) {
  const operatorReady = canReview && !observation && !stepApproval.busy &&
    detail.plan.status === 'running' && !!detail.approvals.length && !voided(detail)
  if (steps.length === 0) {
    return detail.plan.status === 'proposed' ? null
      : <p className="text-sm" style={muted}>This plan has no steps</p>
  }
  const phase = splitPhase(detail.plan, steps)
  const rows = items => items.map(s => <PlanStageRow key={s.ordinal} step={s}
      edges={gates && detail.plan.edges}
      next={gates?.get(s.ordinal)?.next} required={gates?.get(s.ordinal)?.required}
      outcome={outcomes.byAction.get(actionKey(s))}
      ledgerError={s.runtime?.action_log_id ? outcomes.error : ''} busy={stepApproval.busy}
      database={detail.database} planID={detail.plan.id} observation={observation}
      operatorReady={operatorReady}
      onApproveStep={stepApprovable(detail, s, cov.get(s.ordinal), canReview)
        ? stepApproval.approve : null} />)
  const stages = <ul data-testid="plan-stages" className="space-y-2"
    style={steps.length > 4 ? { maxHeight: '70vh', overflowY: 'auto' } : undefined}>
    {phase > 0 && <RefreshPhase key={detail.plan_hash} items={steps.slice(0, phase)}
      rows={rows} />}
    {rows(steps.slice(phase))}
  </ul>
  if (!inactiveUpgrade(detail)) return stages
  return <details>
    <summary className="cursor-pointer text-sm">View original stages</summary>
    {stages}
  </details>
}

// Decisions refetch immediately. Keep the fast cadence while a stage can
// advance, and halve the traffic when the plan is waiting on an operator.
function planInterval(detail) {
  return ['approved', 'running'].includes(detail?.plan?.status) ? 5000 : 10000
}

export function PlanView({ id, database, canReview = false, pollMs,
  modeForDatabase = () => null, paused = false }) {
  const url = `/api/v1/plans/${encodeURIComponent(id)}${dbQuery(database)}`
  const plan = useAPI(url, pollMs ?? planInterval)
  const detail = bindPlan(plan.data, id, database)
  if (!detail && plan.data != null) {
    return <div data-testid="plan-header" role="alert">Could not verify this plan and database.
      Open its current link from the plan list.</div>
  }
  if (!detail) {
    return plan.error ? <ErrorBanner message={`The plan could not be loaded: ${plan.error}`}
      onRetry={plan.refetch} />
      : <p className="text-sm" style={muted}>Loading the plan…</p>
  }
  return <BoundPlan key={JSON.stringify([detail.database, detail.plan.id])}
    detail={detail} plan={plan} paused={paused} canReview={canReview} pollMs={pollMs}
    observation={modeForDatabase(detail.database) === 'observation'} />
}

function BoundPlan({ detail, plan, paused, canReview, pollMs, observation }) {
  const expiry = usePlanExpiry(detail.plan)
  const outcomes = useOutcomes(detail, pollMs ?? planInterval(detail))
  const lock = usePlanLock()
  const refresh = useDecisionRefresh(plan.refetch)
  const stepApproval = useStepApproval(detail, refresh, lock)
  const steps = sortedSteps(detail.plan)
  const inactive = inactiveUpgrade(detail)
  const issue = expiry || planBlocker(detail, steps)
  const rules = issue || voided(detail) ? [] : detail.coverage
  const cov = new Map(rules.map(c => [c.ordinal, c]))
  const gates = stageGates(steps, detail.plan.edges, cov, priorStepNumbers(detail))
  const blocked = issue ||
    (!gates && 'Stage dependencies are inconsistent. Refresh or rebuild the plan.')
  const stale = Boolean(paused || plan.error || plan.stale)
  return <div className="space-y-2 sm:space-y-3" data-testid="plan-view">
    {plan.error && <ErrorBanner message={`The plan could not be refreshed: ${plan.error}`}
      onRetry={plan.refetch} />}
    <PlanHeader detail={detail} steps={steps} id={detail.plan.id} database={detail.database}
      outcomes={outcomes} blocked={blocked} />
    {(voided(detail) || detail.plan.status === 'voided') && <p data-testid="plan-voided"
      role="status" className="text-sm" style={{ color: 'var(--yellow)' }}>
      {voidExplanation(detail) || 'Check the latest plan and stage results before acting.'}
    </p>}
    <HaltSummary plan={detail.plan} database={detail.database} />
    {blocked && <p role="alert" className="text-sm">{blocked}</p>}
    {outcomes.error && <p role="alert">
      Outcome refresh unavailable. Any measurements shown are from the last successful read.
    </p>}
    <Stages detail={detail} steps={steps} outcomes={outcomes} gates={gates} cov={cov}
      canReview={canReview && !blocked && !stale && !inactive}
      stepApproval={stepApproval} observation={observation} />
    {canReview && stepApproval.error && <p role="alert" className="text-sm"
      style={{ color: 'var(--red)' }}>{stepApproval.error}</p>}
    <PlanApproval detail={detail} database={detail.database} canReview={canReview}
      blocked={stale || !!blocked || inactive} observation={observation} lock={lock}
      onDecided={refresh} onChanged={refresh} />
    {canReview && <PlanDecisions detail={detail} refetch={refresh} stale={stale}
      blocked={!!blocked} database={detail.database} lock={lock} />}
  </div>
}
