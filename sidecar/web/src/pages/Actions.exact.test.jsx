import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { Actions } from './Actions'

const { api } = vi.hoisted(() => ({ api: vi.fn() }))
vi.mock('../hooks/useAPI', () => ({ withTimeRange: p => p, useAPI: api }))
vi.mock('../context/TimeRangeContext', () => ({ useTimeRange: () => null }))
vi.mock('../hooks/useLiveEvents', () => ({ useLiveRefetch: vi.fn() }))
vi.mock('../components/Layout', () => ({ usePendingActionsRefetch: () => vi.fn() }))
vi.mock('../components/Toast', () => ({ useToast: vi.fn() }))

const row = { id: '8', record_kind: 'executed', outcome: 'success',
  action_type: 'analyze', executed_at: '2026-01-01T00:00:00Z' }
const detailURL = '/api/v1/actions/8?database=orders'
let detail
const go = hash => window.history.replaceState(null, '', '#/changes?' + hash)
const show = (database = 'orders') =>
  render(<Actions database={database} user={{ role: 'viewer' }} />)
const table = () => screen.queryByTestId('executed-actions-table')
const notice = () => screen.getByTestId('actions-action-focus')

beforeEach(() => {
  go('action=8&database=orders')
  detail = { data: row }
  api.mockReset().mockImplementation(url => {
    const other = { ...row, action_type: 'vacuum', database_name: 'another' }
    const data = { actions: [other], total: 1, next_cursor: 'next' }
    return { refetch: vi.fn(), ...(url === detailURL ? detail : { data }) }
  })
})

describe('exact change navigation', () => {
  it('reads beyond the first page without substituting another database or time window', () => {
    show()
    expect(api).toHaveBeenCalledWith(detailURL)
    expect(table()).toHaveTextContent('Updated statistics')
    expect(table()).not.toHaveTextContent('Vacuum')
    expect(notice()).not.toHaveTextContent('Ask Sage')
    expect(screen.queryByTestId('actions-load-more')).toBeNull()
    expect(screen.getByTestId('actions-ledger-link'))
      .toHaveAttribute('href', '#/ledger?database=orders')
  })

  it.each([{ id: 9 }, { database_name: 'wrong' }, { record_kind: 'queued' }])(
    'rejects a mismatched response %j', changes => {
      detail = { data: { ...row, ...changes } }
      show()
      expect(table()).toBeNull()
      expect(notice()).not.toHaveTextContent('Showing change')
    })

  it.each([[403, /permission/i], [404, /not found/i], [503, /could not/i]])(
    'distinguishes status %i', (errorStatus, message) => {
      detail = { errorStatus, error: 'server response', data: null }
      show()
      expect(table()).toBeNull()
      expect(notice()).toHaveTextContent(message)
    })

  it('shows loading before the detail response and selects the current tab on arrival', () => {
    detail = { loading: true, data: null }
    const view = show()
    expect(notice()).toHaveTextContent(/loading/i)
    detail = { data: { ...row, outcome: 'pending' } }
    view.rerender(<Actions database="orders" user={{ role: 'viewer' }} />)
    expect(screen.getByTestId('actions-tab-progress')).toHaveAttribute('aria-selected', 'true')
    expect(table()).toHaveTextContent('Monitoring')
  })

  it.each(['all', 'another'])('does not reinterpret a restricted link in %s', db => {
    show(db)
    expect(table()).toBeNull()
    expect(api).not.toHaveBeenCalledWith(detailURL)
  })

  it.each(['0', '-1', '1%2F2', '9223372036854775808'])('rejects invalid ID %s', id => {
    go('action=' + id + '&database=orders')
    show()
    expect(api.mock.calls.some(([url]) => url?.startsWith('/api/v1/actions/'))).toBe(false)
  })

  it('rejects a queue ID without a database when viewing the fleet', () => {
    go('queue=8&tab=pending')
    render(<Actions database="all" user={{ role: 'operator' }} />)
    expect(screen.getByRole('status')).toHaveTextContent(/select a database/i)
    expect(screen.queryByTestId('actions-tab-pending')).toBeNull()
  })

  it('requests a linked issue explicitly, beyond the default case list', () => {
    go('case=finding%3Aorders%3Aa%26b&database=orders')
    show()
    expect(api).toHaveBeenCalledWith('/api/v1/cases?database=orders&case=finding%3Aorders%3Aa%26b')
  })
})
