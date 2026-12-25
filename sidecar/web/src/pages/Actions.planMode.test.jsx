import { render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Actions } from './Actions'
import { proposedPlan } from './actions/planTestData'

// Changes passes the database's trust level to the plan review, so a plan on
// an Observation database says what approving it does there.

vi.mock('../context/TimeRangeContext', () => ({
  useTimeRange: () => ({ from: null, to: null }),
}))
vi.mock('../hooks/useLiveEvents', () => ({ useLiveRefetch: vi.fn() }))
vi.mock('../components/Layout', () => ({ usePendingActionsRefetch: () => vi.fn() }))
vi.mock('../components/Toast', () => ({
  useToast: () => ({ success: vi.fn(), error: vi.fn() }),
}))
vi.mock('../hooks/useAPI', () => ({
  withTimeRange: path => path,
  useAPI: path => ({ data: path === '/api/v1/plans/7?database=orders' ? proposedPlan()
    : { actions: [], pending: [], total: 0 }, loading: false, error: null, refetch: vi.fn() }),
}))

afterEach(() => { window.location.hash = '' })

const fleet = mode => ({ databases: [
  { name: 'orders', status: { trust_level: mode, connected: true } },
] })

describe('Changes > plan in Observation mode', () => {
  it.each([['observation', true], ['advisory', false]])(
    'passes the %s trust level to the plan approval', (mode, shown) => {
      window.location.hash = '#/actions?tab=plans&plan=7&database=orders'
      render(<Actions database="orders" user={{ role: 'admin' }} fleetData={fleet(mode)} />)
      expect(screen.getByTestId('plan-approval')).toBeInTheDocument()
      expect(Boolean(screen.queryByTestId('plan-approval-observation'))).toBe(shown)
    })
})

it.each([
  ['not confirmed', { trust_level: 'advisory' }, false],
  ['disconnected', { connected: false, trust_level: 'advisory' }, false],
  ['failed', { connected: true, trust_level: 'advisory', error: 'timeout' }, false],
  ['policy unknown', { connected: true }, false],
  ['policy invalid', { connected: true, trust_level: 'unsupported' }, false],
  ['emergency stop', { connected: true, trust_level: 'autonomous' }, true],
])('offers evidence without a decision while %s', (_, status, stopped) => {
  const member = { name: 'orders', status, emergency_stopped: stopped }
  window.history.replaceState(null, '', '#/changes?tab=plans&plan=7&database=orders')
  render(<Actions database="orders" user={{ role: 'admin' }} fleetData={{ databases: [member] }}
    inventoryPending={false} />)
  expect(screen.getByTestId('plan-stage-sql-1')).toHaveTextContent('CREATE INDEX')
  expect(screen.getByText(/decisions are paused/i)).toBeVisible()
  expect(screen.queryByRole('button', { name: /approve|reject/i })).toBeNull()
  expect(screen.queryByText(/operators and admins approve/i)).toBeNull()
})

it.each([true, false])('distinguishes a fleet latch (%s) from an unrelated stop', latched => {
  const status = { connected: true, trust_level: 'advisory' }
  const fleetData = {
    summary: { emergency_stopped: true, fleet_stopped: latched },
    databases: [{ name: 'orders', status }, { name: 'other', emergency_stopped: true, status }],
  }
  window.history.replaceState(null, '', '#/changes?tab=plans&plan=7&database=orders')
  render(<Actions database="orders" user={{ role: 'admin' }} fleetData={fleetData}
    inventoryPending={false} />)
  expect(Boolean(screen.queryByText(/decisions are paused/i))).toBe(latched)
  expect(Boolean(screen.queryByRole('button', { name: 'Approve all 3 stages' }))).toBe(!latched)
})
