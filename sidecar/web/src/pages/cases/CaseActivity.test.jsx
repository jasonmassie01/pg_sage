import { fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { CaseActivity } from './CaseActivity'

// No concurrent access tests. This read-only view has no shared or asynchronous state.
const issue = { id: 'finding:foo:orders', database_name: 'prod & west', source_type: 'finding' }
const change = {
  id: 'log:7', type: 'create_index', lifecycle_state: 'executed', status: 'success',
  verification_status: 'applied', proposed_at: '2026-12-12T12:00:00Z',
}
const proposal = {
  id: 'queue:7', type: 'analyze', lifecycle_state: 'blocked', status: 'pending',
  proposed_at: '2026-12-13T13:00:00Z', blocked_reason: 'Review the evidence', attempt_count: 2,
}
const card = (actions, extra = {}, focused = true, canReview = false) =>
  <CaseActivity caseRow={{ ...issue, actions, ...extra }} focused={focused} canReview={canReview} />

function link(name) {
  const href = screen.getByRole('link', { name }).getAttribute('href')
  expect(href.split('?')[0]).toBe('#/changes')
  const params = new URLSearchParams(href.split('?')[1])
  expect(params.get('database')).toBe(issue.database_name)
  return params
}

describe('issue handoff', () => {
  it('keeps the last execution distinct from a newer proposal in the list', () => {
    render(card([proposal, change], {}, false))
    expect(screen.getByText('Latest change')).toBeVisible()
    expect(screen.getByText('Add an index')).toBeVisible()
    expect(screen.getByText('Applied, unverified')).toBeVisible()
    expect(screen.queryByRole('list')).toBeNull()
    expect(screen.queryByText('Verified')).toBeNull()
  })

  it('shows the queue state without claiming execution when only a proposal exists', () => {
    render(card([proposal], {}, false))
    expect(screen.getByText('Latest request')).toBeVisible()
    expect(screen.getByText('Blocked')).toBeVisible()
    expect(screen.queryByText('Latest change')).toBeNull()
  })

  it('sorts by event time and scopes log, proposal and issue links without mutation', () => {
    const actions = Object.freeze([change, proposal])
    render(card(actions, {}, true, true))
    const rows = screen.getAllByRole('listitem')
    expect(rows).toHaveLength(2)
    expect(rows[0]).toHaveTextContent('Request')
    expect(rows[0]).toHaveTextContent('2 attempts')
    expect(rows[0]).toHaveTextContent('Review the evidence')
    expect(rows[1]).toHaveTextContent('Applied, unverified')
    expect(rows[1].querySelector('time')).toHaveAttribute('datetime', change.proposed_at)
    expect(link('Open change 7').get('action')).toBe('7')
    const queue = link('Review request 7')
    expect(queue.get('queue')).toBe('7')
    expect(queue.get('tab')).toBe('pending')
    expect(queue.has('action')).toBe(false)
    const history = link('Issue history')
    expect(history.get('case')).toBe(issue.id)
    expect(history.get('tab')).toBe('executed')
  })

  it('does not link a viewer to approval controls or label expired requests as pending', () => {
    const view = render(card([proposal]))
    expect(screen.queryByText('Review request 7')).toBeNull()
    view.rerender(card([{ ...proposal, status: 'expired', lifecycle_state: 'expired' }],
      {}, true, true))
    expect(screen.getByText('Expired')).toBeVisible()
    expect(screen.queryByText('Review request 7')).toBeNull()
  })

  it.each([
    ['success', 'verified', 'Verified'],
    ['success', 'failed', 'Verification failed'],
    ['success', 'inconclusive', 'Inconclusive'],
    ['success', 'reverted', 'Reverted'],
    ['success', 'pending', 'Verification pending'],
    ['failed', 'failed', 'Change failed'],
    ['rollback_failed', 'failed', 'Rollback failed'],
    ['rolled_back', 'reverted', 'Rolled back'],
    ['pending', 'pending', 'Pending'],
    ['unknown', 'unknown', 'Outcome unknown'],
  ])('words %s with verification %s as %s', (status, verification, expected) => {
    render(card([{ ...change, status, verification_status: verification }]))
    expect(screen.getByText(expected)).toBeVisible()
  })

  it('keeps failures visible through partial reads, empty states and recovery', () => {
    const view = render(card([], { actions_unavailable: true }))
    expect(screen.getByRole('status')).toHaveTextContent(/could not be read/)
    expect(screen.queryByText(/No linked changes/)).toBeNull()
    view.rerender(card([change], { actions_unavailable: true }, false))
    expect(screen.getByRole('status')).toBeVisible()
    expect(screen.getByText('Applied, unverified')).toBeVisible()
    view.rerender(card(null))
    expect(screen.queryByRole('status')).toBeNull()
    expect(screen.getByText(/No linked changes/)).toBeVisible()
    view.rerender(card([], { source_type: 'incident' }))
    expect(screen.queryByText(/No linked changes/)).toBeNull()
  })

  it('keeps undated records last and avoids links with missing or invalid identities', () => {
    render(card([null, { ...change, id: 'log:7&database=x', proposed_at: '0001-01-01T00:00:00Z' },
      { ...change, id: 'log:0', proposed_at: 'bad' }, change], { database_name: '' }))
    const rows = screen.getAllByRole('listitem')
    expect(within(rows[0]).queryByText('Time unknown')).toBeNull()
    expect(screen.getAllByText('Time unknown')).toHaveLength(2)
    expect(screen.queryByRole('link')).toBeNull()
  })

  it('never creates an action link from unknown record kinds or invalid IDs', () => {
    render(card(['log:0', 'other:7', 'log:1&database=b', 'queue:-7', 'log:9223372036854775808']
      .map(id => ({ ...change, id }))))
    expect(screen.queryByRole('link', { name: /Open change/ })).toBeNull()
  })

  it('reveals older events and verification guidance by keyboard and touch', async () => {
    const user = userEvent.setup()
    render(card([1, 2, 3, 4].map(n => ({ ...change, id: 'log:' + n }))))
    expect(screen.getAllByRole('listitem')).toHaveLength(3)
    const older = screen.getByText(/Show 1 older record/)
    older.focus()
    await user.keyboard('{Enter}')
    expect(screen.getAllByRole('listitem')).toHaveLength(4)
    fireEvent.click(screen.getByText('What does verified mean?'))
    expect(screen.getByText(/follow-up check passed/)).toBeVisible()
  })
})

describe('activity edge cases', () => {
  it.each([
    ['failed', 'Failed'], ['rejected', 'Rejected'], ['pending', 'Awaiting review'],
  ])('describes proposal state %s without claiming execution', (status, expected) => {
    render(card([{ ...proposal, attempt_count: 1, lifecycle_state: 'ready', status }]))
    expect(screen.getByText('1 attempt')).toBeVisible()
    expect(screen.getByText(expected)).toBeVisible()
  })

  it('does not promote an unknown record into a verified change', () => {
    render(card([{ type: '__proto__', verification_status: 'verified' }]))
    expect(screen.getByText('Unknown action')).toBeVisible()
    expect(screen.getByText('Status unknown')).toBeVisible()
    expect(screen.queryByText('Verified')).toBeNull()
  })

  it('keeps a prior change in sight even behind three newer proposals', () => {
    render(card([change, ...[1, 2, 3].map(n => ({ ...proposal, id: 'queue:' + n }))]))
    expect(screen.getByTestId('case-latest')).toHaveTextContent('Applied, unverified')
    fireEvent.click(screen.getByText('Show 1 older record'))
    expect(screen.getByRole('link', { name: 'Open change 7' })).toBeVisible()
    expect(screen.queryByTestId('case-latest')).toBeNull()
  })
})
