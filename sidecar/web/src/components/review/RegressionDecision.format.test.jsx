import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { ComparisonDetails } from './RegressionDecision'
import { DeepReview } from './DeepReview'
import { formatMeasure } from '../../lib/review'

// The comparison operands are float8 sums from sage.query_rollup_hourly and the
// signal values are float64 maps. Show them rounded, with the mean per call
// the summary promises, and the plan measurement as labelled rows. No
// concurrent access tests: pure renders.

const data = { query_id: '40', prior_calls: 1210, calls: 1300,
  prior_exec_ms: 48211.83700000001, recent_exec_ms: 91234.0500000001,
  prior_pairs: 2, recent_pairs: 5 }

describe('review number formatting', () => {
  it('formats measures to one decimal with grouping and keeps exact zero', () => {
    expect(formatMeasure(48211.83700000001)).toBe('48,211.8')
    expect(formatMeasure(0)).toBe('0')
    expect(formatMeasure(-12.36)).toBe('-12.4')
    expect(formatMeasure('n/a')).toBe('n/a')
    expect(formatMeasure(NaN)).toBe('NaN')
  })

  it('shows the mean per call and rounded totals for both hours', () => {
    const { container } = render(<ComparisonDetails data={data} />)
    expect(screen.getByText(/^Prior hour/)).toHaveTextContent(
      'Prior hour · 39.8 ms per call · 48,211.8 ms over 1,210 calls · 2 samples')
    expect(screen.getByText(/^Recent hour/)).toHaveTextContent(
      'Recent hour · 70.2 ms per call · 91,234.1 ms over 1,300 calls · 5 samples')
    expect(container.textContent).not.toMatch(/0000/)
  })

  it('rounds signal values and lists the measurement as labelled rows', () => {
    const stages = [{ name: 'index_retirement', state: 'partial', output: {
      topic: 'index_retirement', state: 'unknown',
      values: { example_observed_hours: 71.99999999999, observed_indexes: 3 } } }]
    const plan = { revision: 'v1', plan_id: 81, plan_hash: 'digest', status: 'completed',
      measurement: { change_pct: -12.345678, calls: 0, window: { hours: 2 } } }
    const { container } = render(<DeepReview database="orders" run={{ run_id: 2,
      state: 'concluded', stages, plan, discovery: { pilot: { revision: 'v1' } } }} />)
    expect(screen.getByText('example observed hours · 72')).toBeInTheDocument()
    expect(screen.getByText('observed indexes · 3')).toBeInTheDocument()
    expect(screen.getByText('change pct · -12.3')).toBeInTheDocument()
    expect(screen.getByText('calls · 0')).toBeInTheDocument()
    expect(screen.getByText('window · {"hours":2}')).toBeInTheDocument()
    expect(container.textContent).not.toMatch(/9999|345678|"change_pct"/)
  })

  // Reviewer P3: ids lost their exact text ('finding id · 12,345') and small
  // fractions read as 0.
  it('shows measurement ids and ordinals exactly and keeps small fractions', () => {
    expect(formatMeasure(0.0123)).toBe('0.012')
    expect(formatMeasure(-0.004)).toBe('-0.004')
    expect(formatMeasure(0.05)).toBe('0.1')
    const plan = { revision: 'v1', plan_id: 81, plan_hash: 'digest', status: 'completed',
      measurement: { finding_id: 12345, managed_change_id: 1024, id: 1234, ordinal: 1001,
        queryid: -8172635412345, calls: 12345, ratio: 0.0123 } }
    render(<DeepReview database="orders" run={{ run_id: 2, state: 'concluded',
      stages: [], plan, discovery: { pilot: { revision: 'v1' } } }} />)
    expect(screen.getByText('finding id · 12345')).toBeInTheDocument()
    expect(screen.getByText('managed change id · 1024')).toBeInTheDocument()
    expect(screen.getByText('id · 1234')).toBeInTheDocument()
    expect(screen.getByText('ordinal · 1001')).toBeInTheDocument()
    expect(screen.getByText('queryid · -8172635412345')).toBeInTheDocument()
    expect(screen.getByText('calls · 12,345')).toBeInTheDocument()
    expect(screen.getByText('ratio · 0.012')).toBeInTheDocument()
  })
})
