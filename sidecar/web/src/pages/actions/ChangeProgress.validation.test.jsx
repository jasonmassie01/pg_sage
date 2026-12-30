import { act, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { ChangeProgress } from './ChangeProgress'
import { announceProgress } from './progressNotice'

const offer = { database: 'shop-east', id: 37 }
const scope = {
  database: offer.database, databases: [{ name: offer.database }], route: '/changes',
  user: { role: 'operator', id: 12 },
}
const failed = {
  ...offer, queue_id: 37, action_log_id: 901, status: 'failed', run_state: 'failed',
  ok: false, executed: false, label: 'private label', error: 'private error',
}

afterEach(() => vi.unstubAllGlobals())

async function follow(code, fields = {}) {
  const failure = { code, detail: 'private detail' }
  const send = vi.fn().mockResolvedValueOnce(Response.json({ ...failed, failure, ...fields }))
  vi.stubGlobal('fetch', send)
  render(<ChangeProgress {...scope} />)
  act(() => announceProgress(offer))
  const alert = await screen.findByRole('alert')
  expect(alert).toHaveTextContent('#37 on shop-east')
  expect(alert).not.toHaveTextContent(/private|validation_/i)
  expect(send).toHaveBeenCalledTimes(1)
  expect(send.mock.calls[0][0]).toBe('/api/v1/changes/37?database=shop-east')
  expect(send.mock.calls[0][1].method ?? 'GET').toBe('GET')
  return alert
}

it.each([
  ['validation_nulls', /NULLs/i, /owner.*correct values|correct values.*owner/i],
  ['validation_busy', /busy|lock/i, /retry|try again/i],
  ['validation_changed', /changed/i, /check.*migration again/i],
  ['validation_timeout', /time limit|timed out/i, /scan|load|quieter/i],
])('gives one local next step for %s and links to the action', async (code, cause, next) => {
  const alert = await follow(code)
  expect(alert).toHaveTextContent(cause)
  expect(alert).toHaveTextContent(next)
  expect(alert).not.toHaveTextContent(/review history|did not run/i)
  expect(screen.getByRole('link')).toHaveAttribute('href',
    '#/changes?action=901&database=shop-east')
})

it.each([{ database: 'copy' }, { queue_id: 38 }, { executed: true }, { ok: true }])(
  'withholds the validation hint for a contradictory failure %#', async fields => {
    const alert = await follow('validation_nulls', fields)
    expect(alert).toHaveTextContent(/could not confirm/i)
    expect(alert).not.toHaveTextContent(/NULLs|correct values/i)
  },
)

it('does not extrapolate a hint from a related but unknown code', async () => {
  const alert = await follow('validation_nulls_unconfirmed', { action_log_id: null })
  expect(alert).toHaveTextContent(/review history/i)
  expect(alert).not.toHaveTextContent(/NULLs|correct values/i)
  expect(screen.getByRole('link')).toHaveAttribute('href',
    '#/changes?tab=executed&database=shop-east')
})

it.each([
  ['validation_held', /held|withheld/i, /connections.*policy|policy.*connections/i],
  ['validation_stopped', /stopped/i, /stop switch.*operator|operator.*stop switch/i],
])('explains %s without attributing a scan', async (code, state, next) => {
  const alert = await follow(code)
  expect(alert).toHaveTextContent(state)
  expect(alert).toHaveTextContent(next)
  expect(alert).not.toHaveTextContent(/scanned|NULLs|did not run/i)
  expect(screen.getByRole('link')).toHaveAttribute('href',
    '#/changes?action=901&database=shop-east')
})

const current = { name: offer.database, id: 8, database_id: 8, registration_key: 'a'.repeat(64) }
const replacement = { ...current, registration_key: 'b'.repeat(64) }
const peer = { name: 'copy', id: 9, database_id: 9, registration_key: 'c'.repeat(64) }
const failure = { ...failed, failure: { code: 'validation_nulls' } }
const panel = databases => <ChangeProgress {...scope} database="all" databases={databases} />

it.each([
  replacement, { ...current, id: 10, database_id: 10 }, { ...current, registration_key: undefined },
])('retires a settled action and its link on alias reuse %#', async next => {
  const send = vi.fn().mockResolvedValueOnce(Response.json(failure))
  vi.stubGlobal('fetch', send)
  const { rerender } = render(panel([current, peer]))
  act(() => announceProgress(offer))
  const alert = await screen.findByRole('alert')
  expect(alert).toHaveTextContent(/NULLs/i)
  rerender(panel([{ ...peer, registration_key: 'd'.repeat(64) }, { ...current, online: true }]))
  expect(alert).toBeVisible()
  expect(screen.getByRole('link')).toHaveAttribute('href',
    '#/changes?action=901&database=shop-east')
  rerender(panel([peer, next]))
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.queryByRole('link')).toBeNull()
  rerender(panel([current, peer]))
  expect(screen.queryByRole('region')).toBeNull()
  expect(send).toHaveBeenCalledTimes(1)
})

it('aborts the old read and ignores its late answer after the new change starts', async () => {
  let finish
  const send = vi.fn().mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    .mockResolvedValueOnce(Response.json({
      ...failed, action_log_id: 902, failure: { code: 'validation_busy' },
    }))
  vi.stubGlobal('fetch', send)
  const { rerender } = render(panel([current]))
  act(() => announceProgress(offer))
  expect(screen.getByRole('status')).toHaveTextContent(/Working/i)
  const signal = send.mock.calls[0][1].signal
  expect(signal.aborted).toBe(false)
  rerender(panel([replacement]))
  expect(signal.aborted).toBe(true)
  expect(screen.queryByRole('region')).toBeNull()
  act(() => announceProgress(offer))
  expect(await screen.findByRole('alert')).toHaveTextContent(/busy/i)
  await act(async () => finish(Response.json(failure)))
  expect(screen.getByRole('alert')).toHaveTextContent(/busy/i)
  expect(screen.getByRole('alert')).not.toHaveTextContent(/NULLs/i)
  expect(screen.getByRole('link')).toHaveAttribute('href',
    '#/changes?action=902&database=shop-east')
  expect(send).toHaveBeenCalledTimes(2)
})

it('drops ambiguous progress without losing a second database with the same queue ID', () => {
  const send = vi.fn(() => new Promise(() => {}))
  vi.stubGlobal('fetch', send)
  const { rerender } = render(panel([current, peer]))
  act(() => announceProgress(offer))
  act(() => announceProgress({ ...offer, database: peer.name }))
  expect(screen.getAllByRole('status')).toHaveLength(2)
  rerender(panel([current, replacement, peer]))
  expect(send.mock.calls[0][1].signal.aborted).toBe(true)
  expect(send.mock.calls[1][1].signal.aborted).toBe(false)
  expect(screen.getByRole('status')).toHaveTextContent('#37 on copy')
  act(() => announceProgress(offer))
  rerender(panel([current, peer]))
  expect(screen.getByRole('link')).toHaveAttribute('href', '#/changes?tab=progress&database=copy')
  expect(send).toHaveBeenCalledTimes(2)
})
