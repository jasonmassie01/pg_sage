import { useState } from 'react'
import { useAPI } from '../../hooks/useAPI'
import { useToast } from '../../components/Toast'
import { formatTime } from '../../lib/time'
import { EvidenceLink } from './EvidenceLink'
import { cardURL, queueID, validDatabase } from '../actions/cardBinding'
import { PendingReview } from '../actions/PendingReview'
import { pendingProblem, pendingTargets } from '../actions/pendingDecision'
import { usePendingActions } from '../actions/usePendingActions'

// Sage SRE actions of an investigation (AI-SRE-SPEC §9): the proposed
// mitigation with its exact target, cited evidence, repair contract and
// policy verdict, then approval, denial and the recovery result. Approval
// and denial use the existing approval API (attribution, single use).
// Viewers see everything and get no controls.

const muted = { color: 'var(--text-secondary)' }
const strong = { color: 'var(--text-primary)' }
const boxStyle = { borderColor: 'var(--border)' }
const buttonStyle = { ...strong, border: '1px solid var(--border)' }

const STATE_LABELS = {
  proposed: 'Proposed',
  executing: 'Executing',
  executed: 'Executed',
  denied: 'Denied',
  expired: 'Expired',
  refused: 'Refused before signalling',
  failed: 'Failed',
  uncertain: 'Outcome uncertain',
}

function canOperate(user) {
  return user?.role === 'admin' || user?.role === 'operator'
}

function proposalsPath(database, investigationId) {
  return `/api/v1/databases/${encodeURIComponent(database)}` +
    `/investigations/${encodeURIComponent(investigationId)}/proposals`
}

function stateLabel(p) {
  if (p.state === 'requested') {
    return p.approval?.status === 'pending' ? 'Awaiting approval' :
      `Approval ${p.approval?.status || 'requested'}`
  }
  return STATE_LABELS[p.state] || p.state
}

async function post(url, body) {
  const res = await fetch(url, {
    method: 'POST', credentials: 'include',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body || {}),
  })
  const data = await res.json().catch(() => ({}))
  if (!res.ok) throw new Error(data.error || `Request failed (${res.status})`)
  return data
}

export function ActionProposals(props) {
  const { database, investigationId, user } = props
  const scope = JSON.stringify([database, investigationId, user?.id, user?.role])
  return <ProposalScope key={scope} {...props} />
}

function ProposalScope({ database, investigationId, user, onCite }) {
  const path = proposalsPath(database, investigationId)
  const { data, refetch, stale, error } = useAPI(path, 15000)
  const items = data?.items || []
  if (stale || error || !Array.isArray(items) || items.some(p => !p ||
    (p.state === 'requested' && (p.database !== database ||
      p.investigation_id !== investigationId || !validDatabase(database))))) {
    return <p role="alert">Could not verify changes for this issue. Refresh before deciding.</p>
  }
  if (items.length === 0) return null
  return (
    <div data-testid="action-proposals" className="space-y-2">
      <div className="font-medium" style={strong}>Proposed change</div>
      {items.map(p => (
        <ProposalCard key={p.id} proposal={p} database={database} path={path}
          operator={canOperate(user)} onDone={refetch} onCite={onCite} />
      ))}
    </div>
  )
}

function ProposalCard({ proposal: p, database, path, operator, onDone, onCite }) {
  if (p.state === 'ineligible') {
    return (
      <div data-testid={`action-proposal-${p.id}`} className="rounded border p-2"
        style={boxStyle}>
        <div style={strong}>Not proposed ({p.reason})</div>
        <div style={muted}>{p.detail}</div>
      </div>
    )
  }
  return (
    <div data-testid={`action-proposal-${p.id}`} className="rounded border p-2 space-y-1"
      style={boxStyle}>
      <div className="flex flex-wrap gap-2">
        <span className="font-medium" style={strong}>{stateLabel(p)}</span>
        <code style={strong}>{p.sql}</code>
      </div>
      <Target target={p.target} evidenceIDs={p.evidence_ids || []} onCite={onCite} />
      <Contract contract={p.contract || {}} />
      <Policy policy={p.policy || {}} />
      {p.reason && <div style={muted}>Reason: {p.reason} {p.detail}</div>}
      <Recovery recovery={p.recovery} />
      {operator && (
        <Controls proposal={p} database={database} path={path} onDone={onDone} />
      )}
    </div>
  )
}

function Target({ target, evidenceIDs, onCite }) {
  if (!target) return null
  return (
    <div style={muted}>
      Target: pid {target.pid}, user {target.user}, database {target.database},
      backend started {formatTime(target.backend_start)}, blocking{' '}
      {target.blocking}; observed {formatTime(target.observed_at)}.
      {' '}Evidence:{' '}
      {evidenceIDs.map(id => (
        <EvidenceLink key={id} id={id} onCite={onCite} className="underline mr-1" />
      ))}
    </div>
  )
}

function Contract({ contract }) {
  return (
    <div style={muted}>
      <div>
        Repair contract: {contract.reversibility}; scope {contract.scope}
      </div>
      <ul className="list-disc pl-4">
        {(contract.preconditions || []).map(c => <li key={`pre-${c}`}>Requires: {c}</li>)}
        {(contract.post_conditions || []).map(c => <li key={`post-${c}`}>Verifies: {c}</li>)}
        {(contract.never_do || []).map(c => <li key={`never-${c}`}>{c}</li>)}
      </ul>
      {contract.residual_risk && <div>Residual risk: {contract.residual_risk}</div>}
    </div>
  )
}

