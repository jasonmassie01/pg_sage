import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { apiSend, parseError } from '../lib/api'
import { hideTab, resetVisibility, showTab } from '../test/visibility'
import { useAPI } from './useAPI'

const good = () => new Response('{"health":91}')
const busy = (seconds, status = 429) => new Response('{"error":"rate limit exceeded"}', {
  status, headers: seconds == null ? {} : { 'Retry-After': seconds },
})
const advance = ms => act(async () => { await vi.advanceTimersByTimeAsync(ms) })

beforeEach(() => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-11-09T12:00:00Z'))
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  resetVisibility()
})

it('keeps explicit delay hints separate from malformed headers and authentication failures',
  async () => {
    for (const invalid of [null, '', '0', '-1', '2.5', '1 second', '1e2', '1, 2', '99999999999']) {
      const err = await parseError(busy(invalid))
      expect(err.retryAfterMs).toBe(0)
      expect(err.message).toBe('rate limit exceeded (429)')
    }
    for (const value of [1, 60]) {
      const err = await parseError(busy(String(value)))
      expect(err.serverMessage).toBe('rate limit exceeded')
      expect(err.message).toContain(`${value} second`)
      expect(err.retryAfterMs).toBe(value * 1000)
    }
    expect((await parseError(busy('12', 403))).retryAfterMs).toBe(0)
  })

it('honors the first throttle through a moving window, then resumes normal cadence', async () => {
  const fetch = vi.fn(good).mockImplementationOnce(good).mockImplementationOnce(() => busy('60'))
  vi.stubGlobal('fetch', fetch)
  const { result, rerender } = renderHook(url => useAPI(url, 5000),
    { initialProps: '/fleet?database=alpha&from=1' })
  await advance(5000)
  expect(result.current).toMatchObject({ data: { health: 91 }, stale: true, errorStatus: 429 })
  await advance(4100)
  rerender('/fleet?database=alpha&from=2')
  await advance(55899)
  expect(fetch).toHaveBeenCalledTimes(2)
  await advance(1)
  expect(fetch.mock.calls[2][0]).toBe('/fleet?database=alpha&from=2')
  expect(result.current).toMatchObject({ data: { health: 91 }, stale: false, error: null })
  await advance(5000)
  expect(fetch).toHaveBeenCalledTimes(4)
})

it('defers a hidden tab, keeps slower polling and honors a user refresh', async () => {
  const fetch = vi.fn(good).mockImplementationOnce(() => busy('15'))
  vi.stubGlobal('fetch', fetch)
  const { result } = renderHook(() => useAPI('/fleet', 30000))
  await advance(29999)
  expect(fetch).toHaveBeenCalledTimes(1)
  await act(async () => hideTab())
  await advance(30000)
  expect(fetch).toHaveBeenCalledTimes(1)
  await act(async () => showTab())
  expect(fetch).toHaveBeenCalledTimes(2)
  fetch.mockImplementationOnce(() => busy('60'))
  await act(async () => result.current.refetch())
  expect(result.current.stale).toBe(true)
  await act(async () => result.current.refetch())
  expect(result.current.stale).toBe(false)
  expect(fetch).toHaveBeenCalledTimes(4)
})

it('does not transfer an old response to a new database or let it delay the new poll', async () => {
  let finish
  const pending = new Promise(resolve => { finish = resolve })
  const fetch = vi.fn(good).mockImplementationOnce(() => pending)
  vi.stubGlobal('fetch', fetch)
  const { result, rerender, unmount } = renderHook(url => useAPI(url, 1000),
    { initialProps: '/fleet?database=alpha' })
  rerender('/fleet?database=bravo')
  await advance(0)
  expect(fetch.mock.calls[0][1].signal.aborted).toBe(true)
  await act(async () => finish(busy('60')))
  expect(result.current).toMatchObject({ loading: false, data: { health: 91 }, error: null })
  await advance(1000)
  expect(fetch).toHaveBeenCalledTimes(3)
  unmount()
  await advance(60000)
  expect(fetch).toHaveBeenCalledTimes(3)
})

it('never replays a write even when a delay hint is present', async () => {
  const fetch = vi.fn(() => busy('5'))
  vi.stubGlobal('fetch', fetch)
  await expect(apiSend('PUT', '/managed/1', { enabled: false }))
    .rejects.toMatchObject({ status: 429, retryAfterMs: 5000 })
  await advance(300000)
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(fetch.mock.calls[0][1].method).toBe('PUT')
})
