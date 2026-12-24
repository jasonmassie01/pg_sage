import { useState } from 'react'
import { withSurface } from '../../lib/inbox'
import { apiGet } from '../../lib/api'
import {
  cardURL, detailProblem, queueID, validDatabase, validHash, windowOnly,
} from './cardBinding'

// Bulk approve (ux-07b): the helpers behind the Waiting on you and Inbox
// selections. The server decides each item on its own (its card hash, the
// gate, safe tier only) and answers one result per item; these build the
// request, group same-class safe items and keep the refused selected.

export const BULK_APPROVE_PATH = '/api/v1/approvals/bulk-approve'
export const BULK_MAX = 50

export const isSafeTier = tier => typeof tier === 'string'
  && tier.trim().toLowerCase() === 'safe'

export const bulkKey = (database, id) => `${database}:${id}`

export const SAFE_ONLY = 'Bulk approve is safe tier only; approve this one on its card.'

// classGroups lists, per database and class, the keys of two or more safe
// entries ({key, cls, database, safe}), sorted by database then class.
export function classGroups(entries) {
  const groups = new Map()
  for (const e of entries || []) {
    if (!e.safe || !e.cls) continue
    const id = `${e.database}\u0000${e.cls}`
    if (!groups.has(id)) groups.set(id, { cls: e.cls, database: e.database, keys: [] })
    groups.get(id).keys.push(e.key)
  }
  return [...groups.values()].filter(g => g.keys.length >= 2)
    .sort((a, b) => a.database.localeCompare(b.database) || a.cls.localeCompare(b.cls))
}

// Inbox summaries and older pending rows have no verified readiness. Check the
// exact detail before opening a bulk confirmation. A newer proposal requires
// a fresh review, even if it reuses the same database and local queue ID.
async function readForApproval({ database, id, title, previous }) {
  if (previous && !previous.needsCheck) return { card: previous }
  const skip = (reason, label = title) => ({
    skipped: { key: bulkKey(database, id), title: label, reason },
  })
  try {
    const data = await apiGet(cardURL(database, id))
    const problem = detailProblem({ data }, database, id)
    if (problem) return skip(problem + ' Refresh the request.')
    const { card } = data
    if (previous && (card.card_hash !== previous.card_hash || card.sql !== previous.sql)) {
      return skip('The proposal changed. Refresh it and review the new statement.')
    }
    if (!isSafeTier(card.risk.tier)) {
      return skip(`not safe tier on its card (${card.risk.tier})`, card.title)
    }
    if (!data.eligible && !windowOnly(data)) {
      return skip(typeof data.defer_reason === 'string' && data.defer_reason ||
        'Approval is on hold. Review this request separately.')
    }
    return { card: { ...card, windowOnly: windowOnly(data) } }
  } catch (err) {
    return skip(err.message || 'Could not read approval. Refresh the request.')
  }
}

export async function loadApprovalCards(marked) {
  const reviews = await Promise.all(marked.map(readForApproval))
  return {
    cards: reviews.map(row => row.card).filter(Boolean),
    skipped: reviews.map(row => row.skipped).filter(Boolean),
  }
}

// bulkItems is the request's items: each card's id, database and the hash
// the person was shown.
export function bulkItems(cards) {
  return cards.map(c => {
    const id = queueID(c?.queue_id)
    if (!id) throw new Error('Invalid queue ID. Refresh approvals before deciding.')
    return { id, database: c.database, card_hash: c.card_hash }
  })
}

// keepSelected drops the decided keys (approved, scheduled, failed) from
// selected and keeps the refused ones, which still wait.
export function keepSelected(selected, results) {
  const next = new Set(selected)
  for (const r of results || []) {
    if (r.status !== 'refused' || r.code === 'not_pending') {
      next.delete(bulkKey(r.database, r.id))
    }
  }
  return next
}

// bulkSummary names each non-zero count of a bulk answer.
export function bulkSummary(body) {
  const parts = ['approved', 'scheduled', 'refused', 'failed']
    .filter(k => Number(body?.[k]) > 0).map(k => `${body[k]} ${k}`)
  const ran = Number(body?.approved) > 0 || Number(body?.scheduled) > 0
  if (ran) return parts.join(', ')
  return parts.length ? `Nothing ran: ${parts.join(', ')}` : 'Nothing ran'
}

export async function postBulkApprove(items, surface) {
  if (!Array.isArray(items) || !items.length) throw new Error('Nothing selected to approve.')
  if (items.length > BULK_MAX) {
    throw new Error(`Bulk approve takes at most ${BULK_MAX} items; ${items.length} selected.`)
  }
  const unique = new Set()
  for (const row of items) {
    if (!row || !Number.isSafeInteger(row.id) || row.id < 1 ||
      !validDatabase(row.database) || !validHash(row.card_hash)) {
      throw new Error('Invalid request. Refresh approvals before deciding.')
    }
    const key = bulkKey(row.database, row.id)
    if (unique.has(key)) throw new Error('Duplicate request. Refresh approvals before deciding.')
    unique.add(key)
  }
  const res = await fetch(BULK_APPROVE_PATH, {
    method: 'POST', credentials: 'include',
    headers: withSurface({ 'Content-Type': 'application/json' }, surface),
    body: JSON.stringify({ items }),
  })
  if (res.ok) return res.json()
  let body
  try {
    body = await res.json()
  } catch (err) {
    if (!(err instanceof SyntaxError)) throw err
  }
  const failure = new Error(body?.error || `Bulk approve failed (${res.status})`)
  failure.refused = res.status >= 400 && res.status < 500 && res.status !== 408
  throw failure
}

// Mark only exact versions. A removed selection must not reappear if a row
// returns later with the same local ID, on this database or another.
export function useBulkSelection(versions) {
  const [marks, setMarks] = useState(() => new Map())
  const kept = new Map([...marks].filter(([k, v]) => versions.has(k) && versions.get(k) === v))
  if (kept.size !== marks.size) setMarks(kept)
  const selected = new Set(kept.keys())
  const toggle = key => setMarks(prev => {
    const next = new Map(prev)
    if (next.has(key)) next.delete(key)
    else if (versions.has(key)) next.set(key, versions.get(key))
    return next
  })
  const add = keys => setMarks(prev => {
    const next = new Map(prev)
    for (const k of keys) {
      if (versions.has(k)) next.set(k, versions.get(k))
    }
    return next
  })
  const settle = results => setMarks(prev => {
    const retained = keepSelected(new Set(prev.keys()), results)
    return new Map([...prev].filter(([k]) => retained.has(k)))
  })
  return { selected, toggle, add, settle, signature: JSON.stringify([...kept]) }
}
