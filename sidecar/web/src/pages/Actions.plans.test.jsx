import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Actions } from './Actions'

// ux-03: Plans is the first tab of Actions; a link with tab=plans opens it.
// Proposed changes stays the default tab (the plan names no new default).

vi.mock('../context/TimeRangeContext', () => ({
  useTimeRange: () => ({ from: null, to: null }),
}))
vi.mock('../hooks/useLiveEvents', () => ({ useLiveRefetch: vi.fn() }))
vi.mock('../components/Layout', () => ({ usePendingActionsRefetch: () => vi.fn() }))
vi.mock('../components/Toast', () => ({
  useToast: () => ({ success: vi.fn(), error: vi.fn() }),
}))

const requested = []
vi.mock('../hooks/useAPI', () => ({
  withTimeRange: path => path,
  useAPI: path => {
    requested.push(path)
    const plans = { plans: [{ database: 'orders', id: 7, goal: 'cut blocks per call',
      status: 'proposed', created_at: '2026-11-16T09:30:00Z' }], total: 1, errors: [] }
    return { data: path?.startsWith('/api/v1/plans') ? plans
      : { actions: [], pending: [], total: 0 }, loading: false, error: null,
    refetch: vi.fn() }
  },
}))

afterEach(() => {
  window.location.hash = ''
  requested.length = 0
})

describe('Actions > Plans', () => {
  it('puts Plans first in the tab bar, for viewers too', () => {
    for (const role of ['operator', 'viewer']) {
      const { unmount } = render(<Actions database="all" user={{ role }} />)
      const tabs = screen.getAllByRole('tab').map(t => t.dataset.testid)
      expect(tabs[0], role).toBe('actions-tab-plans')
      expect(screen.getByTestId('actions-tab-recommendations'))
        .toHaveAttribute('aria-selected', 'true')
      unmount()
    }
  })

  it('lists plans on the Plans tab', () => {
    render(<Actions database="all" user={{ role: 'operator' }} />)
    fireEvent.click(screen.getByTestId('actions-tab-plans'))
    expect(screen.getByTestId('plans-list')).toHaveTextContent('cut blocks per call')
    expect(requested).toContain('/api/v1/plans')
  })

  it('opens on the Plans tab from tab=plans', () => {
    window.location.hash = '#/actions?tab=plans'
    render(<Actions database="all" user={{ role: 'viewer' }} />)
    expect(screen.getByTestId('actions-tab-plans')).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByTestId('plans-list')).toBeInTheDocument()
  })

  it('opens a plan from plan=<id> alone, as the plan entry links it', () => {
    window.location.hash = '#/actions?plan=7&database=orders'
    render(<Actions database="all" user={{ role: 'viewer' }} />)
    expect(screen.getByTestId('actions-tab-plans')).toHaveAttribute('aria-selected', 'true')
    expect(requested).toContain('/api/v1/plans/7?database=orders')
  })

  it('ignores a hostile plan id and keeps the default tab', () => {
    window.location.hash = '#/actions?plan=7%3Cimg%3E'
    render(<Actions database="all" user={{ role: 'viewer' }} />)
    expect(screen.getByTestId('actions-tab-recommendations'))
      .toHaveAttribute('aria-selected', 'true')
  })

  it('moves to the Plans tab when a plan link is followed on the page', () => {
    render(<Actions database="all" user={{ role: 'operator' }} />)
    expect(screen.getByTestId('actions-tab-recommendations'))
      .toHaveAttribute('aria-selected', 'true')
    act(() => {
      window.location.hash = '#/actions?plan=7&database=orders'
      window.dispatchEvent(new HashChangeEvent('hashchange'))
    })
    expect(screen.getByTestId('actions-tab-plans')).toHaveAttribute('aria-selected', 'true')
  })
})

describe('Linked plan scope', () => {
  const admin = { user: { id: 4, role: 'admin' }, database: 'orders', inventoryPending: false }
  const fleetData = { databases: [
    { name: 'orders', status: { trust_level: 'advisory', connected: true } },
  ] }
  const href = '#/changes?tab=plans&plan=7&database=orders'

  it('loads only the requested database and plan once inventory is ready', () => {
    window.history.replaceState(null, '', href)
    const view = render(<Actions {...admin} inventoryPending />)
    expect(screen.getByRole('status')).toHaveTextContent(/database list/i)
    expect(requested.filter(Boolean)).toEqual([])
    view.rerender(<Actions {...admin} fleetData={fleetData} />)
    expect(requested.filter(Boolean)).toEqual(['/api/v1/plans/7?database=orders'])
    expect(screen.getByTestId('actions-tab-plans')).toHaveAttribute('aria-selected', 'true')
    expect(screen.queryByTestId('actions-page-description')).toBeNull()
    expect(screen.queryByTestId('actions-safety-details')).toBeNull()
  })

  it.each(['&case=3', '&queue=8', '&tag=test', '&action=8', '&db=other',
    '&tab=executed', '&database=orders', '&plan=7'])(
    'rejects overlapping handoff identities %s', suffix => {
      window.history.replaceState(null, '', href + suffix)
      render(<Actions {...admin} fleetData={fleetData} />)
      expect(screen.getByRole('alert')).toHaveTextContent(/plan link/i)
      expect(requested.filter(Boolean)).toEqual([])
    })

  it.each(['all', 'old', 'orders'])(
    'cannot fall back to %s for a database missing from the inventory', database => {
      window.history.replaceState(null, '', href)
      render(<Actions {...admin} database={database} fleetData={{ databases: [] }} />)
      expect(screen.getByRole('alert')).toHaveTextContent(/database/i)
      expect(requested.filter(Boolean)).toEqual([])
    })

  it('offers a retry without fetching a plan on an inventory error', () => {
    window.history.replaceState(null, '', href)
    const retry = vi.fn()
    render(<Actions {...admin} fleetData={fleetData} inventoryError={new Error('unavailable')}
      onRetryInventory={retry} />)
    expect(screen.getByText(/unavailable/i)).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: /retry/i }))
    expect(retry).toHaveBeenCalledOnce()
    expect(requested.filter(Boolean)).toEqual([])
  })

  it('never substitutes a remembered database for an unscoped plan', () => {
    window.history.replaceState(null, '', '#/changes?tab=plans&plan=7')
    render(<Actions {...admin} fleetData={fleetData} />)
    expect(screen.getByRole('alert')).toHaveTextContent(/plan link/i)
    expect(requested.filter(Boolean)).toEqual([])
  })
})
