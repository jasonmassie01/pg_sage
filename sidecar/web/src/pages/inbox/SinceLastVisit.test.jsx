import { render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { SinceLastVisit } from './SinceLastVisit'

// Static navigation only. No shared or concurrent writes.
vi.mock('../../components/Toast', () => ({ useToast: vi.fn() }))

describe('SinceLastVisit links', () => {
  it('preserves local IDs across databases and omits a missing finding', () => {
    const rows = [
      { database: 'sales&ops', action_id: 8, finding_id: 13 },
      { database: 'other', action_id: 8 },
    ]
    render(<SinceLastVisit changes={rows} database="all" query={{}} />)
    const first = within(screen.getByTestId('inbox-change-sales&ops-8'))
    const second = within(screen.getByTestId('inbox-change-other-8'))
    expect(first.getByRole('link', { name: /open action/i })).toHaveAttribute('href',
      '#/actions?action=8&database=sales%26ops')
    expect(first.getByRole('link', { name: /open issue/i })).toHaveAttribute('href',
      '#/cases?finding=13&database=sales%26ops')
    expect(second.getByRole('link')).toHaveAttribute('href', '#/actions?action=8&database=other')
    expect(screen.getByRole('link', { name: /outcome ledger/i }))
      .toHaveAttribute('href', '#/ledger')
  })

  it('retains the scope on the ledger link even when the list is empty', () => {
    render(<SinceLastVisit changes={[]} database="orders" query={{ error: 'offline' }} />)
    expect(screen.getByRole('link')).toHaveAttribute('href', '#/ledger?database=orders')
    expect(screen.getByText(/offline/)).toBeVisible()
  })
})
