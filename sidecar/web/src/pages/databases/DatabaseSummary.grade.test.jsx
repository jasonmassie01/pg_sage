import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { DatabaseSummary } from './DatabaseSummary'
import { gradePayload } from '../../test/reviewFixtures'

// review-01b: the database page header shows the latest grade chip, which
// links to the Review page. No concurrent access tests: one mocked render.

const api = vi.hoisted(() => ({ useAPI: vi.fn() }))
vi.mock('../../hooks/useAPI', () => ({ useAPI: (...args) => api.useAPI(...args) }))

describe('DatabaseSummary grade chip', () => {
  beforeEach(() => {
    api.useAPI.mockReset()
    api.useAPI.mockImplementation(url => ({ loading: false, error: null, refetch: vi.fn(),
      data: String(url).includes('/review/grade') ? gradePayload()
        : { databases: [], lookalikes: [] } }))
  })

  it('shows the latest grade in the header, linking to /review?db=', () => {
    render(<DatabaseSummary database="orders" />)
    const header = screen.getByRole('heading', { name: /Database: orders/ })
    const chip = screen.getByTestId('grade-chip')
    expect(header.parentElement).toContainElement(chip)
    expect(chip).toHaveTextContent('Grade: B')
    expect(chip).toHaveAttribute('href', '#/review?db=orders')
  })
})

it.each([{}, { error: 'offline' }, { loading: true }])(
  'keeps both scoped links when a grade is missing or unavailable %#', query => {
    api.useAPI.mockImplementation(url => String(url).includes('/review/grade')
      ? { data: { latest: null }, ...query }
      : { data: { databases: [], lookalikes: [] } })
    const view = render(<DatabaseSummary database="Orders.A-2" />)
    expect(screen.getByRole('link', { name: /open review for Orders.A-2/i }))
      .toHaveAttribute('href', '#/review?db=Orders.A-2')
    expect(screen.getByRole('link', { name: /open ledger for Orders.A-2/i }))
      .toHaveAttribute('href', '#/ledger?database=Orders.A-2')
    view.rerender(<DatabaseSummary database="billing" />)
    expect(screen.queryByRole('link', { name: /Orders.A-2/i })).toBeNull()
    expect(screen.getByRole('link', { name: /open ledger for billing/i }))
      .toHaveAttribute('href', '#/ledger?database=billing')
    expect(api.useAPI.mock.calls.some(([path]) => String(path).includes('outcomes'))).toBe(false)
  })

it.each(['all', '.', '..', 'bad?database=orders', 'a'.repeat(64)])(
  'never offers a ledger URL the outcomes endpoint would reject or widen for %s', db => {
    api.useAPI.mockReturnValue({ data: { latest: null, databases: [], lookalikes: [] } })
    render(<DatabaseSummary database={db} />)
    expect(screen.queryByRole('link', { name: /open ledger/i })).toBeNull()
    expect(screen.queryByRole('link', { name: /open review/i })).toBeNull()
  })
