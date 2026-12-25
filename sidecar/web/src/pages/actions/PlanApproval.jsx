import { useId, useState } from 'react'
import { actionLabel } from './workflow'
import { unconfirmedDecision, usePlanLock } from './usePlanLock'
import { approvalWindowError } from './usePlanExpiry'
import { postPlanDecision, priorStepNumbers, sortedSteps, stagesText, upToChoices } from './plans'

// PlanApproval sends the displayed plan hash and the narrowest grant
// representing the person's choice. Refresh conflicts and ambiguous outcomes
// before permitting another decision. Keep the response visible after refresh.

export const VOIDED = 'This plan changed after approval; approval voided'
const muted = { color: 'var(--text-secondary)' }
const button = { border: '1px solid var(--accent)', color: 'var(--accent)' }

function approveURL(detail, database) {
  const db = detail.database || database
  const query = db && db !== 'all' ? `?database=${encodeURIComponent(db)}` : ''
  return `/api/v1/plans/${encodeURIComponent(detail.plan.id)}/approve${query}`
}

function useDecision(detail, database, onDecided, onChanged, lock, prior) {
  const { busy, acquire, release } = usePlanLock(lock)
  const [error, setError] = useState('')
  const send = async body => {
    const expired = approvalWindowError(detail.plan)
    if (expired) {
      setError(expired)
      onChanged()
      return
    }
    if (!acquire()) return
    setError('')
    try {
      const res = await postPlanDecision(approveURL(detail, database),
        { plan_hash: detail.plan_hash || detail.plan.plan_hash, ...body }, { reviewed: prior })
      if (res.ok) {
        await onDecided()
      } else if (res.code === 'content_changed') {
        setError(VOIDED)
        await onChanged()
      } else if (res.status === 409 || res.code === 'invalid_action_ordinals') {
        const grants = ['approvals_changed', 'invalid_action_ordinals'].includes(res.code)
        const note = grants ? ' Review the updated approvals before deciding again.' : ''
        setError(`Approval refused · ${res.message}${note}`)
        await onChanged()
      } else {
        setError(res.message)
      }
    } catch (err) {
      setError(unconfirmedDecision(err))
      await onChanged()
    } finally {
      release()
    }
  }
  return { busy, error, send }
}

function NeverAutomatic({ coverage, prior }) {
  const never = (coverage || []).filter(c => c.needs_own_approval && !prior.includes(c.ordinal))
  if (never.length === 0) return null
  return <ul className="text-xs list-disc pl-4" style={muted}>
    {never.map(c => <li key={c.ordinal}>Stage {c.ordinal} always needs its own approval
      {c.reason ? `: ${c.reason}` : ''}</li>)}
  </ul>
}

function UpTo({ choices, busy, send, note }) {
  const [upTo, setUpTo] = useState(choices[choices.length - 1])
  const chosen = choices.includes(upTo) ? upTo : choices[choices.length - 1]
  return <span className="inline-flex flex-wrap items-center gap-2">
    <label htmlFor="plan-up-to" className="text-xs" style={muted}>Approve up to stage</label>
    <select id="plan-up-to" value={chosen} disabled={busy}
      onChange={e => setUpTo(Number(e.target.value))} className="rounded text-sm px-1 py-1"
      style={{ border: '1px solid var(--border)', background: 'var(--bg-card)' }}>
      {choices.map(n => <option key={n} value={n}>{n}</option>)}
    </select>
    <button type="button" disabled={busy} aria-busy={busy} style={button}
      className="px-3 py-1.5 rounded text-sm"
      aria-describedby={note} onClick={() => send({ mode: 'up_to', up_to: chosen })}>
      Approve up to stage {chosen}</button>
  </span>
}

// ObservationNote: the executor refuses database changes in Observation mode,
// so an approval is recorded but no stage of it can change the database.
// Plan approval and a single stage's approval both show it.
export function ObservationNote({ testId = 'plan-approval-observation' }) {
  return <p data-testid={testId} className="text-xs"
    style={{ color: 'var(--yellow)' }}>
    Approving records your decision only. This database is in Observation mode, so a stage
    that starts in this mode fails without changing the database.</p>
}

