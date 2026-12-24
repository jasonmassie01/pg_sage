import { useCallback, useEffect, useRef, useState } from 'react'
import { useAPI } from '../../hooks/useAPI'
import { useToast } from '../../components/Toast'
import { isFocusedQueue } from './actionFocus'
import {
  cardProblem, cardURL, detailProblem, reviewVersion, validDatabase, windowOnly,
} from './cardBinding'
import { EmptyState } from '../../components/EmptyState'
import { emptyApprovalMessage } from './actionFormat'
import { FactBadges } from '../../components/FactBadges'
import { ApprovalCard } from './ApprovalCard'
import { PendingErrors } from './PendingErrors'
import { pendingDenial, pendingProblem } from './pendingDecision'
import { caseHref, relatedCase, rowDatabase } from './workflow'
import { useApprovalKeys } from './useApprovalKeys'
import { BulkApproveBar } from './BulkApproveBar'
import {
  SAFE_ONLY, bulkKey, classGroups, isSafeTier, loadApprovalCards, useBulkSelection,
} from './bulkApprove'

// CardFacts shows the binding facts about a card's targets (roadmap 2.3).
// Approval cards are only loaded for operators and admins (Actions gates
// the /approvals fetch on that role), so proposed facts can be decided
// here; a decision refreshes the cards, since it can change what the
// queued action may do.
function CardFacts({ card, onDecided }) {
  return (
    <FactBadges database={card.database} objects={card.targets} canDecide
      onChanged={onDecided} />
  )
}

// FocusedCard scrolls to and outlines the queued proposal a link named
// (queue=<id>, ux-01b), and the card the approval keys select once they
// have been used (ux-05a); data-selected marks the keys' target. Enter
// focuses it (ux-07b), so Tab then walks the card's own controls.
function FocusedCard({ focused, selected, keyed, wrapperRef, children }) {
  const ref = useRef(null)
  const outlined = focused || (selected && keyed)
  const setRef = el => {
    ref.current = el
    wrapperRef?.(el)
  }
  useEffect(() => {
    if (focused) ref.current?.scrollIntoView?.({ block: 'center' })
  }, [focused])
  useEffect(() => {
    if (selected && keyed) ref.current?.scrollIntoView?.({ block: 'nearest' })
  }, [selected, keyed])
  return <div ref={setRef} tabIndex={-1} className="space-y-1 rounded"
    data-testid={focused ? 'approval-card-focused' : undefined}
    data-selected={selected ? 'true' : undefined} aria-current={selected || undefined}
    style={outlined ? { outline: '2px solid var(--accent)', outlineOffset: '4px' } : undefined}>
    {children}
  </div>
}

const cardKey = card => bulkKey(card.database, card.queue_id)

// refMap keeps one ref per card key.
function useRefMap() {
  const map = useRef(new Map())
  const refFor = key => value => {
    if (value) map.current.set(key, value)
    else map.current.delete(key)
  }
  return { get: key => map.current.get(key), refFor }
}

// useCardKeys wires the approval keys to the cards' decision verbs: x marks
// a safe card for bulk approve, Enter opens the card, and a with cards
// marked opens the bulk confirm instead of the card's own (ux-07b).
function useCardKeys(cards, queueFocus, database, selection, bulkRef) {
  const handles = useRefMap()
  const wrappers = useRefMap()
  const toast = useToast()
  const focusedAt = queueFocus ? cards.findIndex(card => isFocusedQueue(card, queueFocus)) : 0
  const onVerb = useCallback((verb, index) => {
    const card = cards[index]
    const key = cardKey(card)
    if (verb === 'toggle') {
      if (card.bulk) selection.toggle(key)
      else toast.error(`${card.title}: ${SAFE_ONLY}`)
    } else if (verb === 'open') {
      wrappers.get(key)?.focus()
    } else if (verb === 'approve' && selection.selected.size > 0) {
      bulkRef.current?.open()
    } else {
      handles.get(key)?.[verb]?.()
    }
  }, [cards, selection, toast, bulkRef, handles, wrappers])
  const focus = queueFocus && bulkKey(database, queueFocus)
  const keys = useApprovalKeys(cards.length, onVerb, focusedAt, focus)
  return { ...keys, refFor: handles.refFor, wrapperFor: wrappers.refFor }
}

