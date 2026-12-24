import { useCallback, useMemo, useRef, useState } from 'react'
import { useAPI } from '../../hooks/useAPI'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { useToast } from '../../components/Toast'
import { ApprovalCard } from '../actions/ApprovalCard'
import { cardURL, detailProblem, reviewVersion, windowOnly } from '../actions/cardBinding'
import { BulkApproveBar } from '../actions/BulkApproveBar'
import {
  SAFE_ONLY, bulkKey, classGroups, isSafeTier, loadApprovalCards, useBulkSelection,
} from '../actions/bulkApprove'
import { useApprovalKeys } from '../actions/useApprovalKeys'
import { decideFact } from '../../lib/facts'
import { withSurface } from '../../lib/inbox'
import { adminDecision, itemLabel, readOnly, trustedLink } from '../../lib/inboxTriage'
import { formatTime } from '../../lib/time'
import { Database } from 'lucide-react'
import { isHighRisk, riskLabel } from '../../lib/riskTier'

// NeedsYou is the Inbox's section (a): ux-01a's items, newest risk first as
// the API sorts them. Each is decided in place through its own route with
// X-Sage-Surface: inbox, or opened on its own page (Href). Safe-tier change
// approvals can be marked and approved together, and the approval keys
// (j, k, a, r, s, x, Enter) drive the list (ux-07b).

const SURFACE = 'inbox'
const muted = { color: 'var(--text-secondary)' }
const button = 'px-3 py-2 rounded-md text-sm'
const dbQuery = db => `?database=${encodeURIComponent(db)}`

// InlineApproval loads the item's approval card and decides it in place;
// actionsRef receives the card's key verbs.
function InlineApproval({ item, onDecided, actionsRef }) {
  const query = useAPI(cardURL(item.database, item.id), 0)
  const { data, loading } = query
  if (loading) return <p className="text-sm" style={muted}>Loading the approval card…</p>
  const problem = detailProblem(query, item.database, item.id)
  if (problem) return <p role="alert" className="text-sm" style={{ color: 'var(--red)' }}>
    {problem} Refresh the Inbox before deciding.</p>
  return <ApprovalCard key={reviewVersion(data.card, data)} card={data.card}
    onDecided={onDecided} surface={SURFACE} eligible={data.eligible}
    blockedReason={data.defer_reason || data.blocked_reason}
    windowOnly={windowOnly(data)} actionsRef={actionsRef} />
}

// A G-M1 model gate promotion (review-05a) is "review-gate-<id>" from
// sage.review_gate and is approved on its own route; every other promotion
// is the SRE autonomy ledger's.
const REVIEW_GATE = /^review-gate-([1-9][0-9]*)$/

function promotionURL(item) {
  if (!String(item.id).startsWith('review-gate-')) {
    return `/api/v1/sre/autonomy/proposals/${encodeURIComponent(item.id)}`
      + `/approve${dbQuery(item.database)}`
  }
  const m = REVIEW_GATE.exec(item.id)
  if (!m) throw new Error(`${item.id} is not a valid model gate id`)
  return `/api/v1/databases/${encodeURIComponent(item.database)}/review/gate/${m[1]}/approve`
}

async function approvePromotion(item) {
  const res = await fetch(promotionURL(item), {
    method: 'POST', credentials: 'include',
    headers: withSurface({ 'Content-Type': 'application/json' }, SURFACE),
    body: JSON.stringify({ note: 'approved from the Inbox' }),
  })
  if (!res.ok) {
    let message = `Approve failed (${res.status})`
    try {
      message = (await res.json())?.error || message
    } catch (err) {
      if (!(err instanceof SyntaxError)) throw err
    }
    throw new Error(message)
  }
}

