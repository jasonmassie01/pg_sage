import { useImperativeHandle, useLayoutEffect, useRef, useState } from 'react'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { WhyNotButton } from '../../components/WhyNotPanel'
import { objectOf } from '../../components/whyNot'
import { useToast } from '../../components/Toast'
import { isHighRisk } from '../../lib/riskTier'
import { announceProgress } from './progressNotice'
import { sendPendingDecision } from './pendingDecision'
import { AllowAlwaysButton } from './AllowAlways'
import { DecisionChoices } from './RememberDecision'
import { blockerText } from './workflow'

// ApprovalActions is an approval card's decision row: Approve, Reject
// (with a reason) and Snooze (split out of ApprovalCard.jsx by ux-05a).
// The approval list's keys reach it through actionsRef: approve asks in a
// confirm that names the card first, reject opens the reason field and
// snooze the hour choice. One decision is in flight at a time.

const SNOOZE_HOURS = [1, 4, 24, 72]
const FIELD = { background: 'var(--bg-primary)', border: '1px solid var(--border)',
  color: 'var(--text-primary)' }
const OUTLINE = { border: '1px solid var(--border)', color: 'var(--text-primary)' }
const BUTTON = 'px-3 py-1 rounded text-sm'

// Reserve the row across the table and card views. Standalone cards in the
// Inbox also ignore a second request before the busy state has rendered.
function useDecision(card, surface, onDone, lock) {
  const toast = useToast()
  const [busy, setBusy] = useState(false)
  const inFlight = useRef(false)
  const mounted = useRef(false)
  useLayoutEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])
  async function send(verb, options) {
    if (inFlight.current || !mounted.current) return
    inFlight.current = true
    setBusy(true)
    try {
      const msg = await sendPendingDecision(card, verb, options, surface)
      if (lock ? !lock.live() : !mounted.current) return
      announceProgress(msg.progress)
      if (msg.ok) toast.success(msg.text)
      else toast.error(msg.text)
      onDone()
    } finally {
      inFlight.current = false
      if (mounted.current) setBusy(false)
    }
  }
  const run = (...args) => lock ? lock.guard(() => send(...args)) : send(...args)
  return { busy: busy || !!lock?.busy || !!lock?.current, run, toast }
}

// approvalGate says whether Approve can be pressed and, if not, why.
// policy-04: an approval only the maintenance window withholds is
// scheduled for the next opening.
function approvalGate({ eligible, windowOnly, executionMode, blockedReason }) {
  const observation = executionMode === 'observation'
  const schedules = eligible === false && windowOnly && !observation
  const blocked = observation
    ? 'Database changes are disabled in Observation mode.'
    : schedules ? 'Outside the maintenance window: approving schedules it for the next '
      + 'opening, and the policy is checked again then.'
      : blockerText(blockedReason) || (eligible === false
        ? 'This action cannot run yet; eligibility reason unavailable.' : '')
  return { schedules, blocked, canApprove: !observation && (eligible !== false || schedules) }
}

// GateNote is the blocker line, which opens the Why not panel for the
// card's finding (ux-08b), or the note on what Approve does.
function GateNote({ blocked, eligible, card }) {
  if (blocked) {
    const findingId = card.finding?.id || undefined
    return <div>
      <p data-testid="approval-blocker" className="text-sm"
        style={{ color: 'var(--yellow)' }}>{blocked}</p>
      <WhyNotButton database={card.database} findingId={findingId}
        object={findingId ? undefined : objectOf(card.targets)} />
    </div>
  }
  return <p className="text-xs" style={{ color: 'var(--text-secondary)' }}>
    Approve and run requests immediate execution of this SQL after current safety checks.
    {eligible == null
      && ' Current eligibility is not available in this summary; the server will recheck it.'}
  </p>
}

function DecisionButtons({ busy, canApprove, schedules, onApprove, mode, setMode, extra }) {
  return <div className="flex flex-wrap gap-2">
    <button data-testid="approval-approve" disabled={busy || !canApprove} onClick={onApprove}
      className={BUTTON}
      style={{ background: 'var(--green-solid)', color: '#fff', opacity: busy ? 0.5 : 1 }}>
      {schedules ? 'Approve for the next window' : 'Approve and run'}
    </button>
    {extra}
    <button type="button" className={BUTTON} disabled={busy} style={OUTLINE}
      aria-expanded={mode === 'answer'} onClick={() => setMode(mode === 'answer' ? null : 'answer')}>
      Not now
    </button>
    <button data-testid="approval-reject" disabled={busy}
      onClick={() => setMode(mode === 'reject' ? null : 'reject')} className={BUTTON}
      style={{ background: 'var(--red-solid)', color: '#fff', opacity: busy ? 0.5 : 1 }}>
      Reject
    </button>
    <button data-testid="approval-snooze" disabled={busy}
      onClick={() => setMode(mode === 'snooze' ? null : 'snooze')} className={BUTTON}
      style={OUTLINE}>
      Snooze
    </button>
  </div>
}