// BulkCheckbox marks a safe card for bulk approve; any other is disabled
// and says why.
function BulkCheckbox({ card, checked, onToggle }) {
  const safe = card.bulk
  const reason = isSafeTier(card.risk?.tier)
    ? 'Approval unavailable' : 'Bulk approve is safe tier only'
  const hint = `bulk-hint-${card.database}-${card.queue_id}`
  return <label className="inline-flex items-center gap-2 text-xs" style={{
    color: 'var(--text-secondary)' }}>
    <input type="checkbox" data-testid={`bulk-select-${card.database}-${card.queue_id}`}
      checked={checked} disabled={!safe} onChange={onToggle}
      aria-label={`Select ${card.title} for bulk approve`} aria-describedby={hint} />
    <span id={hint}>{safe ? 'Select for bulk approve' : reason}</span>
  </label>
}

// useCardsBulk is the cards' bulk selection, groups and bar inputs.
function useCardsBulk(cards, onDecided) {
  const available = cards.filter(c => c.bulk)
  const selection = useBulkSelection(new Map(available.map(c => [cardKey(c), c.version])))
  const groups = classGroups(available.map(c => ({ key: cardKey(c),
    cls: c.action_type, database: c.database, safe: true })))
  const loadCards = () => loadApprovalCards(available
    .filter(c => selection.selected.has(cardKey(c)))
    .map(c => ({ id: c.queue_id, database: c.database, title: c.title, previous: c })))
  const labelFor = r => cards.find(c => cardKey(c) === bulkKey(r.database, r.id))?.title
  const onSettled = body => {
    selection.settle(body?.results)
    onDecided?.()
  }
  return { selection, groups, loadCards, labelFor, onSettled }
}

function bindCard(card, readiness, mode, lock) {
  const problem = cardProblem(card, card.database, card.queue_id)
  const window = windowOnly(readiness)
  const needsCheck = !!readiness && readiness.eligible === undefined
  const permitted = mode !== 'observation' &&
    (!readiness || needsCheck || readiness.eligible === true || window)
  return {
    ...card, readiness, mode, problem, needsCheck, windowOnly: window, lock,
    bulk: !lock?.busy && !problem && permitted && isSafeTier(card.risk?.tier),
    version: reviewVersion(card, readiness, mode),
  }
}

function ScopedCard({ card, onDecided, cases, database, actionsRef }) {
  if (card.problem) return <p role="alert" className="text-sm" style={{ color: 'var(--red)' }}>
    {card.problem} Refresh the requests before deciding.</p>
  const linked = relatedCase(card, cases, database)
  const { readiness } = card
  const eligible = readiness ? readiness.eligible === true : undefined
  return <>
    <p className="text-sm" style={{ color: 'var(--text-secondary)' }}>
      {linked ? <a href={caseHref(linked, database)} className="underline"
        style={{ color: 'var(--accent)' }}>Review issue: {linked.title}</a>
        : <>Issue link unavailable. <a href={caseHref(null, card.database)}
          className="underline" style={{ color: 'var(--accent)' }}>View issues for this database</a>
        </>}
    </p>
    <ApprovalCard card={card} onDecided={onDecided} eligible={eligible}
      access={readiness?.access_guidance}
      blockedReason={readiness?.defer_reason || readiness?.blocked_reason}
      windowOnly={card.windowOnly} mode={card.mode} actionsRef={actionsRef} lock={card.lock}
      facts={<CardFacts card={card} onDecided={onDecided} />} />
  </>
}

// Keep all selection state, keyboard confirmations and receipts local to one scope.
export function PendingCardsView(props) {
  return <PendingScope key={props.database} {...props} />
}

