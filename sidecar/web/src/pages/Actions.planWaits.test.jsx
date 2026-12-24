import { fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { Actions } from './Actions'

// W-05: the RC8 walkthrough saw "Waiting on you (0)" on Changes while the Inbox
// said "Needs you (1)" for a plan awaiting approval. Waiting on you now reads
// the Inbox's own plan source (GET /api/v1/inbox?kinds=plan_approval), counts
// those plans and links each one. No concurrent access tests: one render per
// snapshot of the queries.

vi.mock('../context/TimeRangeContext', () => ({
  useTimeRange: () => ({ from: null, to: null }),
}))
const live = vi.hoisted(() => ({ calls: [] }))
vi.mock('../hooks/useLiveEvents', () => ({
  useLiveRefetch: (types, refetch) => live.calls.push({ types, refetch }),
}))
vi.mock('../components/Layout', () => ({ usePendingActionsRefetch: () => vi.fn() }))
vi.mock('../components/Toast', () => ({
  useToast: () => ({ success: vi.fn(), error: vi.fn() }),
}))

const state = vi.hoisted(() => ({ inbox: null, requested: [], overrides: {},
  inboxRefetch: null }))
vi.mock('../hooks/useAPI', () => ({
  withTimeRange: path => path,
  useAPI: path => {
    if (path) state.requested.push(path)
    if (path?.startsWith('/api/v1/inbox')) {
      return { ...state.inbox, refetch: state.inboxRefetch }
    }
    const prefix = Object.keys(state.overrides).find(p => path?.startsWith(p))
    if (prefix) return { refetch: vi.fn(), ...state.overrides[prefix] }
    return { data: { actions: [], pending: [], total: 0 }, loading: false, error: null,
      refetch: vi.fn() }
  },
}))

const INBOX = '/api/v1/inbox?kinds=plan_approval&database=orders'
const plan = { kind: 'plan_approval', id: '1', database: 'orders',
  title: 'Reduce mean duration', why: 'the plan waits for approval' }
const step = { ...plan, id: '4/2', title: 'Rebuild', why: 'step 2 is awaiting_operator' }

const NOTHING = 'Nothing needs your approval'

beforeEach(() => {
  state.requested.length = 0
  state.overrides = {}
  state.inboxRefetch = vi.fn()
  live.calls.length = 0
  state.inbox = { data: { items: [plan], total: 1, errors: [] }, loading: false, error: null }
  window.location.hash = ''
})

describe('Changes > Waiting on you counts plans', () => {
  it('counts a plan awaiting approval, opens on it and links the plan', () => {
    render(<Actions database="orders" user={{ role: 'admin' }} />)
    expect(state.requested).toContain(INBOX)
    const tab = screen.getByTestId('actions-tab-pending')
    expect(tab).toHaveTextContent('Waiting on you (1)')
    expect(tab).toHaveAttribute('aria-selected', 'true')
    const list = screen.getByTestId('pending-plans')
    expect(within(list).getByRole('link', { name: 'Reduce mean duration' }))
      .toHaveAttribute('href', '#/changes?tab=plans&plan=1&database=orders')
    expect(list).toHaveTextContent('the plan waits for approval')
  })

  it('links a waiting step to its plan', () => {
    state.inbox.data = { items: [plan, step], total: 2, errors: [] }
    render(<Actions database="orders" user={{ role: 'operator' }} />)
    expect(screen.getByTestId('actions-tab-pending')).toHaveTextContent('Waiting on you (2)')
    expect(screen.getByRole('link', { name: 'Rebuild' }))
      .toHaveAttribute('href', '#/changes?tab=plans&plan=4&database=orders')
  })

  it('says the count is unknown when the plan source fails', () => {
    state.inbox = { data: null, loading: false, error: 'HTTP 503' }
    render(<Actions database="orders" user={{ role: 'admin' }} />)
    expect(screen.getByTestId('actions-tab-pending')).toHaveTextContent('Waiting on you (?)')
  })

  it('reads no plan source for a viewer', () => {
    render(<Actions database="orders" user={{ role: 'viewer' }} />)
    expect(state.requested.some(p => p.startsWith('/api/v1/inbox'))).toBe(false)
  })

  // Reviewer P2: the plan list said a plan waits while the queue's empty state
  // below it said nothing needs approval.
  it('does not say nothing needs approval while a plan waits (table view)', () => {
    render(<Actions database="orders" user={{ role: 'admin' }} />)
    expect(screen.getByTestId('pending-plans')).toBeInTheDocument()
    expect(document.body).not.toHaveTextContent(NOTHING)
    expect(document.body).toHaveTextContent('No queued changes need your approval in this view.')
  })

  it('does not say nothing needs approval while a plan waits (card view)', () => {
    state.overrides['/api/v1/approvals'] = { data: { cards: [], errors: [] },
      loading: false, error: null }
    render(<Actions database="orders" user={{ role: 'admin' }} />)
    expect(screen.getByTestId('approval-cards-empty'))
      .toHaveTextContent('No queued changes need your approval in this view.')
    expect(document.body).not.toHaveTextContent(NOTHING)
  })

  it('does not say nothing needs approval while a managed change waits', () => {
    state.inbox.data = { items: [], total: 0, errors: [] }
    state.overrides['/api/v1/managed-changes'] = { loading: false, error: null,
      data: { databases: [{ database: 'orders', proposals: [{ id: 5, status: 'pending',
        proposal: { parameter: 'work_mem', value: '64MB', blockers: [], notes: [] } }] }] } }
    render(<Actions database="orders" user={{ role: 'admin' }} />)
    expect(screen.getByTestId('actions-tab-pending')).toHaveTextContent('Waiting on you (1)')
    expect(document.body).not.toHaveTextContent(NOTHING)
  })

  it('says nothing needs approval when no plan and no queued change waits', () => {
    state.inbox.data = { items: [], total: 0, errors: [] }
    window.location.hash = '#/changes?tab=pending'
    render(<Actions database="orders" user={{ role: 'admin' }} />)
    expect(screen.queryByTestId('pending-plans')).toBeNull()
    expect(document.body).toHaveTextContent(`${NOTHING} in this view.`)
  })

  // Reviewer P3: a decided plan stayed counted until the next 30 s poll.
  it('refreshes the plan source on live events', () => {
    render(<Actions database="orders" user={{ role: 'admin' }} />)
    expect(live.calls.some(c => c.refetch === state.inboxRefetch
      && c.types.includes('review') && c.types.includes('actions'))).toBe(true)
  })

  it('refreshes the plan source with the rest of the queue', () => {
    state.overrides['/api/v1/actions/pending'] = { data: null, loading: false,
      error: 'HTTP 500' }
    render(<Actions database="orders" user={{ role: 'admin' }} />)
    fireEvent.click(screen.getAllByRole('button', { name: 'Retry' }).at(-1))
    expect(state.inboxRefetch).toHaveBeenCalled()
  })
})
