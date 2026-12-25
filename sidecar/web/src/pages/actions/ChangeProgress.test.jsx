import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ChangeProgress } from './ChangeProgress'
import { announceProgress } from './progressNotice'

const user = { role: 'operator', id: 12 }
const scope = { user, database: 'shop', databases: [{ name: 'shop' }], route: '/changes' }
const offer = { database: 'shop', id: 73 }
const started = {
  ...offer, queue_id: 73, ok: true, status: 'executing', execution_started: true,
  run_state: 'running', result_state: 'none', label: 'Working',
}
const applied = {
  ...offer, queue_id: 73, ok: true, status: 'executed', executed: true,
  run_state: 'done', result_state: 'checking', label: 'Done, checking that it helps',
  action_log_id: 901, result_text: 'pg_sage is checking the effect.',
}
const failed = {
  ...offer, queue_id: 73, ok: false, status: 'failed', executed: false,
  run_state: 'failed', result_state: 'none', action_log_id: 819,
  failure: { code: 'no_access', detail: 'private detail' },
  label: 'private label', error: 'private server error',
}
const result = row => Promise.resolve(Response.json(row))
const advance = ms => act(() => vi.advanceTimersByTimeAsync(ms))

beforeEach(() => vi.useFakeTimers())
afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals() })

async function follow(target = offer) {
  act(() => announceProgress(target))
  await advance(0)
}

it('tracks only the returned database and queue ID and stops at the first confirmed result',
  async () => {
    const send = vi.fn().mockImplementationOnce(() => result(started))
      .mockImplementation(() => result(applied))
    vi.stubGlobal('fetch', send)
    render(<ChangeProgress {...scope} />)
    await follow()
    expect(screen.getByRole('status')).toHaveTextContent('Working')
    expect(send).toHaveBeenCalledTimes(1)
    await advance(5000)
    expect(screen.getByRole('status')).toHaveTextContent('Done, checking that it helps')
    expect(screen.getByRole('link')).toHaveAttribute('href', '#/changes?action=901&database=shop')
    await advance(180000)
    expect(send).toHaveBeenCalledTimes(2)
    for (const [url, req] of send.mock.calls) {
      expect(url).toBe('/api/v1/changes/73?database=shop')
      expect(req.method ?? 'GET').toBe('GET')
    }
    fireEvent.click(screen.getByRole('button', { name: /dismiss/i }))
    expect(screen.queryByRole('status')).toBeNull()
  })

it.each([null, {}, { ...applied, database: 'other' }, { ...applied, id: 71 },
  { ...applied, queue_id: 71 }, { ...applied, executed: false },
  { ...applied, ok: false }, { ...applied, run_state: 'unknown' },
])('rejects mismatched progress and provides a route to reconcile %j', async body => {
  const send = vi.fn(() => result(body))
  vi.stubGlobal('fetch', send)
  render(<ChangeProgress {...scope} />)
  await follow()
  await advance(130000)
  expect(screen.getByRole('alert')).toHaveTextContent(/could not confirm/i)
  expect(screen.queryByText(/checking that it helps/)).toBeNull()
  expect(send).toHaveBeenCalledTimes(1)
})

