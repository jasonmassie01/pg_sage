import {
  dependants, evidenceLabel, exactQueryIDs, expectedText, gateText, ledgerTest, measuredText,
  hasEffect, metricName, stageConflict,
  stageStatus, stagesText, tierText, verdictText,
} from './plans'
import { actionKey, exactID } from './planSafety'
import { stageRisk } from './planRisk'
import { actionLabel } from './workflow'
import { ObservationNote } from './PlanApproval'
import { QueryIDLinks } from '../../components/review/QueryIDLink'

// PlanStageRow is one stage of a plan (ux-03): status, evidence, the exact
// SQL, expected and measured effect, the ladder tier, the gate to the next
// stage and its rollback with what reverting it also reverts. An operator
// stage (plan-02d) reads "You run this" with the exact command and its
// observed landing, and has no rollback: pg_sage never reverts it. Every
// value renders as React text, SQL inside <pre>.

const muted = { color: 'var(--text-secondary)' }
const preStyle = { background: 'var(--bg-primary)', border: '1px solid var(--border)' }

function Code({ id, text }) {
  return <pre data-testid={id} className="rounded p-2 text-[13px] font-mono whitespace-pre-wrap"
    style={{ ...preStyle, overflowWrap: 'anywhere' }}>{text}</pre>
}

// The ledger lists executed changes citing an id, so only a stage that ran
// links there; before that the link would always open an empty page. Each
// id is shown in words, with the id itself as the title.
function EvidenceLinks({ step, database, planID }) {
  const ids = step.evidence_ids
  if (!Array.isArray(ids) || ids.length === 0) return null
  const action = actionKey(step)
  const plan = exactID(planID)
  const scoped = database && database !== 'all' && plan
  const ran = action && (scoped || (!database && !planID))
  const link = id => {
    const params = new URLSearchParams({ evidence: id })
    if (scoped) {
      params.set('database', database)
      params.set('action', action)
      params.set('plan', plan)
    }
    return '#/ledger?' + params
  }
  return <p className="text-xs" style={muted}>Evidence:{' '}
    {ids.map((id, i) => <span key={id}>{i > 0 && ', '}
      {ran ? <a className="underline" style={{ color: 'var(--accent)' }} title={id}
        href={link(id)}>{evidenceLabel(id)}</a>
        : <span title={id}>{evidenceLabel(id)}</span>}</span>)}
  </p>
}

function stageReason(reason) {
  if (reason === 'predecessor_skipped') return 'A prerequisite was skipped.'
  if (reason === 'predecessor_reverted') return 'A prerequisite was reverted.'
  return reason
}

function landingText(step) {
  const l = step.landing
  if (!l?.setting) return step.runtime?.landed_at ? 'landed' : 'waiting for the change'
  return step.runtime?.landed_at ? `${l.setting} reads ${l.value}`
    : `waiting for ${l.setting} to read ${l.value}`
}

function OperatorBody({ step, ready }) {
  const n = step.ordinal
  return <>
    <p className="text-sm font-medium" style={{ color: 'var(--text-primary)' }}>
      {ready ? 'You run this' : 'Reference only. Do not run this command.'}</p>
    <Code id={`plan-stage-command-${n}`} text={step.operator_command || ''} />
    <p className="text-xs" style={muted}>Observed landing: {landingText(step)}</p>
    <p className="text-xs" style={muted}>pg_sage cannot revert this stage
      {step.operator_revert ? `. Manual reversal · ${step.operator_revert}` : ''}</p>
  </>
}

function Rollback({ step, edges }) {
  const n = step.ordinal
  const also = dependants(edges, n)
  if (!step.rollback_sql) {
    return <p className="text-xs" style={muted}>Rollback: none recorded</p>
  }
  return <div className="text-xs space-y-1" style={muted}>
    <div>Rollback:</div>
    <Code id={`plan-stage-rollback-${n}`} text={step.rollback_sql} />
    {also.length > 0 && <p>Pending work in {stagesText(also)} cannot run if this change is
      reverted.</p>}
  </div>
}

function percent(change) {
  if (!Number.isFinite(change)) return 'unavailable'
  return (change > 0 ? '+' : '') + Number(change.toFixed(2)) + '%'
}

function Measurements({ data }) {
  if (!data) return null
  return <>
    {data.reason && <p>{data.reason}</p>}
    {data.readback && <p>Observed setting {data.readback}</p>}
    {Object.entries(data.targets || {}).map(([id, row]) =>
      <p key={id}>Query {id} · {row.metric} {percent(row.change_pct)}
        {row.breach && <strong> · Guardrail breached for {row.breach}{' '}
          {percent(row.breach_pct)}</strong>}</p>)}
  </>
}

function Requirements({ step, database }) {
  if (step.kind === 'check' && step.landing) {
    return <p>Requires {step.landing.setting} to read {step.landing.value}</p>
  }
  const minimum = step.min_evidence
  const ids = exactQueryIDs(step.target_queryids, step.target_queryids_text)
  return <>
    {ids?.length > 0 && <p>Target {ids.length === 1 ? 'query' : 'queries'}{' '}
      <QueryIDLinks ids={ids} database={database} /></p>}
    {minimum && step.target_queryids?.length > 0 &&
      <p>Each target needs {minimum.min_calls || 30} calls and {minimum.min_samples || 30}
        {' '}samples in each window.</p>}
    {step.guardrails?.map(g => <p key={g.metric} title={g.metric}>
      Guardrail for {metricName(g.metric)} permits
      up to {g.max_regress_pct}% regression</p>)}
  </>
}

