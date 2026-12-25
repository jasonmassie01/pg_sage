import { render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { formatTime } from '../../lib/time'
import { SinceLastVisit } from './SinceLastVisit'

// These are read-only renders. Delayed responses, human confirmation and
// changes to the live database selection are covered in InboxUndo.test.jsx.
vi.mock('../../components/Toast', () => ({ useToast: () => ({ success: vi.fn() }) }))

const id = '9007199254740993'
const executed = '2026-12-19T08:30:00Z'
const decision = '2026-12-21T05:00:00Z'
const recovered = '2026-12-21T06:20:00Z'
const reason = 'No reversal has been confirmed.'
const row = {
  database: 'orders', action_id: id, action_id_text: id, action_type: 'create_index',
  finding_id: '9223372036854775807', finding_id_text: '9223372036854775807',
  executed_at: executed, activity_kind: 'verdict', activity_at: decision, decided_at: decision,
  what: 'Index created', verdict: 'regressed', outstanding: true, reason,
  rollback_state: 'available', rollback_candidate: true,
  measured: { metric: 'p95_latency_ms', change_pct: 22.4 },
}
const component = props => <SinceLastVisit database="all" changes={[]} query={{}}
  label="Since Friday" canUndo {...props} />
const entry = (db = 'orders', action = id) => screen.getByTestId(`inbox-change-${db}-${action}`)
const entries = () => screen.getAllByTestId(/^inbox-change-/)

describe('activity and unresolved harm', () => {
  it('does not treat malformed history as a healthy empty response', () => {
    render(component({ changes: {}, outstanding: 'invalid' }))
    expect(screen.getByRole('alert')).toHaveTextContent(/refresh/i)
    expect(screen.queryByText(/no changes/i)).toBeNull()
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull()
  })

  it('puts existing harm first, deduplicates overlap and never hides it on revisit', () => {
    const second = { ...row, database: 'other', outstanding: false, verdict: 'improved' }
    const next = { ...row, action_id: '9007199254740992', action_id_text: '9007199254740992' }
    const view = render(component({ changes: [second, next, row, row], outstanding: [row, row] }))
    expect(entries()).toHaveLength(3)
    expect(entries()[0]).toBe(entry())
    expect(entry('other')).toHaveTextContent('Improved')
    expect(entry('orders', next.action_id)).toHaveTextContent('Regressed')
    const changes = within(entry())
    expect(changes.getByRole('link', { name: /Open action/ })).toHaveAttribute('href',
      `#/actions?action=${id}&database=orders`)
    expect(changes.getByRole('link', { name: /Open issue/ })).toHaveAttribute('href',
      '#/cases?finding=9223372036854775807&database=orders')
    expect(entry()).toHaveTextContent(reason)
    expect(entry()).toHaveTextContent('+22.4%')
    expect(entry()).toHaveTextContent('p95_latency_ms')
    expect(entry()).toHaveTextContent(formatTime(executed))
    expect(entry()).toHaveTextContent(formatTime(decision))
    expect(entry()).toHaveTextContent(`Outcome recorded ${formatTime(decision)}`)
    expect(entry()).not.toHaveTextContent(/verdict/i)
    view.rerender(component({ changes: [], outstanding: [row] }))
    expect(entries()).toHaveLength(1)
    expect(entry()).toHaveTextContent(reason)
    expect(screen.getByRole('heading', { name: /recovery/i })).toBeVisible()
    expect(screen.queryByText(/no changes/i)).toBeNull()
  })

  it('handles confirmed reversal followed by a later verdict and a real zero', () => {
    const late = '2026-12-21T07:41:00Z'
    const settled = { ...row, recovered_at: recovered, decided_at: late, activity_at: late,
      rollback_state: 'rolled_back', reason: 'The change was reversed.', outstanding: false,
      measured: { metric: 'cost', change_pct: 0 } }
    render(component({ changes: [settled], outstanding: [] }))
    expect(entry()).toHaveTextContent('Rolled back')
    expect(entry()).toHaveTextContent(formatTime(executed))
    expect(entry()).toHaveTextContent(formatTime(late))
    expect(entry()).toHaveTextContent(formatTime(recovered))
    expect(entry()).toHaveTextContent('0%')
    expect(entry()).toHaveTextContent('cost')
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull()
  })

  it.each([
    ['rolling_back', 'An operator must inspect the interrupted attempt.'],
    ['rollback_withheld', 'Check the recovery proposal.'],
    ['rollback_skipped', 'Inspect the object.'],
    ['rollback_failed', 'The attempted reversal failed.'],
  ])('shows %s without inventing a recovery receipt', (rollback_state, explanation) => {
    const current = { ...row, rollback_state, activity_kind: 'recovery',
      reason: explanation, measured: null, measured_reason: 'No matching measurement.',
      activity_at: recovered }
    render(component({ outstanding: [current] }))
    expect(entry()).toHaveTextContent(explanation)
    expect(entry()).toHaveTextContent('No matching measurement.')
    expect(entry()).toHaveTextContent(formatTime(recovered))
    expect(entry()).not.toHaveTextContent(/rolled back|recovered at|rollback_|0%/)
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull()
  })

  it('keeps an incomplete read honest with and without retained work', () => {
    const gaps = { partial: true, failed: [], cut: false, reason: 'Coverage is incomplete.' }
    const view = render(component({ gaps }))
    expect(screen.getByTestId('inbox-ledger-partial')).toHaveTextContent(gaps.reason)
    expect(screen.queryByText(/no changes/i)).toBeNull()
    view.rerender(component({ gaps, outstanding: [row], query: { error: 'refresh failed' } }))
    expect(screen.getByText(/refresh failed/)).toBeVisible()
    expect(entry()).toHaveTextContent(reason)
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull()
    view.rerender(component({ query: { loading: true } }))
    expect(screen.queryByText(/no changes/i)).toBeNull()
    view.rerender(component({}))
    expect(screen.getByText(/no changes/i)).toBeVisible()
  })

  it('retains the existing page warning with the window count, not outstanding total', () => {
    const old = { ...row, database: 'different' }
    const gaps = { partial: true, cut: true, failed: ['warehouse (timeout)'] }
    render(component({ changes: [row], outstanding: [row, old], gaps }))
    const message = screen.getByTestId('inbox-ledger-partial')
    expect(message).toHaveTextContent('warehouse (timeout)')
    expect(message).toHaveTextContent('Showing the newest 1 change')
    expect(entries()).toHaveLength(2)
  })

  it('withholds action on inconsistent duplicates instead of trusting the first one', () => {
    const conflicting = { ...row, rollback_candidate: false, rollback_state: 'rolling_back' }
    render(component({ outstanding: [row], changes: [conflicting] }))
    expect(entries()).toHaveLength(1)
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull()
    expect(screen.getByRole('alert')).toHaveTextContent(/refresh|reload/i)
  })

  it('never offers a link into a different database or an invalid identity', () => {
    const bad = { ...row, action_id: '7', what: 'Mismatched action' }
    const outsider = { ...row, database: 'reporting', what: 'PRIVATE' }
    render(component({ database: 'orders', changes: [bad, outsider, null], outstanding: null }))
    expect(screen.queryByText(/PRIVATE/)).toBeNull()
    expect(screen.queryByRole('link', { name: /Open action/ })).toBeNull()
    expect(screen.queryByRole('link', { name: /Open issue/ })).toBeNull()
    expect(screen.getByRole('alert')).toHaveTextContent(/refresh|reload/i)
    expect(screen.queryByText(/no changes/i)).toBeNull()
  })

  it('does not invent percentages from malformed or absent evidence', () => {
    const invalid = { ...row, measured: { metric: 'cost', change_pct: null },
      measured_reason: 'No comparable sample.' }
    render(component({ changes: [invalid] }))
    expect(entry()).not.toHaveTextContent(/0%|null%|NaN%/)
    expect(entry()).toHaveTextContent('No comparable sample.')
  })
})