function Policy({ policy }) {
  if (policy.decision === 'execute') {
    return <div style={muted}>Policy: allows this after approval ({policy.risk_tier})</div>
  }
  return (
    <div style={strong}>
      Policy withholds this action: {policy.blocked_reason || policy.decision}
      {policy.detail ? ` (${policy.detail})` : ''}
    </div>
  )
}

function Recovery({ recovery }) {
  if (!recovery?.state) return null
  const samples = (recovery.samples || []).length
  return (
    <div data-testid="action-recovery" style={strong}>
      Recovery: {recovery.state}
      {recovery.attribution ? `, attributed to ${recovery.attribution}` : ''}
      {recovery.verdict ? ` - ${recovery.verdict}` : ''} ({samples} samples)
    </div>
  )
}

function Controls({ proposal: p, database, path, onDone }) {
  const toast = useToast()
  const [busy, setBusy] = useState(false)
  async function run(url, body, done) {
    setBusy(true)
    try {
      await post(url, body)
      toast.success(done)
      if (onDone) onDone()
    } catch (err) {
      toast.error(err.message)
    } finally {
      setBusy(false)
    }
  }
  if (p.state === 'proposed' && p.policy?.decision === 'execute') {
    return (
      <button type="button" data-testid="action-request" disabled={busy}
        className="rounded px-2 py-1" style={buttonStyle}
        onClick={() => run(`${path}/${encodeURIComponent(p.id)}/request`, null,
          'Approval requested')}>
        Request approval
      </button>
    )
  }
  if (p.state !== 'requested' || p.approval?.status !== 'pending') return null
  const row = proposalRow(p)
  if (!row) return <p role="alert">
    Could not verify the backend and the change awaiting approval.
  </p>
  const version = JSON.stringify([p.version, p.target, row])
  return <RequestedDecision key={version} row={row} database={database} onDone={onDone} />
}

// The card names the backend in UTC. Preserve sub-millisecond digits because a
// PID can be reused. The target's observed database can differ from the alias.
function signalTarget(target) {
  const { pid, backend_start: start } = target || {}
  if (!Number.isInteger(pid) || pid < 1 || pid > 2147483647 || typeof start !== 'string') {
    return null
  }
  const stamp = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d{1,9})?(Z|[+-]\d\d:\d\d)$/.exec(start)
  if (!stamp) return null
  const second = Date.parse(stamp[1] + stamp[3])
  if (!Number.isFinite(second)) return null
  const fraction = (stamp[2] || '').replace(/0+$/, '').replace(/\.$/, '')
  const utc = new Date(second).toISOString().split('.')[0] + fraction + 'Z'
  return `backend pid ${pid} started ${utc}`
}

function proposalRow(p) {
  const id = queueID(p.approval.queue_id)
  const signal = signalTarget(p.target)
  if (!signal || !id || id !== queueID(p.queue_id) || !queueID(p.finding_id) ||
      p.class !== 'cancel_backend' || p.sql !== `SELECT pg_cancel_backend(${p.target.pid})`) {
    return null
  }
  return {
    id, database_name: p.database, status: p.approval.status,
    proposed_sql: p.sql, action_type: p.class, action_risk: p.policy?.risk_tier,
    eligible: p.policy?.decision === 'execute', finding_id: p.finding_id,
    signal_target: signal, expires_at: p.approval.expires_at,
  }
}

function RequestedDecision({ row, database, onDone }) {
  const actions = usePendingActions(pendingTargets([row], [], database), onDone)
  const decision = actions.forRow(row)
  const { busy, current, open, target } = decision
  if (target.problem) return <p role="alert">{target.problem} Refresh before deciding.</p>
  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center gap-2">
        <button type="button" data-testid="action-approve"
          disabled={busy || !row.eligible || !!current} onClick={() => open('approve')}
          className="rounded px-2 py-1" style={buttonStyle}>
          Review and approve…
        </button>
        <Denial decision={decision} />
      </div>
      {current && <PendingReview decision={decision} />}
    </div>
  )
}

function Denial({ decision }) {
  const [reason, setReason] = useState('')
  const { busy, target } = decision
  const ready = !!reason.trim() && !busy
  const query = useAPI(ready ? cardURL(target.db, target.row.id) : null, 0)
  const problem = ready && !query.loading && pendingProblem(query, target)
  const deny = () => {
    decision.send(query.data.card, 'reject', reason)
    setReason('')
  }
  return <>
    <input data-testid="action-deny-reason" aria-label="Reason for denying" disabled={busy}
      className="max-w-full rounded border px-1" style={boxStyle} value={reason}
      placeholder="Reason for denying" onChange={e => setReason(e.target.value)} />
    <button type="button" data-testid="action-deny" disabled={!ready || query.loading || !!problem}
      className="rounded px-2 py-1" style={buttonStyle} onClick={deny}>
      Deny
    </button>
    {ready && query.loading && <p role="status">Checking the current request…</p>}
    {problem && <p role="alert">{problem} Refresh before denying.</p>}
  </>
}
