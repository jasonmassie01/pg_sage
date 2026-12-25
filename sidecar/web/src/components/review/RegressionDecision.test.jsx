import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { ComparisonDetails, RegressionDecision } from './RegressionDecision'

// Static presentation only. API authorization and concurrent claims are tested in Go.
it('omits absent decisions and treats unknown states as unavailable', () => {
  const { container, rerender } = render(<RegressionDecision />)
  expect(container).toBeEmptyDOMElement()
  rerender(<RegressionDecision pilot={{ status: 'unexpected', proposal: { sql: 'invalid' } }} />)
  expect(screen.getByText(/decision unavailable/i)).toBeInTheDocument()
  expect(screen.queryByText('invalid')).toBeNull()
})

it('shows observations as text and never offers a write', () => {
  const pilot = { status: 'observe', advisory_only: true, decision: 'Wait for plan samples',
    evidence_ids: ['query/42'], limitations: ['No load test'], alternatives: ['Compare locks'] }
  const { rerender } = render(<RegressionDecision pilot={pilot} />)
  for (const value of ['Wait for plan samples', 'No load test', 'Compare locks', 'query/42']) {
    expect(screen.getByText(value)).toBeInTheDocument()
  }
  const proposal = { target: 'public.t', sql: '<b>unsafe</b>', rollback_sql: 'inverse',
    verification: 'Check peers', recovery: 'Verify identity' }
  rerender(<RegressionDecision pilot={{ ...pilot, status: 'proposed', proposal }} />)
  for (const value of Object.values(proposal)) {
    expect(screen.getByText(value)).toBeInTheDocument()
  }
  expect(screen.queryByRole('button')).toBeNull()
  expect(screen.getByText('<b>unsafe</b>').querySelector('b')).toBeNull()
})

it('shows the two operands and preserves measured zero without inventing missing data', () => {
  const data = { query_id: '40', prior_calls: 10, calls: 20, prior_exec_ms: 25,
    recent_exec_ms: 0, prior_pairs: 2, recent_pairs: 5 }
  const { rerender } = render(<ComparisonDetails data={data} />)
  expect(screen.getByText(/25 ms over 10 calls/)).toBeInTheDocument()
  expect(screen.getByText(/0 ms over 20 calls/)).toBeInTheDocument()
  expect(screen.getByText(/5 samples/)).toBeInTheDocument()
  rerender(<ComparisonDetails data={{ ...data, recent_exec_ms: undefined }} />)
  expect(screen.queryByText(/0 ms over 20 calls/)).toBeNull()
  rerender(<ComparisonDetails data={{ ...data, calls: 0 }} />)
  expect(screen.queryByText(/ms over/)).toBeNull()
})
