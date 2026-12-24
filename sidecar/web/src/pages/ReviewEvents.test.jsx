import { act, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { LIVE_DEBOUNCE_MS, LiveEventsProvider } from '../hooks/useLiveEvents'
import { FakeEventSource } from '../test/fakeEventSource'
import { gradePayload } from '../test/reviewFixtures'
import hold from '../test/reviewHold.json'
import { ReviewPage } from './ReviewPage'

const selected = '/review?db=orders'
const record = selected + '&run=8'
const base = '/api/v1/databases/orders/review'
const historical = base + '/runs/8'
const grade = base + '/grade'
const viewed = base + '/runs/12/viewed'
const panel = () => screen.getByTestId('deep-review')
const paths = () => fetch.mock.calls.map(([path]) => path)
const stream = () => FakeEventSource.instances[0]
const advance = ms => act(async () => { await vi.advanceTimersByTimeAsync(ms) })

let result
beforeEach(() => {
  vi.useFakeTimers()
  result = hold
  vi.stubGlobal('fetch', vi.fn(async path => {
    const data = path === historical ? result
      : path === grade ? gradePayload({ investigation: result }) : null
    return { ok: true, json: async () => data, text: async () => '' }
  }))
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

function page(route) {
  return <LiveEventsProvider>
    <ReviewPage route={route} database="other" user={{ role: 'admin' }} />
  </LiveEventsProvider>
}

function emit(database) {
  stream().emit('review', { type: 'review', database, payload: { state: 'forged' } })
}

// The Go wire test checks this handoff in addition to the shared historical body.
// Older responses below deliberately have no handoff and show the original reason.
it('keeps the paused decision on the bookmarked run until a scoped reread', async () => {
  result = { ...hold, handoff: {
    database: 'orders', run_id: '8', owner: 'admin', task: 'review', change: 'held',
    heading: 'Decide whether to resume',
    detail: 'Review paused. Confirm the reason with the administrator who paused it ' +
      'before resuming or cancelling in Latest review.',
    missing: 'Need two adjacent completed UTC hours, each with 10 or more calls and no reset.',
  } }
  render(page(record))
  await advance(0)
  const next = screen.getByRole('region', { name: 'Next step' })
  expect(next).toHaveTextContent('Administrator acts next')
  expect(next).toHaveTextContent('No database change')
  expect(next).toHaveTextContent('Decide whether to resume')
  expect(next).toHaveTextContent('before resuming or cancelling in Latest review.')
  expect(next).toHaveTextContent('No reliable comparison')
  expect(next).toHaveTextContent('Need two adjacent completed UTC hours')
  expect(screen.queryByRole('button', { name: /resume/i })).toBeNull()

  result = { ...hold, state: 'queued', reason: 'Recheck requested' }
  emit('orders')
  await advance(LIVE_DEBOUNCE_MS)
  expect(panel()).toHaveTextContent('Recheck requested')
  expect(screen.queryByText('Decide whether to resume')).toBeNull()
  expect(paths()).toEqual([historical, historical])
})

it('coalesces scoped notifications and rereads only the bookmarked investigation', async () => {
  render(page(record))
  await advance(0)
  expect(paths()).toEqual([historical])
  expect(panel()).toHaveTextContent('Paused · Administrator decision required')
  expect(panel()).toHaveTextContent('Why this investigation ran')
  expect(panel()).toHaveTextContent('Upgrade readiness · PostgreSQL 18')
  expect(screen.queryByRole('button', { name: /resume/i })).toBeNull()

  emit('other')
  stream().emit('review', 'bad json')
  await advance(LIVE_DEBOUNCE_MS)
  expect(paths()).toEqual([historical])
  result = { ...hold, state: 'queued', reason: 'Recheck requested' }
  emit('orders')
  emit('orders')
  await advance(LIVE_DEBOUNCE_MS - 1)
  expect(panel()).toHaveTextContent('Paused · Administrator decision required')
  expect(paths()).toEqual([historical])
  await advance(1)
  expect(panel()).toHaveTextContent('Queued')
  expect(panel()).toHaveTextContent('Recheck requested')
  expect(panel()).not.toHaveTextContent('forged')
  expect(paths()).toEqual([historical, historical])
})

it('keeps polling a historical handle if its stream drops', async () => {
  render(page(record))
  await advance(0)
  act(() => stream().fail())
  result = { ...hold, state: 'expired', reason: 'Deadline reached' }
  await advance(59999)
  expect(paths()).toEqual([historical])
  await advance(1)
  expect(paths()).toEqual([historical, historical])
  expect(panel()).toHaveTextContent('Deadline reached')
})

it('cancels a pending refresh on navigation to a different handle', async () => {
  const { rerender } = render(page(record))
  await advance(0)
  emit('orders')
  rerender(page('/review?db=other&run=9'))
  await advance(LIVE_DEBOUNCE_MS)
  expect(paths()).toEqual([historical, '/api/v1/databases/other/review/runs/9'])
  expect(screen.queryByText('Paused by operator')).toBeNull()
})

it('refreshes the latest grade and its older investigation without a second receipt', async () => {
  render(page(selected))
  await advance(0)
  expect(paths().filter(path => path === grade)).toHaveLength(1)
  expect(paths().filter(path => path === viewed)).toHaveLength(1)
  expect(screen.getByRole('link', { name: 'Investigation link' }))
    .toHaveAttribute('href', '#' + record)
  result = { ...hold, state: 'concluded', reason: 'Final review' }
  emit('orders')
  await advance(LIVE_DEBOUNCE_MS)
  expect(panel()).toHaveTextContent('Final review')
  expect(paths().filter(path => path === grade)).toHaveLength(2)
  expect(paths().filter(path => path.endsWith('/viewed'))).toEqual([viewed])
})

it('polls an active review after five seconds even when the stream is silent', async () => {
  result = { ...hold, state: 'investigating', reason: 'Gathering evidence' }
  render(page(selected))
  await advance(0)
  expect(panel()).toHaveTextContent('Gathering evidence')
  result = hold
  await advance(4999)
  expect(paths().filter(path => path === grade)).toHaveLength(1)
  await advance(1)
  expect(paths().filter(path => path === grade)).toHaveLength(2)
  expect(panel()).toHaveTextContent('Paused by operator')
})