function RejectPanel({ busy, inputRef, onReject }) {
  const [reason, setReason] = useState('')
  const empty = !reason.trim()
  return <div className="flex flex-wrap gap-2 items-start">
    <textarea aria-label="Reason for rejection" maxLength={500}
      data-testid="approval-reject-reason" ref={inputRef} autoFocus value={reason}
      onChange={e => setReason(e.target.value)} rows={2}
      placeholder="Why not? (kept with the action; pg_sage will not run it unasked)"
      className="flex-1 min-w-[16rem] p-2 rounded text-sm" style={FIELD} />
    <button data-testid="approval-reject-confirm" disabled={busy || empty}
      onClick={() => onReject(reason.trim())} className={BUTTON}
      style={{ background: 'var(--red-solid)', color: '#fff',
        opacity: busy || empty ? 0.5 : 1 }}>
      Reject with reason
    </button>
  </div>
}

function SnoozePanel({ busy, inputRef, onSnooze }) {
  const [hours, setHours] = useState(4)
  const [reason, setReason] = useState('')
  return <div className="flex flex-wrap gap-2 items-center">
    <select aria-label="Hours to wait"
      data-testid="approval-snooze-hours" ref={inputRef} autoFocus value={hours}
      onChange={e => setHours(Number(e.target.value))} className="p-1 rounded text-sm"
      style={FIELD}>
      {SNOOZE_HOURS.map(h => <option key={h} value={h}>{h}h</option>)}
    </select>
    <input aria-label="Reason to wait" data-testid="approval-snooze-reason" value={reason}
      onChange={e => setReason(e.target.value)} placeholder="Reason (optional)"
      className="flex-1 min-w-[12rem] p-1 rounded text-sm" style={FIELD} />
    <button data-testid="approval-snooze-confirm" disabled={busy}
      onClick={() => onSnooze(hours, reason.trim())} className={BUTTON} style={OUTLINE}>
      Snooze {hours}h
    </button>
  </div>
}

// KeyConfirm is the confirm the approve key opens: it names the card, its
// database, risk and SQL, and stays open (busy) until the request returns.
function KeyConfirm({ open, card, schedules, busy, onConfirm, onCancel }) {
  return <ConfirmDialog open={open} title={`Approve: ${card.title}`}
    action={schedules ? 'Approve for the next window' : 'Approve and run'}
    database={card.database} riskTier={card.risk?.tier} sql={card.sql} busy={busy}
    consequence={schedules ? 'pg_sage schedules this change for the next maintenance window.'
      : 'pg_sage runs this SQL now, after its current safety checks.'}
    testId="approval-key-confirm" onConfirm={onConfirm} onCancel={onCancel} />
}

// useKeyVerbs exposes the approval list's verbs on actionsRef.
function useKeyVerbs(actionsRef, { card, gate, busy, mode, setMode, setConfirming, reasonRef,
  snoozeRef, toast }) {
  const open = (next, ref) => {
    if (busy) return
    if (mode === next) ref.current?.focus()
    else setMode(next)
  }
  useImperativeHandle(actionsRef, () => ({
    approve: () => {
      if (busy || !gate.canApprove) {
        toast.error(`${card.title} cannot be approved now: `
          + (busy ? 'a decision for it is already being sent.'
            : gate.blocked || 'it is not eligible to run.'))
        return
      }
      setConfirming(true)
    },
    reject: () => open('reject', reasonRef),
    snooze: () => open('snooze', snoozeRef),
  }))
}

export function ApprovalActions({ card, onDecided, eligible, blockedReason,
  mode: executionMode, windowOnly, surface, actionsRef, table, lock }) {
  const [mode, setMode] = useState(null)
  const [confirming, setConfirming] = useState(false)
  const reasonRef = useRef(null)
  const snoozeRef = useRef(null)
  const { busy, run, toast } = useDecision(card, surface, () => {
    setMode(null)
    setConfirming(false)
    onDecided?.()
  }, table || lock)
  const gate = approvalGate({ eligible, windowOnly, executionMode, blockedReason })
  useKeyVerbs(actionsRef, { card, gate, busy, mode, setMode, setConfirming, reasonRef,
    snoozeRef, toast })
  const approve = () => {
    if (table) return table.open('approve', card.card_hash)
    if (isHighRisk(card.risk?.tier)) return setConfirming(true)
    return run('approve')
  }
  const reject = reason => {
    if (!table) return run('reject', { reason })
    setMode(null)
    return table.send(card, 'reject', reason)
  }
  return (
    <div data-testid="approval-actions" className="approval-action-bar space-y-2">
      <GateNote blocked={gate.blocked} eligible={eligible} card={card} />
      <DecisionButtons busy={busy} canApprove={gate.canApprove} schedules={gate.schedules}
        onApprove={approve} mode={mode} setMode={setMode}
        extra={<AllowAlwaysButton card={card} busy={busy} canApprove={gate.canApprove}
          onConfirm={() => run('approve-and-allow', { family: card.trust.family,
            class: card.trust.class })} />} />
      {mode === 'answer' && <DecisionChoices card={card} busy={busy}
        onSave={options => run('reject', options)} />}
      {mode === 'reject' && <RejectPanel busy={busy} inputRef={reasonRef} onReject={reject} />}
      {mode === 'snooze' && <SnoozePanel busy={busy} inputRef={snoozeRef}
        onSnooze={(hours, reason) => run('snooze', { hours, reason })} />}
      <KeyConfirm open={confirming} card={card} schedules={gate.schedules} busy={busy}
        onConfirm={() => run('approve')} onCancel={() => setConfirming(false)} />
    </div>
  )
}