function TestEvidence({ step, outcome, ledgerError }) {
  if (step.kind !== 'action') return null
  const label = tierText(step, outcome)
  const recorded = ledgerTest(outcome)
  const warn = label === 'No pre-production test recorded'
  const source = recorded ? 'Ledger' : 'Plan cites'
  const color = warn || ledgerError ? 'var(--yellow)' : 'var(--text-primary)'
  return <p className="text-[13px] font-medium" style={{ color }}>
    {warn ? label : `${source} · ${label}`}
  </p>
}

function StageResult({ step, outcome, ledgerError }) {
  const run = step.runtime
  if (stageConflict(step, outcome)) {
    return <>
      <p role="alert" style={{ color: 'var(--yellow)' }}>
        Plan · {verdictText(run.verdict)}. Ledger · {verdictText(outcome.verdict)}.
        Check both records before relying on this result.</p>
      <Measurements data={{ targets: outcome.plan_measurement?.targets }} />
    </>
  }
  const verdict = [run?.verdict, outcome?.verdict].find(v => v && v !== 'pending')
  const detail = outcome?.plan_measurement
  const recorded = detail?.readback || Object.values(detail?.targets || {})
    .some(t => Number.isFinite(t.change_pct))
  const final = ['skipped', 'failed', 'reverted', 'kept'].includes(run?.state)
  if ((!ledgerError || outcome) && !hasEffect(outcome) && (verdict || final)) {
    const sized = ['no_change', 'improved', 'regressed'].includes(verdict)
    return <>
      <p style={{ color: 'var(--text-primary)' }}>
        {verdict ? `Recorded result · ${verdictText(verdict)}` : 'No result recorded'}
        {sized && !recorded && ' · Size unavailable'}
        {outcome?.measured_reason && !recorded && ` · ${outcome.measured_reason}`}</p>
      <Measurements data={detail} />
    </>
  }
  return <>
    <Measurements data={detail} />
    <p style={{ color: 'var(--text-primary)' }}>
      Measured: {measuredText(outcome, ledgerError)}</p>
    {verdict && <p>Decision: {verdictText(verdict)}</p>}
  </>
}

function Effects({ step, outcome, next, ledgerError, database }) {
  return <div className="grid lg:grid-cols-2 gap-2 text-[13px] leading-5"
    style={{ ...muted, overflowWrap: 'anywhere' }}>
    <div className="min-w-0 space-y-1">
      <p>Expected: {expectedText(step)}</p>
      <Requirements step={step} database={database} />
      <StageResult step={step} outcome={outcome} ledgerError={ledgerError} />
    </div>
    <p className="max-w-[64ch] border-l-2 pl-3 self-start whitespace-pre-line"
      style={{ color: 'var(--text-primary)', borderColor: 'var(--accent)' }}>
      Gate: {gateText(step, next)}</p>
  </div>
}

function StageTitle({ step }) {
  if (step.action_issue !== undefined) {
    return <span className="font-medium">Stage {step.ordinal} · Check SQL</span>
  }
  return <span className="font-medium" style={{ color: 'var(--text-primary)' }}
    title={step.action_type || undefined}>
    Stage {step.ordinal}{step.action_type ? ` · ${actionLabel(step.action_type)}` : ''}</span>
}

export function PlanStageRow({ step, edges, next, outcome, ledgerError = '', onApproveStep,
  busy, database, planID, observation = false, operatorReady = true, required }) {
  const n = step.ordinal
  const operator = step.kind === 'operator'
  const waiting = operator && step.runtime?.state === 'awaiting_operator'
  const status = waiting && !operatorReady ? 'Waiting for operator' : stageStatus(
    stageConflict(step, outcome) ? { state: step.runtime.state } : step.runtime)
  return <li data-testid={`plan-stage-${n}`}
    className="rounded border px-3 py-2 sm:py-3 space-y-1 sm:space-y-2"
    style={{ borderColor: 'var(--border)', background: 'var(--bg-card)' }}>
    <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
      <StageTitle step={step} />
      <span data-testid={`plan-stage-status-${n}`} className="text-[13px] rounded px-2"
        style={{ color: 'var(--text-primary)', background: 'var(--bg-hover)' }}>
        {status}</span>
      <strong className="text-[13px]" style={step.action_risk === 'high'
        ? { color: 'var(--red)' } : undefined}>{stageRisk(step)}</strong>
    </div>
    {required?.length > 0 && <p className="text-[13px]" style={muted}>
      Requires {stagesText(required)} to be kept.</p>}
    {step.runtime?.state_reason && <p className="text-xs" style={muted}>
      {stageReason(step.runtime.state_reason)}</p>}
    {step.action_issue !== undefined && <p className="text-sm" style={{ color: 'var(--red)' }}>
      {typeof step.action_issue === 'string' && step.action_issue.trim()
        ? step.action_issue : 'The declared action cannot be verified. Rebuild the plan.'}</p>}
    <TestEvidence step={step} outcome={outcome} ledgerError={ledgerError} />
    {operator ? <OperatorBody step={step} ready={waiting && operatorReady} /> : step.proposed_sql
      && <Code id={`plan-stage-sql-${n}`} text={step.proposed_sql} />}
    <EvidenceLinks step={step} database={database} planID={planID} />
    <Effects step={step} outcome={outcome} next={next} ledgerError={ledgerError}
      database={database} />
    {!operator && <Rollback step={step} edges={edges} />}
    {onApproveStep && !operator && observation
      && <ObservationNote testId={`plan-stage-observation-${n}`} />}
    {onApproveStep && !operator && <button type="button" disabled={busy} aria-busy={busy}
      onClick={() => onApproveStep(step)} className="px-3 py-1.5 rounded text-sm"
      style={{ border: '1px solid var(--accent)', color: 'var(--accent)' }}>
      Approve stage {n}</button>}
  </li>
}
