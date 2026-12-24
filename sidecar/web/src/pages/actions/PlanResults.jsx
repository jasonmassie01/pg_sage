import { actionKey } from './planSafety'
import { stageConflict, stagesText } from './plans'

const kept = {
  improved: 'Kept with improvement',
  no_change: 'Kept with no change',
  regressed: 'Kept despite regression',
}

function disposition({ runtime: run, kind }, conflict) {
  if (run?.state === 'skipped') return 'Skipped'
  if (run?.state === 'reverted') return 'Reverted'
  if (run?.state !== 'kept') return 'Final state unclear'
  if (conflict) return 'Kept'
  if (run.verdict === 'regressed') return kept.regressed
  if (kind === 'check') return 'Check kept'
  if (kind === 'operator') return 'Operator step kept'
  return Object.hasOwn(kept, run.verdict) ? kept[run.verdict] : 'Kept without a clear result'
}

function ResumeNote({ step }) {
  const reason = step.runtime?.state_reason?.trim()
  if (!step.runtime?.resumed_at || !reason) return null
  if (reason.length > 160) return <p>See stage {step.ordinal} for the full reason.</p>
  return <p>Stage {step.ordinal} record · {reason}</p>
}

// A resume can leave failed attempts marked skipped. Completion alone says
// nothing about success, remaining effects or whether a retry would be safe.
export function PlanResults({ plan, steps, results }) {
  if (plan.status !== 'completed') return null
  const groups = new Map()
  const resumed = []
  const conflicts = []
  let review = !steps.length
  for (const step of steps) {
    const conflict = stageConflict(step, results.get(actionKey(step)))
    const label = disposition(step, conflict)
    if (conflict) conflicts.push(step.ordinal)
    if (!groups.has(label)) groups.set(label, [])
    groups.get(label).push(step.ordinal)
    if (step.runtime?.resumed_at) resumed.push(step.ordinal)
    if (conflict || step.runtime?.state !== 'kept' || step.runtime?.verdict === 'regressed') {
      review = true
    }
  }
  if (conflicts.length) groups.set('Conflicting results', conflicts)
  if (resumed.length) groups.set('Resumed past', resumed)
  const warning = review || resumed.length > 0
  return <div data-testid="plan-results" role="status" className="border-l-2 pl-3 text-[13px]"
    style={{ borderColor: warning ? 'var(--yellow)' : 'var(--accent)' }}>
    {!steps.length && <p>Final stage results unavailable.</p>}
    {[...groups].map(([label, ordinals]) =>
      <p key={label}><strong>{label}</strong> · {stagesText(ordinals)}</p>)}
    {warning && <p className="mt-1" style={{ color: 'var(--yellow)' }}>
      {groups.has('Skipped') && 'Skipped work can include a failed attempt. '}
      Check the live database and earlier attempts before retrying.</p>}
    {steps.map(step => <ResumeNote key={step.ordinal} step={step} />)}
  </div>
}
