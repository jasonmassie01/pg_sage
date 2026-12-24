import { useState } from 'react'
import { unconfirmedDecision, usePlanLock } from './usePlanLock'
import { postPlanDecision } from './plans'
import { useConfirm } from '../../hooks/useConfirm'

const busyStates = new Set(['starting', 'queued', 'running', 'executed', 'judging', 'reverting'])

function decisions(plan) {
  const steps = plan.steps || []
  if (plan.status === 'proposed') return ['reject']
  if (steps.some(s => busyStates.has(s.runtime?.state))) return []
  if (plan.status === 'halted') {
    const unknown = steps.some(s => s.runtime?.state_reason?.startsWith('interrupted_unknown'))
    return unknown ? ['cancel'] : ['cancel', 'resume']
  }
  if (['approved', 'running'].includes(plan.status)) return ['cancel']
  return []
}

const labels = { cancel: 'Cancel plan', reject: 'Reject plan', resume: 'Resume plan' }

// Date.toISOString would drop sub-millisecond precision. Forward the exact
// instant in the detail so two halts on the same content stay distinct.
const timestamp = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?(?:Z|[+-]\d\d:\d\d)$/

function revisionOf({ plan, plan_hash: hash }) {
  const at = plan.updated_at
  if (typeof hash !== 'string' || !/^[0-9a-f]{64}$/.test(hash) || hash !== plan.plan_hash) {
    return null
  }
  if (typeof at !== 'string' || !timestamp.test(at) || at.startsWith('0001-') ||
    !Number.isFinite(Date.parse(at))) return null
  return hash + '@' + at
}

export function PlanDecisions({ detail, stale = false, ...props }) {
  const [error, setError] = useState('')
  const actions = decisions(detail.plan)
  const revision = revisionOf(detail)
  return <>
    {!stale && actions.length > 0 && <DecisionForm key={detail.plan.status + revision} {...props}
      revision={revision} actions={actions} detail={detail} setError={setError} />}
    {error && <p role="alert">{error}</p>}
  </>
}

function DecisionForm({ actions, revision, detail, database, refetch, blocked, lock, setError }) {
  const [reason, setReason] = useState('')
  const { busy, acquire, release } = usePlanLock(lock)
  const { askConfirm, dialog } = useConfirm()
  async function choose(action) {
    if (action !== 'cancel') return decide(action)
    const id = detail.plan.id
    const where = database && database !== 'all' ? ` on ${database}` : ''
    const ok = await askConfirm({ title: `Cancel plan #${id}${where}?`,
      action: `Cancel plan #${id}`, database: where ? database : undefined,
      consequence: 'Waiting stages stop and operator instructions are withdrawn. '
        + 'A cancelled plan cannot be resumed. Reconcile any changes already made.' })
    if (ok) await decide(action)
  }
  async function decide(action) {
    if (!revision || !acquire()) return
    setError('')
    const db = database && database !== 'all' ? '?database=' + encodeURIComponent(database) : ''
    const url = '/api/v1/plans/' + encodeURIComponent(detail.plan.id) + '/' + action + db
    const data = action === 'resume'
      ? { plan_hash: detail.plan_hash || detail.plan.plan_hash } : { reason: reason.trim() }
    try {
      const result = await postPlanDecision(url, data, { revision })
      if (!result.ok) setError(result.code === 'content_changed'
        ? 'The plan changed. Review the latest stages before deciding again.' : result.message)
      await refetch()
    } catch (err) {
      setError(unconfirmedDecision(err))
      await refetch()
    } finally {
      release()
    }
  }
  return <section className="space-y-2 text-sm">
    <DecisionNotice actions={actions} />
    {!revision && <p>Plan revision unavailable. Refresh before deciding.</p>}
    <div className="flex gap-2 items-center flex-wrap">
      <label>Decision reason <input className="border rounded p-1" maxLength={200}
        value={reason} onChange={e => setReason(e.target.value)} /></label>
      {actions.map(a => <button key={a} type="button" className="rounded border p-1"
        disabled={!revision || busy || (a === 'reject' && !reason.trim()) ||
          (a === 'resume' && blocked)}
        onClick={() => choose(a)}>
        {labels[a]}</button>)}
    </div>
    {dialog}
  </section>
}

function DecisionNotice({ actions }) {
  return <div style={{ color: 'var(--text-secondary)' }}>
    {actions.includes('reject') && <p>Rejecting closes this change. A reason is required.</p>}
    {actions.includes('cancel') && <p>Cancel stops waiting stages and withdraws operator
      instructions. Reconcile any changes already made before starting new work.</p>}
    {actions.includes('resume') && <p>Resume keeps applied changes and skips failed stages
      and their dependents. Other work can continue.</p>}
  </div>
}
