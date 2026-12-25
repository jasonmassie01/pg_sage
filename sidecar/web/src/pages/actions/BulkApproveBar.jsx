import { useImperativeHandle, useLayoutEffect, useRef, useState } from 'react'
import { Dialog } from '../../components/Dialog'
import { bulkReceipt, receiptReason, unconfirmed } from './bulkReceipt'
import { SQLBlock } from '../../components/SQLBlock'
import { useToast } from '../../components/Toast'
import {
  BULK_MAX, bulkItems, bulkKey, postBulkApprove,
} from './bulkApprove'

// BulkApproveBar is the bulk bar of an approval list (ux-07b): "Approve
// selected (n)", the "Select all <class> on <db>" helpers and, after a
// bulk, why each refused or failed item did not run. The confirm lists
// every statement with its database; loadCards returns the cards it will
// send ({cards, skipped}), each with the hash the person sees here.
// controlRef.open() opens it from the list's a key.

const muted = { color: 'var(--text-secondary)' }
const plural = n => `${n} safe change${n === 1 ? '' : 's'}`

function BulkList({ cards, skipped, loading }) {
  if (loading) return <p className="text-sm" style={muted}>Reading the selected cards…</p>
  return <div className="space-y-2">
    <ol className="space-y-2">
      {cards.map(c => <li key={bulkKey(c.database, c.queue_id)} data-testid="bulk-approve-item"
        className="text-sm space-y-1">
        <div><span style={muted}>Database: </span>
          <span className="font-medium">{c.database}</span> · {c.title}</div>
        {c.windowOnly && <p>Approval schedules this change for the next maintenance window.</p>}
        <SQLBlock sql={c.sql} />
      </li>)}
    </ol>
    {skipped.map(s => <p key={s.key} data-testid="bulk-approve-skipped" className="text-sm"
      style={{ color: 'var(--yellow)' }}>Left out: {s.title}: {s.reason}</p>)}
  </div>
}

function BulkResults({ results }) {
  const shown = results.filter(receiptReason)
  if (shown.length === 0) return null
  return <ul data-testid="bulk-results" className="space-y-1 w-full" aria-live="polite">
    {shown.map(r => <li key={bulkKey(r.database, r.id)}
      data-testid={`bulk-result-${r.database}-${r.id}`} className="text-sm"
      style={{ color: 'var(--red)' }}>
      {r.label || `Item ${r.id}`} on {r.database} · {receiptReason(r)}
    </li>)}
  </ul>
}

const closed = { open: false, loading: false, cards: [], skipped: [], busy: false, error: null }

async function submit(cards, surface) {
  const items = bulkItems(cards)
  const body = await postBulkApprove(items, surface)
  return { body, receipt: bulkReceipt(items, body) }
}

function useBulkDialog({ count, loadCards, surface, onSettled, signature, labelFor }) {
  const toast = useToast()
  const [state, setState] = useState(closed)
  const [results, setResults] = useState([])
  const attempt = useRef(0)
  const sending = useRef(false)
  if (state.open && state.signature !== signature) setState(closed)
  useLayoutEffect(() => () => { attempt.current++ }, [signature])
  const patch = next => setState(prev => ({ ...prev, ...next }))
  const close = () => {
    if (sending.current) return
    attempt.current++
    setState(closed)
  }
  const open = async () => {
    if (count < 1 || count > BULK_MAX || sending.current || state.open) return
    const ticket = ++attempt.current
    setState({ ...closed, signature, open: true, loading: true })
    try {
      const { cards, skipped = [] } = await loadCards()
      if (ticket === attempt.current) patch({ loading: false, cards, skipped,
        error: cards.length ? null : 'Nothing selected can be bulk approved.' })
    } catch (err) {
      if (ticket === attempt.current) patch({ loading: false, error: err.message })
    }
  }
  const confirm = async () => {
    if (sending.current || !state.open || state.error || !state.cards.length) return
    const ticket = ++attempt.current
    sending.current = true
    patch({ busy: true })
    try {
      const { body, receipt } = await submit(state.cards, surface)
      if (ticket !== attempt.current) return
      if (!receipt) return patch({ busy: false, error: unconfirmed })
      setResults(body.results.map(row => ({ ...row, label: labelFor?.(row) })))
      setState(closed)
      if (receipt.ok) toast.success(receipt.text)
      else toast.error(receipt.text)
      onSettled(body)
    } catch (err) {
      if (ticket === attempt.current) patch({ busy: false, error: err.refused ? err.message :
        unconfirmed })
    } finally {
      sending.current = false
    }
  }
  return { state, results, open, confirm, close }
}

function ApprovalDialog({ bulk, count }) {
  const { state, close, confirm } = bulk
  const { busy, loading, cards, skipped, error } = state
  const n = loading ? count : cards.length
  const window = cards.some(c => c.windowOnly)
  const label = window ? 'Approve and schedule' : 'Approve and run'
  return <Dialog open={state.open} title={`Approve ${plural(n)}`} busy={busy}
    testId="bulk-approve-dialog" onClose={close}>
    <p className="text-sm">pg_sage rechecks each request. One refusal or failure does
      not stop the others. Verify the results after approval.</p>
    <BulkList cards={cards} skipped={skipped} loading={loading} />
    {error && <p role="alert" data-testid="bulk-approve-dialog-error" className="text-sm"
      style={{ color: 'var(--red)' }}>{error}</p>}
    <div className="flex flex-wrap justify-end gap-2 pt-2">
      <button type="button" data-testid="bulk-approve-dialog-cancel" data-autofocus
        disabled={busy} onClick={close} className="px-3 py-2 rounded text-sm"
        style={{ border: '1px solid var(--border)', color: 'var(--text-primary)' }}>
        {error ? 'Close' : 'Cancel'}
      </button>
      <button type="button" data-testid="bulk-approve-dialog-confirm" onClick={confirm}
        disabled={busy || loading || !n || !!error}
        className="px-3 py-2 rounded text-sm font-medium disabled:opacity-50"
        style={{ background: 'var(--accent-solid)', color: '#fff' }}>
        {busy ? 'Working…' : label}
      </button>
    </div>
  </Dialog>
}

export function BulkApproveBar({ count, groups = [], onSelectGroup, loadCards, surface,
  onSettled, labelFor, controlRef, signature }) {
  const bulk = useBulkDialog({ count, loadCards, surface, onSettled, signature, labelFor })
  useImperativeHandle(controlRef, () => ({ open: bulk.open }))
  return (
    <div data-testid="bulk-approve-bar" className="flex flex-wrap items-center gap-2">
      <button type="button" data-testid="bulk-approve-button" onClick={bulk.open}
        disabled={count === 0 || count > BULK_MAX}
        className="px-3 py-1 rounded text-sm disabled:opacity-50"
        style={{ background: 'var(--green-solid)', color: '#fff' }}>
        Approve selected ({count})</button>
      {count > BULK_MAX && <span className="text-xs" style={{ color: 'var(--red)' }}>
        At most {BULK_MAX} at once.</span>}
      {groups.map(g => <button type="button" key={`${g.database}:${g.cls}`}
        onClick={() => onSelectGroup(g.keys)} className="px-2 py-1 rounded text-xs"
        style={{ border: '1px solid var(--border)', color: 'var(--text-secondary)' }}>
        Select all {g.cls} on {g.database} ({g.keys.length})</button>)}
      <BulkResults results={bulk.results} />
      <ApprovalDialog bulk={bulk} count={count} />
    </div>
  )
}
