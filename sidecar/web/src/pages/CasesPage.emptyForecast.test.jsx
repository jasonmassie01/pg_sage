import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { CasesPage } from './CasesPage'

let report
vi.mock('../hooks/useAPI', () => ({
  useAPI: url => ({
    data: url.startsWith('/api/v1/cases') ? report : { items: [] },
    loading: false, error: null, refetch: vi.fn(),
  }),
}))
vi.mock('../components/Toast', () => ({
  useToast: () => ({ success: vi.fn(), error: vi.fn() }),
}))

const counter = {
  id: 'finding:shop:sequence_exhaustion:sequence:public.tickets_id_seq',
  identity_key: 'finding:shop:sequence_exhaustion:sequence:public.tickets_id_seq',
  database_name: 'shop', source_type: 'finding', state: 'open', severity: 'warning',
  title: 'Sequence public.tickets_id_seq is 88.5% consumed (integer)',
  observed_at: '2026-12-28T11:00:00Z',
  evidence: [{ type: 'finding', detail: { usage_pct: 88.5 } }],
}
const page = () => <CasesPage database="shop" initialSource="forecast" />
const empty = /No open forecasts in this view/
const hidden = /Sequence warnings are listed separately/

beforeEach(() => {
  window.history.replaceState(null, '', '#/forecasts')
  report = { cases: [], source_states: [] }
})

// The list has no timer or network requests of its own. The existing hook
// supplies successive reports here, including the recorded shop shape.
describe('empty forecast filter', () => {
  it('keeps the sequence warning reachable without inventing a date', () => {
    report.cases = [counter]
    render(page())
    expect(screen.getByText(empty)).toBeVisible()
    expect(screen.getByText(hidden)).toBeVisible()
    expect(screen.queryByText(/estimated at/)).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Show all issues' }))
    expect(screen.queryByText(hidden)).toBeNull()
    expect(screen.getByText(/88.5% of its reported range/)).toBeVisible()
  })

  it('preserves missing evidence and stops claiming an empty list on refresh', () => {
    const { rerender } = render(page())
    expect(screen.getByText(/Check collection status/)).toBeVisible()
    expect(screen.getByText(empty)).toBeVisible()
    expect(screen.queryByText(hidden)).toBeNull()
    report = { cases: [{ ...counter, source_type: 'forecast',
      identity_key: 'finding:shop:forecast_sequence_runway:sequence:public.tickets_id_seq',
      title: 'Sequence approaches its limit' }] }
    rerender(page())
    expect(screen.queryByText(empty)).toBeNull()
    expect(screen.getByText('Sequence approaches its limit')).toBeVisible()
  })

  it('does not mistake a source switch for a measured forecast', () => {
    report.source_states = [{ source: 'forecaster', state: 'on' }]
    const { rerender } = render(page())
    expect(screen.getByText(/Check the latest readings and limits/)).toBeVisible()
    expect(screen.queryByText('No open issues.')).toBeNull()
    report = { cases: [counter], source_states: [
      { source: 'forecaster', state: 'off', text: 'Forecast checks are off.' },
    ] }
    rerender(page())
    expect(screen.getByText('Forecast checks are off.')).toBeVisible()
    expect(screen.getByText(hidden)).toBeVisible()
  })

  for (const [name, values] of [
    ['another database', { database_name: 'warehouse' }],
    ['resolved state', { state: 'resolved' }],
    ['missing identity', { identity_key: null }],
    ['unrelated source', { source_type: 'incident' }],
    ['similar key', { identity_key: 'finding:shop:sequence_exhaustion_old:sequence:seq' }],
  ]) {
    it('ignores ' + name, () => {
      report.cases = [{ ...counter, ...values }]
      render(page())
      expect(screen.getByText(empty)).toBeVisible()
      expect(screen.queryByText(hidden)).toBeNull()
    })
  }
})
