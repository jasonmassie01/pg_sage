import { useState } from 'react'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { SQLBlock } from '../../components/SQLBlock'
import { useAPI } from '../../hooks/useAPI'
import { cardURL, reviewVersion, windowOnly } from './cardBinding'
import { pendingDenial, pendingProblem } from './pendingDecision'
import { blockerText } from './workflow'

const BUTTON = 'px-2 py-1 rounded text-xs'

function ReviewNotice({ problem, cancel }) {
  return <div className="space-y-1 text-sm">
    {problem
      ? <p role="alert" style={{ color: 'var(--red)' }}>
        {problem} Refresh before deciding.
      </p>
      : <p role="status">Checking the current request…</p>}
    <button type="button" className={BUTTON} onClick={cancel}>Cancel</button>
  </div>
}

function Rejection({ card, decision }) {
  const [reason, setReason] = useState('')
  return <div className="space-y-2">
    <p className="text-xs">{card.database} · request #{card.queue_id} · {card.title}</p>
    <input value={reason} aria-label="Reason for rejection" autoFocus
      onChange={e => setReason(e.target.value)} placeholder="Reason for rejection"
      className="w-full rounded px-2 py-1 text-sm"
      style={{ background: 'var(--bg-primary)', border: '1px solid var(--border)' }} />
    <button type="button" className={BUTTON} disabled={!reason.trim() || decision.busy}
      style={{ background: 'var(--red-solid)', color: '#fff' }}
      onClick={() => decision.send(card, 'reject', reason)}>Confirm Reject</button>
  </div>
}

function Consequences({ card }) {
  return <div className="space-y-2 text-sm">
    {card.targets?.length > 0 && <p>Target {card.targets.join(', ')}</p>}
    {card.why_approval?.map(item => <p key={item.code}>{item.text}</p>)}
    <p className="font-medium">Recovery</p>
    {card.rollback?.sql ? <SQLBlock sql={card.rollback.sql} />
      : <p>{card.rollback?.note || 'No rollback procedure is recorded.'}</p>}
    {card.risk.post_checks?.length > 0 && <p>{card.risk.post_checks.join('. ')}</p>}
  </div>
}

function ConfirmReview({ data, decision }) {
  const { card } = data
  const version = reviewVersion(card, data, decision.target.mode)
  const [initial] = useState(version)
  if (version !== initial) {
    return <ReviewNotice problem="This request changed." cancel={decision.cancel} />
  }
  if (decision.current.verb === 'reject') return <Rejection card={card} decision={decision} />
  const later = windowOnly(data)
  return <ConfirmDialog open title={`Review request #${card.queue_id} · ${card.title}`}
    action={later ? 'Approve for the next window' : 'Approve and run'}
    database={card.database} sql={card.sql} riskTier={card.risk.tier}
    consequence={later ? 'Schedule this SQL for the next window. Policy is checked again then.'
      : 'Request immediate execution after current safety checks. Verify the outcome afterward.'}
    details={<Consequences card={card} />} testId="pending-review"
    onCancel={decision.cancel} onConfirm={() => decision.send(card, 'approve')} />
}

// Mount only after the operator opens a decision. The table can still be read
// if the card list is unavailable. No decision is sent without a matching card.
export function PendingReview({ decision }) {
  const { target, current, cancel } = decision
  const query = useAPI(cardURL(target.db, target.row.id), 0)
  if (query.loading) return <ReviewNotice cancel={cancel} />
  const problem = pendingProblem(query, target, current.expectedHash)
  if (problem) return <ReviewNotice cancel={cancel} problem={problem} />
  const blocked = current.verb === 'approve' && pendingDenial(target, query.data)
  if (blocked) return <ReviewNotice cancel={cancel} problem={blockerText(blocked) || blocked} />
  return <ConfirmReview data={query.data} decision={decision} />
}
