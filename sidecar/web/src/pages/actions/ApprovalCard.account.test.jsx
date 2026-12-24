import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { Actions } from '../Actions'

// A delayed approval read belongs to exactly one reviewer, including in a
// same-role account switch with the same database, queue ID and review surface.
const hooks = vi.hoisted(() => ({ read: vi.fn() }))
vi.mock('../../hooks/useAPI', () => ({ withTimeRange: path => path, useAPI: hooks.read }))
vi.mock('../../context/TimeRangeContext', () => ({
  useTimeRange: () => ({ from: null, to: null }),
}))
vi.mock('../../hooks/useLiveEvents', () => ({ useLiveRefetch: vi.fn() }))
vi.mock('../../components/Layout', () => ({ usePendingActionsRefetch: () => vi.fn() }))
vi.mock('../../components/Toast', () => ({
  useToast: () => ({ success: vi.fn(), error: vi.fn() }),
}))

const card = {
  database: 'orders', queue_id: 1, card_hash: 'a'.repeat(64), status: 'pending',
  risk: { tier: 'safe' }, title: 'Refresh stats', action_type: 'analyze_table',
  sql: 'ANALYZE public.orders', expires_at: '2099-01-01T00:00:00Z',
}
const pending = [{
  id: 1, database_name: 'orders', status: 'pending', action_type: card.action_type,
  proposed_sql: card.sql, action_risk: 'safe', proposed_at: '2026-10-03T11:00:00Z',
}]
const page = (id = 1, role = 'operator') =>
  <Actions database="orders" user={{ id, role }} />
const box = () => screen.getByTestId('bulk-select-orders-1')

beforeEach(() => {
  window.location.hash = '#/changes?tab=pending&database=orders'
  hooks.read.mockImplementation(path => {
    const ok = data => ({ data, loading: false, error: null, refetch: vi.fn() })
    if (path?.startsWith('/api/v1/approvals')) return ok({ cards: [card], total: 1 })
    if (path?.includes('/actions/pending')) return ok({ pending, total: 1 })
    return ok({ actions: [], total: 0 })
  })
  vi.stubGlobal('fetch', vi.fn())
})

afterEach(() => {
  vi.unstubAllGlobals()
  window.location.hash = ''
})

it.each([[2, 'operator'], [1, 'admin'], [1, 'viewer']])(
  'cancels an open read when the principal changes to %i, %s',
  async (id, role) => {
    const delayed = Promise.withResolvers()
    fetch.mockReturnValueOnce(delayed.promise)
    const ui = render(page())
    fireEvent.click(box())
    fireEvent.click(screen.getByTestId('bulk-approve-button'))
    expect(screen.getByRole('dialog')).toBeVisible()
    ui.rerender(page(id, role))
    await act(async () => delayed.resolve(new Response(JSON.stringify({ card, eligible: true }))))
    expect(screen.queryByRole('dialog')).toBeNull()
    ui.rerender(page())
    expect(box()).not.toBeChecked()
    expect(screen.getByTestId('bulk-approve-button')).toBeDisabled()
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(fetch.mock.calls[0][0]).toBe('/api/v1/approvals/1?database=orders')
  })