function PendingScope({ cards: source, errors, onShowTable, onDecided, pending = [], decision,
  cases = [], database, modeForDatabase, queueFocus = '', othersWaiting = false }) {
  const bulkRef = useRef(null)
  const cards = source.filter(c => validDatabase(c?.database) &&
    (!database || database === 'all' || c.database === database)).map(card => {
    const row = pending.find(r => rowDatabase(r, database) === card.database
      && String(r.id) === String(card.queue_id))
    const lock = row && decision?.forRow(row)
    return bindCard(card, row, modeForDatabase?.(card.database), lock)
  })
  const bulk = useCardsBulk(cards, onDecided)
  const keys = useCardKeys(cards, queueFocus, database, bulk.selection, bulkRef)
  return (
    <div className="space-y-3" data-testid="approval-cards">
      <div className="flex items-center justify-between gap-2">
        <p className="text-sm" style={{ color: 'var(--text-secondary)' }}>
          Review the evidence, exact SQL, risk and recovery plan. Approve and run requests
          immediate execution after current safety checks. Verify the outcome after execution.
        </p>
        <button data-testid="pending-view-table" onClick={onShowTable} disabled={decision?.busy}
          className="px-2 py-1 rounded text-xs shrink-0"
          style={{ border: '1px solid var(--border)', color: 'var(--text-secondary)' }}>
          Table view
        </button>
      </div>
      <PendingErrors errors={errors} />
      {cards.length !== source.length && <p role="alert" style={{ color: 'var(--red)' }}>
        Could not confirm the selected database. Refresh before deciding.</p>}
      {cards.length > 0 && <BulkApproveBar count={bulk.selection.selected.size}
        groups={bulk.groups} onSelectGroup={bulk.selection.add} loadCards={bulk.loadCards}
        surface="page" onSettled={bulk.onSettled} labelFor={bulk.labelFor}
        controlRef={bulkRef} signature={bulk.selection.signature} />}
      {source.length === 0 && <div data-testid="approval-cards-empty">
        <EmptyState message={emptyApprovalMessage(othersWaiting)} />
      </div>}
      {cards.map((card, i) =>
        <FocusedCard key={card.version} focused={isFocusedQueue(card, queueFocus)}
          selected={i === keys.selected} keyed={keys.used}
          wrapperRef={keys.wrapperFor(cardKey(card))}>
          <BulkCheckbox card={card} checked={bulk.selection.selected.has(cardKey(card))}
            onToggle={() => bulk.selection.toggle(cardKey(card))} />
          <ScopedCard card={card} cases={cases} database={database} onDecided={onDecided}
            actionsRef={keys.refFor(cardKey(card))} />
        </FocusedCard>
      )}
    </div>
  )
}

export function ApprovalCardDetail({ action, onDecided, mode, table }) {
  const db = action?.database_name || action?.database
  const id = action?.id
  const [check, setCheck] = useState(0)
  const url = table?.target.problem ? null : cardURL(db, id)
  const query = useAPI(url && check ? url + '&recheck=' + check : url, 0)
  const { data, loading } = query
  if (loading) return null
  const problem = table ? pendingProblem(query, table.target) : detailProblem(query, db, id)
  if (problem) return <p role="alert" className="text-sm" style={{ color: 'var(--red)' }}>
    {problem} Refresh the request before deciding.</p>
  const denied = table && pendingDenial(table.target, data)
  return (
    <div data-testid="approval-card-detail">
      <ApprovalCard key={reviewVersion(data.card, data, mode)} card={data.card}
        onDecided={onDecided} mode={mode} eligible={denied ? false : data.eligible}
        access={data.access_guidance} onRecheck={() => setCheck(n => n + 1)}
        blockedReason={denied || data.defer_reason || data.blocked_reason}
        windowOnly={!denied && windowOnly(data)} table={table}
        facts={<CardFacts card={data.card} onDecided={onDecided} />} />
    </div>
  )
}