it.each([{ route: '/issues' }, { database: 'other' }, { user: { role: 'viewer' } },
  { databases: [] }, { user: { ...user, id: 121 } }])(
  'aborts even a stalled GET on a new route, caller or scope %j', async delta => {
    const send = vi.fn(() => new Promise(() => {}))
    vi.stubGlobal('fetch', send)
    const { rerender } = render(<ChangeProgress {...scope} />)
    await follow()
    const signal = send.mock.calls[0][1].signal
    expect(signal.aborted).toBe(false)
    rerender(<ChangeProgress {...scope} {...delta} />)
    expect(signal.aborted).toBe(true)
    expect(screen.queryByText(/#73/)).toBeNull()
    await advance(10000)
    expect(send).toHaveBeenCalledTimes(1)
  })

it('rejects bad offers, duplicate notices and hidden databases', async () => {
  const send = vi.fn(() => result(started))
  vi.stubGlobal('fetch', send)
  render(<ChangeProgress {...scope} />)
  for (const data of [null, {}, { ...offer, database: 'all' }, { ...offer, database: 'other' },
    { ...offer, id: 0 }, { ...offer, id: Number.MAX_SAFE_INTEGER + 1 }]) await follow(data)
  expect(send).not.toHaveBeenCalled()
  await follow()
  await follow()
  expect(send).toHaveBeenCalledTimes(1)
})

it('closes polling on access loss without leaking prior results', async () => {
  const send = vi.fn().mockImplementationOnce(() => result(started))
    .mockResolvedValue(Response.json({ error: 'permission denied' }, { status: 403 }))
  vi.stubGlobal('fetch', send)
  render(<ChangeProgress {...scope} />)
  await follow()
  await advance(130000)
  expect(send).toHaveBeenCalledTimes(2)
  expect(screen.getByRole('alert')).toHaveTextContent(/could not confirm/i)
  expect(screen.queryByText(/Working/)).toBeNull()
})

it('limits concurrent work and stops even when the server always answers working', async () => {
  const send = vi.fn(url => {
    const id = Number(url.split('/').pop().split('?')[0])
    return result({ ...started, id, queue_id: id })
  })
  vi.stubGlobal('fetch', send)
  render(<ChangeProgress {...scope} database="all" />)
  for (let id = 1; id <= 6; id++) await follow({ ...offer, id })
  expect(screen.getAllByRole('status')).toHaveLength(4)
  await advance(121000)
  const bound = send.mock.calls.length
  expect(bound).toBeLessThanOrEqual(102)
  expect(screen.getAllByText(/follow it in changes/i)).toHaveLength(4)
  await advance(130000)
  expect(send).toHaveBeenCalledTimes(bound)
})

it.each([
  ['no_access', /permission.*role/i],
  ['lock_timeout', /lock.*blocking/i],
  ['cancelled', /cancelled.*history/i],
  ['restarted', /interrupted.*cleanup/i],
  ['failed', /history.*retrying/i],
  ['constructor', /history.*retrying/i],
  ['private code', /history.*retrying/i],
])('explains %s locally and opens the failed action, not the queue item', async (code, hint) => {
  const body = { ...failed, failure: { ...failed.failure, code } }
  const send = vi.fn().mockImplementationOnce(() => result(started))
    .mockImplementation(() => result(body))
  vi.stubGlobal('fetch', send)
  render(<ChangeProgress {...scope} />)
  await follow()
  expect(screen.getByRole('status')).toHaveTextContent('Working')
  await advance(5000)
  const alert = screen.getByRole('alert')
  expect(alert).toHaveTextContent(/#73 on shop.*did not run/i)
  expect(alert).toHaveTextContent(hint)
  expect(alert).not.toHaveTextContent(/private/i)
  expect(screen.getByRole('link')).toHaveAttribute('href', '#/changes?action=819&database=shop')
  await advance(130000)
  expect(send).toHaveBeenCalledTimes(2)
})

it.each([null, undefined, 0, -1, 8.2, '09', '9&database=other', 2 ** 53, '9223372036854775808'])(
  'opens scoped History when a failed receipt has no usable log reference (%j)', async id => {
    vi.stubGlobal('fetch', () => result({ ...failed, action_log_id: id, failure: null }))
    render(<ChangeProgress {...scope} database="all" />)
    await follow()
    expect(screen.getByRole('alert')).toHaveTextContent(/did not run.*history.*retrying/i)
    expect(screen.getByRole('alert')).not.toHaveTextContent(/private/i)
    expect(screen.getByRole('link')).toHaveAttribute('href', '#/changes?tab=executed&database=shop')
  })

it.each([
  { ...failed, id: 74 }, { ...failed, queue_id: 82 }, { ...failed, database: 'other' },
  { ...failed, run_state: 'running' }, { ...failed, ok: true },
  { ...failed, executed: true }, { ...failed, executed: undefined },
  { ...applied, failure: failed.failure }, { ...applied, action_log_id: null },
  { ...applied, action_log_id: -1 }, { ...applied, action_log_id: 2 ** 53 },
])('does not attribute a failure or follow an unconfirmed receipt %j', async body => {
  vi.stubGlobal('fetch', () => result(body))
  render(<ChangeProgress {...scope} />)
  await follow()
  const alert = screen.getByRole('alert')
  expect(alert).toHaveTextContent(/could not confirm/i)
  expect(alert).not.toHaveTextContent(/private|permission|did not run|checking that it helps/i)
  expect(screen.getByRole('link')).toHaveAttribute('href', '#/changes?tab=progress&database=shop')
})

it.each([failed, applied])('preserves an exact bigint log reference for $status', async body => {
  const id = '9223372036854775807'
  vi.stubGlobal('fetch', () => result({ ...body, action_log_id: id }))
  render(<ChangeProgress {...scope} />)
  await follow()
  const href = '#/changes?action=' + id + '&database=shop'
  expect(screen.getByRole('link')).toHaveAttribute('href', href)
})
