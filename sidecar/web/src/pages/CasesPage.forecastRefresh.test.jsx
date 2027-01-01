import { act, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { stubFetch } from '../test/fetchStub'
import { CasesPage } from './CasesPage'

const tick = ms => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
const other = {
  id: 'incident:orders:lock_contention:1', source_type: 'incident',
  source_ids: ['1'], database_name: 'orders', title: 'Lock storm',
  severity: 'critical', state: 'open',
}

beforeEach(() => {
  vi.useFakeTimers()
  window.history.replaceState(null, '', '#/forecasts')
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '#/cases')
})

it('keeps missing forecast evidence visible through a failed refresh', async () => {
  stubFetch({
    '/api/v1/cases': [
      { json: { cases: [other], source_states: [{ source: 'incident', state: 'on' }] } },
      { status: 502, statusText: 'Bad Gateway', json: { error: 'sidecar restarting' } },
      { json: { cases: [other], source_states: [{ source: 'forecaster', state: 'on' }] } },
    ],
    '/api/v1/investigations?database=all': { json: { items: [] } },
  })
  render(<CasesPage database="all" initialSource="forecast" />)
  await tick(0)
  expect(screen.getByText(/Check collection status/)).toBeVisible()
  expect(screen.queryByText('No open issues.')).toBeNull()
  await tick(30000)
  expect(screen.getByTestId('query-stale')).toHaveTextContent('sidecar restarting')
  expect(screen.getByText(/Check collection status/)).toBeVisible()
  await tick(30000)
  expect(screen.queryByTestId('query-stale')).toBeNull()
  expect(screen.queryByText(/Check collection status/)).toBeNull()
  expect(screen.getByText(/No open forecasts in this view/)).toBeVisible()
})
