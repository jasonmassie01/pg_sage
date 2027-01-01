import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { HealthHero } from './HealthHero'
import { StatusStrip } from './StatusStrip'

// Both views render one immutable response. Rerender models the next response.
// No concurrent writers, timers, or database calls in either view.
const summary = {
  total_databases: 2, healthy: 2, degraded: 0, total_critical: 0, total_warning: 0,
  incidents_critical: 0, incidents_warning: 0, incidents_unknown: 0,
  stale_collection: 0, freshness_unknown: 0,
}
const databases = ['billing', 'inventory'].map(name => ({
  name, status: { connected: true, findings_warning: 0, collector_last_run: '2026-12-09T01:00Z' },
}))
const clear = /No open critical or warning issues/

it('separates issues from affected databases', () => {
  const totals = { ...summary, healthy: 1, degraded: 1, total_critical: 4 }
  const { rerender } = render(<HealthHero summary={totals} databases={databases} />)
  const hero = screen.getByTestId('health-hero')
  expect(hero).toHaveTextContent('4 Issues Need Attention')
  expect(hero).toHaveTextContent('1 degraded database')
  expect(hero).not.toHaveTextContent('5 Issues')
  rerender(<HealthHero summary={{ ...totals, total_critical: 0 }} databases={databases} />)
  expect(hero).not.toHaveTextContent(/1 Issue|No open/)
  expect(hero).toHaveTextContent('1 degraded database')
})

it.each([
  ['partial', { partial: true }], ['negative', { incidents_warning: -1 }],
  ['out of range', { healthy: 3 }], ['missing database', { healthy: 3, total_databases: 3 }],
  ['unknown', { total_databases: null }], ['overflow', { total_warning: 2 ** 54 }],
])('rejects an all-clear for %s counts', (_, overrides) => {
  render(<HealthHero summary={{ ...summary, ...overrides }} databases={databases} />)
  expect(screen.getByTestId('health-hero')).not.toHaveTextContent(clear)
  expect(screen.getByTestId('health-hero-evidence-gap')).toBeVisible()
})

it('withdraws the clear verdict on a failed refresh or conflicting evidence', () => {
  const { rerender } = render(<HealthHero summary={summary} databases={databases} />)
  expect(screen.getByTestId('health-hero')).toHaveTextContent(clear)
  rerender(<HealthHero summary={summary} databases={databases} stale />)
  expect(screen.getByTestId('health-hero')).not.toHaveTextContent(clear)
  const warning = { name: 'billing', status: { findings_warning: 1 } }
  rerender(<HealthHero summary={summary} databases={[warning, databases[1]]} />)
  expect(screen.getByTestId('health-hero')).not.toHaveTextContent(clear)
})

it('keeps the lead link, shows other urgent work and respects a pinned database', () => {
  const rows = [
    { name: 'billing', state: 'act_now', sentence: 'Check billing.' },
    { name: 'stock', state: 'unreachable', sentence: 'Cannot reach stock.' },
    { name: 'shop', state: 'issues', sentence: 'Check shop.' },
    { name: 'web', state: 'watching', sentence: 'Watching web.' },
  ]
  const data = { home: { databases: [...rows, rows[0]] } }
  const { rerender } = render(<StatusStrip data={data} database="all" home />)
  const panel = screen.getByLabelText('Database status')
  expect(panel).toHaveTextContent('3 databases need attention')
  expect(panel).toHaveTextContent('2 urgent')
  expect(screen.getByRole('link', { name: 'Open issues' }))
    .toHaveAttribute('href', '#/issues?database=billing')
  rerender(<StatusStrip data={data} database="stock" home />)
  expect(panel).not.toHaveTextContent('3 databases')
  expect(screen.getByRole('link', { name: 'Check connection' }))
    .toHaveAttribute('href', '#/database?database=stock')
  rerender(<StatusStrip data={data} database="all" error="offline" home />)
  expect(screen.queryByLabelText('Database status')).toBeNull()
})

it('a missing name or missing status cannot stand in for another database', () => {
  const first = databases[0]
  const { rerender } = render(<HealthHero summary={summary} databases={[first, first]} />)
  expect(screen.getByTestId('health-hero')).not.toHaveTextContent(clear)
  for (const row of [{ name: 'stock', status: {} }, { name: ' ', status: first.status }]) {
    rerender(<HealthHero summary={summary} databases={[first, row]} />)
    expect(screen.getByTestId('health-hero')).not.toHaveTextContent(clear)
  }
})

it('shows an urgent lead even when the first row was quiet', () => {
  const rows = [
    { name: 'orders', state: 'watching', sentence: 'Watching orders.' },
    { name: 'stock', state: 'issues', sentence: 'See stock.' },
    { name: 'billing', state: 'act_now', sentence: 'Check billing.' },
  ]
  render(<StatusStrip home database="all" data={{ home: { databases: rows } }} />)
  expect(screen.getByRole('alert')).toHaveTextContent('Check billing.')
  expect(screen.getByLabelText('Database status')).toHaveTextContent('2 databases need attention')
})

it.each(['not a timestamp', '2026-02-30T09:00:00Z', '0001-01-01T00:00:00Z'])(
  'rejects a missing connection state with invalid collection time %s', value => {
    const row = { name: 'billing', status: { collector_last_run: value } }
    render(<HealthHero summary={summary} databases={[row, databases[1]]} />)
    expect(screen.getByTestId('health-hero')).not.toHaveTextContent(clear)
  },
)