// PromotionApproval asks before granting more autonomy; a HIGH one needs
// the typed phrase, like every destructive confirm.
function PromotionApproval({ item, onDecided }) {
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(null)
  async function approve() {
    setBusy(true)
    setError(null)
    try {
      await approvePromotion(item)
      setOpen(false)
      onDecided()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }
  return <>
    <button type="button" className={button} onClick={() => setOpen(true)}
      style={{ background: 'var(--green-solid)', color: '#fff' }}>Approve</button>
    <ConfirmDialog open={open} title={`Approve: ${item.title}`} action="Approve"
      database={item.database} riskTier={item.risk} busy={busy} error={error}
      consequence="pg_sage may then run this class of change on its own on this database."
      onConfirm={approve} onCancel={() => setOpen(false)} />
  </>
}

// FactDecision confirms or rejects a proposed fact in place.
function FactDecision({ item, onDecided }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(null)
  async function decide(verb) {
    setBusy(true)
    setError(null)
    try {
      await decideFact(item.database, item.id, verb,
        verb === 'reject' ? 'rejected from the Inbox' : '', SURFACE)
      onDecided()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }
  return <>
    <button type="button" className={button} disabled={busy} onClick={() => decide('confirm')}
      style={{ background: 'var(--green-solid)', color: '#fff' }}>Confirm</button>
    <button type="button" className={button} disabled={busy} onClick={() => decide('reject')}
      style={{ border: '1px solid var(--border)', color: 'var(--text-primary)' }}>Reject</button>
    {error && <span role="alert" className="text-sm" style={{ color: 'var(--red)' }}>{error}</span>}
  </>
}

function Decision({ item, onDecided, reviewing, onReview }) {
  if (readOnly(item)) {
    return <p className="text-xs" style={muted}>Read-only follow-up</p>
  }
  if (item.blocked) {
    return <p className="text-xs" style={muted}>
      Decision unavailable. Refresh and check the original request.</p>
  }
  if (item.actionable !== true) {
    return <p className="text-xs" style={muted}>Your role can view this and{' '}
      {adminDecision(item.kind) ? 'an admin' : 'an operator or admin'} decides this.</p>
  }
  if (item.kind === 'change_approval') {
    return <button type="button" className={button} aria-expanded={reviewing}
      onClick={onReview} style={{ border: '1px solid var(--accent)', color: 'var(--accent)' }}>
      {reviewing ? 'Hide review' : 'Review'}</button>
  }
  if (item.kind === 'fact') return <FactDecision item={item} onDecided={onDecided} />
  if (item.kind === 'autonomy_promotion') {
    return <PromotionApproval item={item} onDecided={onDecided} />
  }
  return <p className="text-xs" style={muted}>Decide this on its page.</p>
}

const itemKey = i => JSON.stringify([i.kind, i.database, i.id, i.actionable, i.created_at,
  i.risk, i.class, readOnly(i)])
const isChange = item => item.kind === 'change_approval' && item.actionable === true
  && !readOnly(item)
const bulkable = item => isChange(item) && !!cardURL(item.database, item.id)
  && isSafeTier(item.risk)
const bulkKeyOf = item => bulkKey(item.database, item.id)

// useItemVerbs answers the list's keys for one item: Enter opens its review
// (or its page); a, r and s open the review first, then reach the card.
function useItemVerbs(item, setReviewing) {
  const card = useRef(null)
  const pending = useRef(null)
  const onCard = useCallback(handle => {
    card.current = handle
    if (handle && pending.current) {
      const verb = pending.current
      pending.current = null
      handle[verb]?.()
    }
  }, [])
  const toggleReview = () => {
    pending.current = null
    setReviewing(open => !open)
  }
  const onVerb = verb => {
    const href = trustedLink(item)
    if (verb === 'open' && isChange(item)) toggleReview()
    else if (verb === 'open' && href) window.location.hash = href
    else if (verb === 'open' || !isChange(item)) return
    else if (card.current) card.current[verb]?.()
    else {
      pending.current = verb
      setReviewing(true)
    }
  }
  return { onCard, onVerb, toggleReview }
}

function BulkBox({ item, checked, onToggle }) {
  if (!isChange(item)) return null
  const safe = bulkable(item)
  return <label className="inline-flex items-center gap-2 text-xs" style={muted}>
    <input type="checkbox" data-testid={`bulk-select-${item.database}-${item.id}`}
      checked={checked} disabled={!safe} onChange={onToggle}
      aria-label={`Select ${item.title} for bulk approve`} />
    {safe ? 'Select for bulk approve' : 'Bulk approval requires low risk'}
  </label>
}

function itemStyle(selected, keyed) {
  const style = { borderColor: 'var(--border)', background: 'var(--bg-card)' }
  return selected && keyed
    ? { ...style, outline: '2px solid var(--accent)', outlineOffset: '2px' } : style
}

// The item's decision row is the phone's sticky action bar (ux-12), except
// while its review is open: then the approval card's own bar is the one.
const BAR = 'approval-action-bar '
const ROW = 'flex flex-wrap items-center gap-2'

const PRINCIPAL_ID = /^agp_[a-z2-7]{20}$/

// AskedBy (mcp-01b): the agent that asked for the item, linked to its page
// (where its requests are listed), and the handle the agent waits on.
function AskedBy({ item }) {
  if (!item.agent && !item.handle) return null
  const agentHref = PRINCIPAL_ID.test(item.agent || '')
    ? `#/agents?agent=${encodeURIComponent(item.agent)}` +
      `&database=${encodeURIComponent(item.database)}`
    : null
  return (
    <div className="text-xs" style={muted} data-testid={`inbox-agent-${item.kind}-${item.id}`}>
      Asked by agent {agentHref
        ? <a href={agentHref} className="underline" style={{ color: 'var(--accent)' }}>
          {item.agent}</a>
        : <span>{item.agent || 'unknown'}</span>}
      {item.handle && <> · waits on <code>{item.handle}</code></>}
    </div>
  )
}

function RequestMeta({ item }) {
  const tone = isHighRisk(item.risk) ? 'var(--red)' : item.risk === 'moderate'
    ? 'var(--yellow)' : 'var(--text-secondary)'
  return <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs" style={muted}>
    {item.database && <span className="flex min-w-0 items-center gap-1.5 font-medium"
      style={{ color: 'var(--text-primary)' }}>
      <Database size={14} aria-hidden="true" className="shrink-0" />
      <span className="[overflow-wrap:anywhere]">{item.database}</span>
    </span>}
    <span>{itemLabel(item)}</span>
    <span className="rounded-md border px-2 py-0.5 font-medium"
      style={{ color: tone, borderColor: 'var(--border)' }}>
      Risk: {riskLabel(item.risk)}
    </span>
    {item.created_at && Number.isFinite(Date.parse(item.created_at)) &&
      <time dateTime={item.created_at} className="sm:ml-auto">{formatTime(item.created_at)}</time>}
  </div>
}

function explanation(item) {
  if (item.kind === 'policy_exception' &&
    item.why === 'it widens what pg_sage or an agent may do; ratify or reject it') {
    return 'This widens what pg_sage or an agent may do. An administrator decides.'
  }
  return item.why
}

function InboxItem({ item, onDecided, verbsRef, selected, keyed, checked, onToggle }) {
  const [reviewing, setReviewing] = useState(false)
  const verbs = useItemVerbs(item, setReviewing)
  verbsRef(verbs.onVerb)
  const href = trustedLink(item)
  return (
    <li data-testid={`inbox-item-${item.kind}-${item.id}`}
      className="rounded-lg border p-3 sm:p-4 space-y-2"
      data-selected={selected ? 'true' : undefined} aria-current={selected || undefined}
      style={itemStyle(selected, keyed)}>
      <RequestMeta item={item} />
      <h3 className="text-base font-semibold [overflow-wrap:anywhere]">{item.title}</h3>
      {item.why && <p className="text-sm [overflow-wrap:anywhere]" style={muted}>{explanation(item)}</p>}
      <AskedBy item={item} />
      <div data-testid="inbox-decision-bar" className={`${reviewing ? '' : BAR}${ROW}`}>
        <BulkBox item={item} checked={checked} onToggle={onToggle} />
        <Decision item={item} onDecided={onDecided} reviewing={reviewing}
          onReview={verbs.toggleReview} />
        {href && <a href={href} className="text-sm underline"
          style={{ color: 'var(--accent)' }}>Open</a>}
      </div>
      {reviewing && isChange(item) &&
        <InlineApproval item={item} actionsRef={verbs.onCard} onDecided={() => {
          setReviewing(false)
          onDecided()
        }} />}
    </li>
  )
}

// useInboxBulk is the list's bulk selection and the bar's inputs.
function useInboxBulk(items, onDecided) {
  const changes = useMemo(() => items.filter(bulkable), [items])
  const selection = useBulkSelection(new Map(changes.map(i => [bulkKeyOf(i), itemKey(i)])))
  const groups = useMemo(() => classGroups(changes.map(it => ({ key: bulkKeyOf(it),
    cls: it.class, database: it.database, safe: true }))), [changes])
  return {
    changes, selection, groups,
    loadCards: () => loadApprovalCards(changes
      .filter(it => selection.selected.has(bulkKeyOf(it)))
      .map(({ database, id, title }) => ({ database, id, title }))),
    labelFor: r => changes.find(it => bulkKeyOf(it) === bulkKey(r.database, r.id))?.title,
    onSettled: body => {
      selection.settle(body?.results)
      onDecided()
    },
  }
}

// useInboxKeys wires the approval keys to the items: x marks a safe change
// approval, and a with items marked opens the bulk confirm.
function useInboxKeys(items, bulk, bulkRef) {
  const verbs = useRef(new Map())
  const toast = useToast()
  const onVerb = useCallback((verb, index) => {
    const item = items[index]
    if (verb === 'toggle') {
      if (bulkable(item)) bulk.selection.toggle(bulkKeyOf(item))
      else toast.error(`${item.title}: ${SAFE_ONLY}`)
    } else if (verb === 'approve' && bulk.selection.selected.size > 0) {
      bulkRef.current?.open()
    } else {
      verbs.current.get(itemKey(item))?.(verb)
    }
  }, [items, bulk, bulkRef, toast])
  const keys = useApprovalKeys(items.length, onVerb)
  const verbsRef = key => fn => verbs.current.set(key, fn)
  return { ...keys, verbsRef }
}

export function NeedsYou({ items, onDecided }) {
  const bulkRef = useRef(null)
  const bulk = useInboxBulk(items, onDecided)
  const keys = useInboxKeys(items, bulk, bulkRef)
  return <div className="space-y-2">
    {bulk.changes.length > 0 && <BulkApproveBar count={bulk.selection.selected.size}
      groups={bulk.groups} onSelectGroup={bulk.selection.add} loadCards={bulk.loadCards}
      surface={SURFACE} onSettled={bulk.onSettled} labelFor={bulk.labelFor}
      controlRef={bulkRef} signature={bulk.selection.signature} />}
    <ul className="space-y-3" data-testid="inbox-needs-you">
      {items.map((item, i) => <InboxItem key={itemKey(item)} item={item}
        onDecided={onDecided} verbsRef={keys.verbsRef(itemKey(item))}
        selected={i === keys.selected} keyed={keys.used}
        checked={bulk.selection.selected.has(bulkKeyOf(item))}
        onToggle={() => bulk.selection.toggle(bulkKeyOf(item))} />)}
    </ul>
  </div>
}