// Keep the eligible set fixed even if model authority or a setting context
// changes after review. Use the ordinary prefix where it expresses the grant.
function approvalScope(steps, rules, prior) {
  const own = new Set(rules.filter(c => c.needs_own_approval).map(c => c.ordinal))
  const operator = steps.filter(s => s.kind === 'operator').map(s => s.ordinal)
  const actions = steps.filter(s => s.kind === 'action' && !own.has(s.ordinal))
  const eligible = actions.map(s => s.ordinal)
  if (eligible.length === steps.length) {
    return { label: steps.length === 1 ? 'Approve the stage' : `Approve all ${steps.length} stages`,
      body: { mode: 'all' } }
  }
  const manual = operator.length ? ` An operator must handle ${stagesText(operator)}.` : ''
  if (!eligible.length) {
    return { label: 'Approve plan only', body: { mode: 'step' },
      detail: (prior.length ? 'This decision adds no new action approvals.'
        : 'Plan approval does not authorize any database action.') + manual }
  }
  const last = eligible.at(-1)
  let body = { mode: 'all' }
  if ([...own].some(n => n < last)) body = { mode: 'step', action_ordinals: eligible }
  else if (last < steps.length) body = { mode: 'up_to', up_to: last }
  return { label: 'Approve eligible stages', body, actions,
    detail: `Plan approval covers ${stagesText(eligible)}.` + manual }
}

function GrantSummary({ grant, id }) {
  if (!grant.detail) return null
  return <div id={id} className="space-y-1">
    <p className="font-medium">{grant.detail}</p>
    {grant.actions && <ul className="space-y-2 text-[13px]">
      {grant.actions.map(s => <li key={s.ordinal}>
        Stage {s.ordinal} · {actionLabel(s.action_type)}
        <code className="block whitespace-pre-wrap">{s.proposed_sql}</code>
        {s.rollback_sql ? <details>
          <summary className="cursor-pointer">View recorded rollback SQL</summary>
          <code className="block whitespace-pre-wrap">{s.rollback_sql}</code>
        </details> : <span style={muted}>No rollback SQL recorded.</span>}
      </li>)}
    </ul>}
  </div>
}

function DecisionNotes({ observation, prior, note }) {
  return <>
    {observation && <ObservationNote />}
    {prior.length > 0 && <p id={note} role="note" style={{ color: 'var(--yellow)' }}>
      {stagesText(prior)} {prior.length === 1 ? 'is' : 'are'} already separately approved.
      This work can proceed after plan approval if checks allow, even with step by step.
    </p>}
    {!observation && !prior.length && <p style={muted}>
      Approved work can start after plan approval when checks allow.</p>}
  </>
}

export function PlanApproval({ detail, database, canReview = false, observation = false,
  onDecided, onChanged, lock, blocked = false }) {
  const prior = priorStepNumbers(detail)
  const { busy, error, send } = useDecision(detail, database, onDecided, onChanged, lock, prior)
  const description = useId()
  const note = prior?.length ? description + '-prior' : undefined
  // A refresh often removes the approval controls precisely because a concurrent
  // decision won. Keep its refusal available while this plan is still open.
  const notice = canReview && error
    ? <p role="alert" className="text-sm" style={{ color: 'var(--red)' }}>{error}</p> : null
  if (blocked || detail?.plan?.status !== 'proposed') return notice
  const steps = sortedSteps(detail.plan)
  const box = children => <div data-testid="plan-approval" className="rounded border p-3
    space-y-2 text-sm" style={{ borderColor: 'var(--border)', overflowWrap: 'anywhere' }}>
    {children}</div>
  if (steps.length === 0) return box(<p style={muted}>This plan has no steps</p>)
  if (!canReview) {
    return box(<p style={muted}>Operators and admins approve plans; you can review it.</p>)
  }
  if (!prior) return box(<p role="alert">Approval history is unreadable. Refresh the plan.</p>)
  const grant = approvalScope(steps, detail.coverage || [], prior)
  const help = [grant.detail ? description : null, note].filter(Boolean).join(' ')
  const choices = upToChoices(steps, detail.coverage).filter(n => n !== grant.body.up_to)
  return box(<>
    <p className="font-semibold"><bdi>{detail.database}</bdi> · Plan #{detail.plan.id}</p>
    <DecisionNotes observation={observation} prior={prior} note={note} />
    <GrantSummary id={description} grant={grant} />
    <NeverAutomatic coverage={detail.coverage} prior={prior} />
    <p style={muted}>Step by step requires a separate approval for each database action.
      Checks can proceed. Operator tasks still need a person.</p>
    <div data-testid="plan-approval-actions"
      className="approval-action-bar flex flex-wrap items-center gap-2">
      <button type="button" disabled={busy} aria-busy={busy} style={button}
        className="px-3 py-1.5 rounded text-sm font-medium"
        aria-describedby={help || undefined}
        onClick={() => send(grant.body)}>{grant.label}</button>
      {choices.length > 0 && <UpTo key={detail.plan_hash} choices={choices}
        busy={busy} send={send} note={note} />}
      {(grant.body.mode !== 'step' || grant.actions) &&
        <button type="button" disabled={busy} aria-busy={busy} style={button}
          className="px-3 py-1.5 rounded text-sm" aria-describedby={note}
          onClick={() => send({ mode: 'step' })}>Approve step by step</button>}
    </div>
    {notice}
  </>)
}
