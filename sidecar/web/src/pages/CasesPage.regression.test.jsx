import { render, screen, within } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { CasesPage } from './CasesPage'

let cases
vi.mock('../hooks/useAPI', () => ({
  useAPI: url => ({ data: url.startsWith('/api/v1/cases') ? { cases } : { items: [] },
    loading: false, error: null, refetch: vi.fn() }),
}))
vi.mock('../components/Toast', () => ({
  useToast: () => ({ success: vi.fn(), error: vi.fn() }),
}))

function issue(db, category = 'query_regression', extra = {}) {
  const key = 'finding:' + db + ':' + category + ':query:queryid:101'
  return { id: key, identity_key: key, database_name: db, title: category + ' in ' + db,
    source_type: 'finding', severity: 'warning', state: 'open',
    evidence: [{ type: 'finding', query_id: '101' }], ...extra }
}

beforeEach(() => {
  window.history.replaceState(null, '', '#/issues')
})

it('points to the database review without borrowing a matching query’s plan', () => {
  cases = [
    issue('pay&roll'),
    issue('orders', 'missing_index', { plans: [{ id: 42, goal: 'Index orders' }] }),
  ]
  render(<CasesPage database="all" user={{ role: 'viewer' }} />)
  const heading = screen.getByRole('heading', { name: 'query_regression in pay&roll' })
  const card = within(heading.closest('article'))
  expect(card.getByText(/No proposed change is attached to this issue/)).toBeVisible()
  expect(card.getByRole('link', { name: 'Review pay&roll for related plans' }))
    .toHaveAttribute('href', '#/review?db=pay%26roll')
  expect(card.queryByTestId('case-plans')).toBeNull()
  expect(card.queryByText('Review proposed changes')).toBeNull()
  expect(screen.getByTestId('case-plans')).toHaveTextContent('Index orders')
})

it.each([
  ['fleet scope', issue('all')],
  ['empty name', issue('')],
  ['another category', issue('orders', 'missing_index')],
  ['wrong database', issue('orders', 'query_regression', { database_name: 'other' })],
  ['direct plan', issue('orders', 'query_regression', { plans: [{ id: 9 }] })],
  ['own proposal', issue('orders', 'query_regression', {
    action_candidates: [{ action_type: 'create_index_concurrently' }],
  })],
])('avoids a speculative review link for %s', (_, row) => {
  cases = [row]
  render(<CasesPage database="all" user={{ role: 'viewer' }} />)
  expect(screen.getByRole('article')).toBeVisible()
  expect(screen.queryByRole('link', { name: /for related plans/ })).toBeNull()
  if (row.action_candidates) {
    expect(screen.getByText(/Proposed change: create_index_concurrently/)).toBeInTheDocument()
    expect(screen.queryByText(/No proposed change/)).toBeNull()
  }
  if (row.plans) {
    expect(screen.getByTestId('case-plans')).toHaveTextContent('plan 9')
    expect(screen.queryByText(/No proposed change/)).toBeNull()
  }
})
