import { act, render, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeBroadcastChannel } from '../test/fakeBroadcastChannel'
import { FakeEventSource } from '../test/fakeEventSource'
import { stubFetch } from '../test/fetchStub'
import { hideTab, resetVisibility, showTab } from '../test/visibility'

// UI-08: six open streams fill a browser's connections to one host, so a
// hidden tab gives its stream back and every tab gives way to a stop.

let connections, live, api, otherTab

beforeEach(async () => {
  vi.useFakeTimers()
  vi.resetModules()
  vi.stubGlobal('BroadcastChannel', FakeBroadcastChannel)
  connections = await import('../lib/connections')
  live = await import('./useLiveEvents')
  api = await import('./useAPI')
  otherTab = new FakeBroadcastChannel('pg_sage_live')
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  resetVisibility()
  FakeBroadcastChannel.open.clear()
})

const latest = () => FakeEventSource.instances.at(-1)
const held = () => FakeEventSource.instances
  .filter(s => s.readyState !== FakeEventSource.CLOSED).length
const advance = ms => act(async () => { await vi.advanceTimersByTimeAsync(ms) })

function Page({ url = '/api/v1/actions', types = ['actions'] }) {
  const { refetch } = api.useAPI(url, 30000)
  live.useLiveRefetch(types, refetch, { database: 'shop' })
  return null
}
async function open(reply = { json: {} }) {
  const fetch = stubFetch({ '/api/v1/actions': reply })
  render(<live.LiveEventsProvider><Page /></live.LiveEventsProvider>)
  await advance(0)
  return fetch
}

describe('a hidden tab', () => {
  it('holds no stream, and reads once when it is shown again', async () => {
    const fetch = await open()
    act(() => latest().open())
    expect(held()).toBe(1)
    act(() => hideTab())
    expect(held()).toBe(0)
    await advance(120_000)
    expect(held()).toBe(0)
    expect(fetch).toHaveBeenCalledTimes(1)
    act(() => showTab())
    expect(held()).toBe(1)
    await advance(3000)
    // The skipped poll and the resync ask for the same thing: one read.
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  it('reads within 3 s also when no poll was missed', async () => {
    const fetch = await open()
    act(() => hideTab())
    await advance(1000)
    act(() => showTab())
    await advance(3000)
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  it('a list without event types of its own is told as well', async () => {
    const refetch = vi.fn()
    function Header() { live.useLiveRefetch([], refetch); return null }
    render(<live.LiveEventsProvider><Header /></live.LiveEventsProvider>)
    act(() => latest().open())
    act(() => latest().emit('actions', { type: 'actions' }))
    await advance(3000)
    expect(refetch).not.toHaveBeenCalled()
    act(() => hideTab())
    act(() => showTab())
    await advance(3000)
    expect(refetch).toHaveBeenCalledOnce()
  })

  it('a real event after the return still causes its own read', async () => {
    const fetch = await open()
    act(() => hideTab())
    await advance(60_000)
    act(() => showTab())
    await advance(500)
    act(() => latest().open())
    act(() => latest().emit('actions', { type: 'actions', database: 'shop' }))
    await advance(3000)
    expect(fetch).toHaveBeenCalledTimes(3)
  })

  it('does not reopen a stream that was waiting to retry', async () => {
    await open()
    act(() => latest().fail({ closed: true }))
    act(() => hideTab())
    await advance(60_000)
    expect(held()).toBe(0)
  })
})

describe('another tab is about to stop changes', () => {
  it('closes the stream, aborts the read and starts none for 15 seconds', async () => {
    const waiting = Promise.withResolvers()
    const fetch = await open((_, __, n) => n === 0 ? waiting.promise : { json: {} })
    const first = fetch.mock.calls[0][1].signal
    act(() => otherTab.postMessage('release'))
    expect(held()).toBe(0)
    expect(first.aborted).toBe(true)
    expect(connections.connectionsHeld()).toBe(true)
    await advance(14_900)
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(held()).toBe(0)
    await advance(200)
    expect(held()).toBe(1)
    expect(fetch).toHaveBeenCalledTimes(2)
    await advance(3000)
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  it('holds back a poll that falls due and a page opened in the pause', async () => {
    const fetch = await open()
    await advance(20_000)
    act(() => otherTab.postMessage('release'))
    const late = renderHook(() => api.useAPI('/api/v1/actions', 30000))
    await advance(12_000) // the 30 s poll fell due
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(late.result.current.loading).toBe(true)
    await advance(3100)
    expect(fetch).toHaveBeenCalledTimes(3)
    expect(late.result.current.loading).toBe(false)
  })

  it('a hidden tab stays without a stream after the pause', async () => {
    await open()
    act(() => hideTab())
    act(() => otherTab.postMessage('release'))
    await advance(16_000)
    expect(held()).toBe(0)
    act(() => showTab())
    expect(held()).toBe(1)
  })

  it('a second release restarts the 15 seconds; other messages do nothing', async () => {
    await open()
    act(() => otherTab.postMessage('hello'))
    expect(held()).toBe(1)
    act(() => otherTab.postMessage('release'))
    await advance(10_000)
    act(() => otherTab.postMessage('release'))
    await advance(10_000)
    expect(held()).toBe(0)
    await advance(5100)
    expect(held()).toBe(1)
  })
})

describe('the tab that stops changes', () => {
  it('tells the others, gives way itself and takes its stream back at the answer', async () => {
    const fetch = await open()
    let done
    act(() => { done = connections.releaseConnections() })
    expect(otherTab.received).toEqual(['release'])
    expect(held()).toBe(0)
    await advance(60_000)
    expect(fetch).toHaveBeenCalledTimes(1)
    act(() => { done(); done() })
    await advance(0)
    expect(held()).toBe(1)
    expect(fetch).toHaveBeenCalledTimes(2)
    expect(connections.connectionsHeld()).toBe(false)
  })

  it('works alone in a browser without BroadcastChannel', async () => {
    vi.stubGlobal('BroadcastChannel', undefined)
    vi.resetModules()
    connections = await import('../lib/connections')
    live = await import('./useLiveEvents')
    api = await import('./useAPI')
    await open()
    let done
    act(() => { done = connections.releaseConnections() })
    expect(held()).toBe(0)
    act(() => done())
    expect(held()).toBe(1)
  })

  it.each(['constructor', 'postMessage'])('still releases this tab if %s fails', async fault => {
    const blocked = () => { throw new DOMException('Unavailable', 'SecurityError') }
    vi.stubGlobal('BroadcastChannel', fault === 'constructor'
      ? class { constructor() { blocked() } }
      : class { postMessage() { blocked() } })
    await open()
    let done
    act(() => { done = connections.releaseConnections() })
    expect(held()).toBe(0)
    act(() => done())
    expect(held()).toBe(1)
    expect(connections.connectionsHeld()).toBe(false)
  })

  it('an unmounted page takes no part any more', async () => {
    stubFetch({ '/api/v1/actions': { json: {} } })
    const view = render(<live.LiveEventsProvider><Page /></live.LiveEventsProvider>)
    await advance(0)
    view.unmount()
    act(() => otherTab.postMessage('release'))
    await advance(16_000)
    expect(held()).toBe(0)
  })
})
