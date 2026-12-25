import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import userEvent from '@testing-library/user-event'
import { EmergencyStopControl } from './EmergencyStopControl'
import { controlScope, postControl } from './emergencyReview'

const at = '2026-12-18T22:03:00.000001Z'
const runtime = 'f'.repeat(64)
const changed = '2026-12-18T22:03:00.000002Z'
const orders = { name: 'orders', database_id: 8, id: 8, registration_key: runtime,
  emergency_stopped: false }
const logs = { name: 'logs', database_id: 9, id: 9, registration_key: 'e'.repeat(64),
  emergency_stopped: false }
const stopped = { ...orders, emergency_stopped: true, emergency_stopped_by: 'lead',
  emergency_stopped_at: at, stop_key: 'k1' }
const fleet = { fleet_stopped: true, fleet_stopped_at: at, fleet_stopped_by: 'lead' }
const operator = { id: 47, role: 'operator' }
const ack = { status: 'stopped', stopped: 1, cancelled_actions: {}, cancel_failures: {} }
const stop = () => screen.getByTestId('header-emergency-stop')
const resume = () => screen.queryByTestId('header-emergency-resume')
const dialog = () => screen.queryByRole('alertdialog')
const confirm = () => within(dialog()).getByRole('button', { name: /^Confirm/ })
const payload = () => JSON.parse(fetch.mock.calls.at(-1)[1].body)

function renderStop(overrides = {}) {
  const onChanged = vi.fn()
  const initial = { databases: [stopped, logs], user: operator, canControl: true, onChanged,
    selectedDB: 'orders', ...overrides }
  const ui = render(<EmergencyStopControl {...initial} />)
  return { onChanged,
    update: patch => ui.rerender(<EmergencyStopControl {...initial} {...patch} />) }
}

// The request goes out 50 ms after the click, and a lost or odd answer is
// followed by one read of the stop flags (UI-08).
const posts = () => fetch.mock.calls.filter(([, o]) => o?.method === 'POST')
const sent = n => waitFor(() => expect(posts()).toHaveLength(n))
beforeEach(() => vi.stubGlobal('fetch', vi.fn(async url => Response.json(
  url === '/api/v1/databases' ? { summary: {}, databases: [orders, logs] } : ack))))
afterEach(() => vi.unstubAllGlobals())

describe('confirmation names the operation, consequences and scope', () => {
  it('emergency stop preserves access and monitoring and may leave active work', async () => {
    const user = userEvent.setup()
    renderStop({ databases: [orders], user: { id: 1, role: 'admin' } })
    expect(stop()).toHaveTextContent('Stop changes on orders')
    await user.click(stop())
    expect(dialog()).toHaveTextContent('Stop pg_sage changes on orders')
    expect(dialog()).toHaveTextContent(/PostgreSQL stays online/i)
    expect(dialog()).toHaveTextContent(/monitoring continues/i)
    expect(dialog()).toHaveTextContent(/cancel.*running/i)
    expect(dialog()).toHaveTextContent(/resume/i)
    expect(confirm()).not.toHaveFocus()
    await user.keyboard('{Enter}')
    expect(dialog()).toBeNull()
    expect(fetch).not.toHaveBeenCalled()
    expect(stop()).toHaveFocus()
  })

  it('explains the fleet latch even from a tag-filtered view', () => {
    renderStop({ selectedDB: 'all', selectedTag: 'qa' })
    expect(resume()).toBeNull()
    fireEvent.click(stop())
    expect(dialog()).toHaveTextContent(/entire fleet/i)
    expect(dialog()).toHaveTextContent(/outside.*qa/i)
    expect(dialog()).toHaveTextContent(/databases added/i)
    expect(dialog()).toHaveTextContent('orders')
    expect(dialog()).toHaveTextContent('logs')
    expect(fetch).not.toHaveBeenCalled()
  })

  it('cannot resume one database while a known fleet stop is active', () => {
    renderStop({ fleetStop: fleet })
    expect(resume()).toBeNull()
    expect(screen.getByText(/select all databases.*resume/i)).toBeVisible()
    expect(stop()).toBeEnabled()
    expect(fetch).not.toHaveBeenCalled()
  })

  it('distinguishes the aggregate warning from a fleet latch', () => {
    renderStop({ summaryStopped: true, fleetStop: { emergency_stopped: true } })
    expect(resume()).toBeEnabled()
    expect(screen.queryByText(/select all databases.*resume/i)).toBeNull()
  })

  it.each([
    ['no user', { user: null }],
    ['no permission', { canControl: false }],
    ['viewer', { user: { id: 3, role: 'viewer' } }],
    ['no database', { selectedDB: '' }],
    ['no scope', { selectedDB: undefined }],
    ['unknown', { selectedDB: 'removed' }],
    ['ambiguous', { databases: [orders, stopped] }],
    ['empty roster', { databases: [] }],
    ['missing snapshot', { databases: null }],
  ])('cannot offer an ambiguous or unauthorized stop for %s', (_, props) => {
    renderStop(props)
    expect(screen.queryByTestId('header-emergency-stop')).toBeNull()
    expect(resume()).toBeNull()
  })

  it.each([
    ['stale', { inventoryError: 'timeout' }],
    ['missing actor', { user: { role: 'admin' } }],
    ['invalid actor', { user: { id: 0, role: 'operator' } }],
    ['runtime omitted', { databases: [{ ...stopped, registration_key: undefined }] }],
    ['stop key missing', { databases: [{ ...stopped, stop_key: undefined }] }],
    ['stop missing', { databases: [{ ...stopped, emergency_stopped_at: undefined }] }],
    ['stop not a date', { databases: [{ ...stopped, emergency_stopped_at: 'bad' }] }],
    ['registration missing', { databases: [{ ...stopped, database_id: undefined }] }],
    ['registration mismatch', { databases: [{ ...stopped, id: 77 }] }],
    ['registration unsafe', { databases: [{ ...stopped, database_id: 2 ** 53 }] }],
    ['fleet time missing', { selectedDB: 'all', fleetStop: { fleet_stopped: true } }],
  ])('can stop but must refresh before resume for %s', (_, props) => {
    renderStop(props)
    expect(stop()).toBeEnabled()
    expect(resume()).toBeNull()
    expect(screen.getByText(/refresh.*resume/i)).toBeVisible()
    expect(fetch).not.toHaveBeenCalled()
  })
})

describe('an armed dialog belongs to one review', () => {
  it.each([
    ['database', { selectedDB: 'logs' }],
    ['to all', { selectedDB: 'all' }],
    ['empty roster', { databases: [] }],
    ['replacement', { databases: [{ ...stopped, database_id: 11, id: 11 }] }],
    ['new stop', { databases: [{ ...stopped, emergency_stopped_at: changed }] }],
    ['stop re-issued at the same time', { databases: [{ ...stopped, stop_key: 'k2' }] }],
    ['new runtime', { databases: [{ ...stopped, registration_key: 'c'.repeat(64) }] }],
    ['new operator', { user: { ...operator, id: 48 } }],
    ['lost role', { user: { ...operator, role: 'viewer' } }],
    ['changed role', { user: { ...operator, role: 'admin' } }],
    ['changed authorization', { canControl: false }],
    ['changed fleet latch', { fleetStop: fleet }],
    ['read error', { inventoryError: 'unavailable' }],
  ])('disarms both decisions for %s, including a switch back', (_, patch) => {
    const { update } = renderStop()
    for (const button of [stop, resume]) {
      fireEvent.click(button())
      expect(dialog()).toBeVisible()
      update(patch)
      expect(dialog()).toBeNull()
      update({})
      expect(dialog()).toBeNull()
      expect(fetch).not.toHaveBeenCalled()
    }
  })

  it('poll order is irrelevant but fleet membership changes cancel the review', () => {
    const { update } = renderStop({ selectedDB: 'all' })
    fireEvent.click(resume())
    update({ databases: [logs, { ...stopped, status: { connected: true } }] })
    expect(dialog()).toBeVisible()
    update({ databases: [logs, stopped, { ...logs, name: 'new', database_id: 14, id: 14 }] })
    expect(dialog()).toBeNull()
    fireEvent.click(stop())
    update({ selectedTag: 'prod' })
    expect(dialog()).toBeNull()
    expect(fetch).not.toHaveBeenCalled()
  })

  it('the exact actor, alias, registration and submillisecond stop go to the server', async () => {
    fetch.mockResolvedValueOnce(Response.json({ status: 'resumed', resumed: 1 }))
    const { onChanged } = renderStop()
    fireEvent.click(resume())
    expect(dialog()).toHaveTextContent(/execution policy/i)
    expect(dialog()).toHaveTextContent('lead')
    fireEvent.click(confirm())
    await waitFor(() => expect(onChanged).toHaveBeenCalledOnce())
    expect(fetch).toHaveBeenCalledTimes(1)
    const [path, opts] = fetch.mock.calls[0]
    expect(path).toBe('/api/v1/resume?database=orders')
    expect(opts.headers['X-Pg-Sage-Resume']).toBe('reviewed-v1')
    expect(payload()).toEqual({ scope: 'orders', user_id: 47, role: 'operator',
      targets: [{ name: 'orders', database_id: 8, stopped_at: at, stop_key: 'k1',
        registration_key: runtime }] })
  })

  it('for a fleet release includes every member and the fleet stop itself', async () => {
    const second = { ...stopped, ...logs, emergency_stopped: true, stop_key: 'k2' }
    fetch.mockResolvedValueOnce(Response.json({ status: 'resumed', resumed: 2 }))
    const { onChanged } = renderStop({ selectedDB: 'all', fleetStop: fleet,
      databases: [stopped, second] })
    fireEvent.click(resume())
    expect(dialog()).toHaveTextContent(/individual stops/i)
    fireEvent.click(confirm())
    await waitFor(() => expect(onChanged).toHaveBeenCalledOnce())
    expect(fetch.mock.calls[0][0]).toBe('/api/v1/resume')
    expect(payload()).toMatchObject({ scope: 'all', fleet_stopped_at: at })
    expect(payload().targets).toEqual(expect.arrayContaining([
      { name: 'orders', database_id: 8, stopped_at: at, registration_key: runtime, stop_key: 'k1' },
      { name: 'logs', database_id: 9, stopped_at: at, registration_key: logs.registration_key,
        stop_key: 'k2' },
    ]))
    expect(payload().targets).toHaveLength(2)
  })
})

describe('outcomes and reconciliation', () => {
  it('serializes through confirmation and inventory refresh, including repeat Enter', async () => {
    const request = Promise.withResolvers()
    const refresh = Promise.withResolvers()
    const onChanged = vi.fn(() => refresh.promise)
    fetch.mockReturnValueOnce(request.promise)
    renderStop({ onChanged })
    fireEvent.click(stop())
    const approve = confirm()
    fireEvent.click(approve)
    fireEvent.click(approve)
    fireEvent.keyDown(approve, { key: 'Escape' })
    expect(approve).toBeDisabled()
    await sent(1)
    await act(async () => request.resolve(Response.json(ack)))
    expect(onChanged).toHaveBeenCalledOnce()
    expect(stop()).toBeDisabled()
    await act(async () => refresh.resolve())
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(stop()).toBeEnabled()
    expect(dialog()).toBeNull()
    expect(stop()).toHaveFocus()
  })

  it('reports unconfirmed cancellation separately without copying private errors', async () => {
    fetch.mockResolvedValueOnce(Response.json({ ...ack,
      cancel_failures: { orders: 'internal-stack' }, cancelled_actions: { orders: [8] } }))
    const { onChanged } = renderStop()
    fireEvent.click(stop())
    fireEvent.click(confirm())
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent(/could not confirm.*running change on orders/i)
    expect(alert).not.toHaveTextContent('internal-stack')
    expect(screen.getByRole('link', { name: 'Look at it' })).toBeVisible()
    expect(onChanged).toHaveBeenCalledOnce()
  })

  it.each([
    ['network', () => Promise.reject(new TypeError('network down'))],
    ['parse', () => Promise.resolve(new Response('bad json'))],
    ['empty', () => Promise.resolve(new Response(null, { status: 204 }))],
    ['unrelated', () => Promise.resolve(Response.json({ status: 'resumed', resumed: 1 }))],
    ['malformed', () => Promise.resolve(Response.json({ ...ack, cancel_failures: [] }))],
    ['bad status', () => Promise.resolve(new Response('bad response', { status: 500 }))],
    ['bad error', () => Promise.resolve(Response.json({ error: {} }, { status: 500 }))],
  ])('checks the current stop after a lost or invalid reply (%s)', async (_, result) => {
    fetch.mockImplementationOnce(result)
    const { onChanged } = renderStop()
    fireEvent.click(stop())
    fireEvent.click(confirm())
    expect(await screen.findByRole('alert')).toBeVisible()
    expect(screen.getByText('Changes can still run.')).toBeVisible()
    expect(onChanged).toHaveBeenCalledOnce()
    expect(fetch).toHaveBeenCalledTimes(2)
    expect(posts()).toHaveLength(1)
    expect(dialog()).toBeNull()
  })

  it('a partial stop persistence failure may still block execution', async () => {
    fetch.mockResolvedValueOnce(Response.json({ error: 'failed to persist emergency stop' },
      { status: 500 }))
    fetch.mockResolvedValueOnce(Response.json({ databases: [stopped, logs] }))
    renderStop()
    fireEvent.click(stop())
    fireEvent.click(confirm())
    expect(await screen.findByRole('alert')).toHaveTextContent('failed to persist')
    expect(screen.getByText(/stopped now, but the stop is not saved/i)).toBeVisible()
  })

  it('does not claim that a concurrent stop was released', async () => {
    fetch.mockResolvedValueOnce(Response.json({ status: 'resumed', resumed: 0 }))
    fetch.mockResolvedValueOnce(Response.json({ databases: [stopped, logs] }))
    const { onChanged } = renderStop()
    fireEvent.click(resume())
    fireEvent.click(confirm())
    expect(await screen.findByRole('alert')).toHaveTextContent('Not resumed.')
    expect(onChanged).toHaveBeenCalledOnce()
  })

  it('does not offer old failure details to the next operator', async () => {
    const delayed = Promise.withResolvers()
    fetch.mockReturnValueOnce(delayed.promise)
    const { update } = renderStop()
    fireEvent.click(stop())
    fireEvent.click(confirm())
    await sent(1)
    update({ user: { role: 'operator', id: 101 } })
    await act(async () => delayed.resolve(Response.json({ error: 'prior session' },
      { status: 403 })))
    expect(dialog()).toBeNull()
    expect(screen.queryByText(/prior session/i)).toBeNull()
    expect(posts()).toHaveLength(1)
  })

  it('surfaces refresh failure even when the server accepted the operation', async () => {
    renderStop({ onChanged: async () => { throw new Error('inventory read failed') } })
    fireEvent.click(stop())
    fireEvent.click(confirm())
    expect(await screen.findByRole('alert')).toHaveTextContent(/inventory.*refresh/i)
    expect(stop()).toBeEnabled()
    expect(fetch).toHaveBeenCalledOnce()
  })
})

it('requires an explicit scope before acting after an unavailable database link', () => {
  const onSelectDB = vi.fn()
  const { update } = renderStop({ selectedDB: 'all', scopeNotice: 'unavailable', onSelectDB })
  expect(screen.queryByTestId('header-emergency-stop')).toBeNull()
  expect(resume()).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Choose All Databases' }))
  expect(onSelectDB).toHaveBeenCalledWith('all')
  update({ scopeNotice: '' })
  expect(dialog()).toBeNull()
  expect(stop()).toHaveTextContent('Stop changes on all 2 databases')
  expect(fetch).not.toHaveBeenCalled()
})

it('counts only confirmed cancellations and clears old feedback when rearmed', async () => {
  fetch.mockResolvedValueOnce(Response.json({ ...ack, cancelled_actions: { orders: [1, 4] } }))
  renderStop({ databases: [orders] })
  fireEvent.click(stop())
  fireEvent.click(confirm())
  expect(await screen.findByText(/2 running changes were stopped/i)).toBeVisible()
  fireEvent.click(stop())
  expect(screen.queryByText(/2 running changes/i)).toBeNull()
  expect(dialog()).toBeVisible()
  expect(fetch).toHaveBeenCalledOnce()
})

it('does not lose a cancellation failure when the inventory confirms the stop', async () => {
  fetch.mockResolvedValueOnce(Response.json({ ...ack,
    cancel_failures: { orders: 'redacted' } }))
  const { update } = renderStop({ databases: [orders] })
  fireEvent.click(stop())
  fireEvent.click(confirm())
  expect(await screen.findByRole('alert')).toHaveTextContent(/could not confirm.*orders/i)
  update({ databases: [stopped] })
  expect(screen.getByRole('alert')).toHaveTextContent(/could not confirm.*orders/i)
  expect(resume()).toBeEnabled()
})

it.each([
  ['more affected than reviewed', { stopped: 2 }],
  ['negative count', { stopped: -1 }],
  ['null action', { cancelled_actions: { orders: [null] } }],
  ['negative action', { cancelled_actions: { orders: [-1] } }],
  ['malformed action', { cancelled_actions: { orders: ['abc'] } }],
  ['unexpected database', { cancelled_actions: { logs: [4] } }],
])('never counts unverifiable cancellation results for %s', async (_, patch) => {
  fetch.mockResolvedValueOnce(Response.json({ ...ack, ...patch }))
  const { onChanged } = renderStop()
  fireEvent.click(stop())
  fireEvent.click(confirm())
  expect(await screen.findByRole('alert')).toHaveTextContent('Not stopped.')
  expect(screen.queryByText(/were? stopped/i)).toBeNull()
  expect(onChanged).toHaveBeenCalledOnce()
})

it('reports other and multiple stops without mislabeling the selected database', () => {
  const { update } = renderStop({ selectedDB: 'logs' })
  const badge = screen.getByTestId('emergency-stop-badge')
  expect(badge).toHaveTextContent('1 other database')
  expect(resume()).toBeNull()
  update({ selectedDB: 'all', databases: [stopped, { ...stopped, name: 'logs' }] })
  expect(badge).toHaveTextContent('2 of 2 databases stopped')
})

it('returns to the control after a stalled fetch with no automatic resubmission', async () => {
  vi.useFakeTimers()
  try {
    fetch.mockImplementationOnce((_, opts) => new Promise((resolve, reject) => {
      opts.signal?.addEventListener('abort', () => reject(opts.signal.reason))
    }))
    const { onChanged } = renderStop()
    fireEvent.click(stop())
    fireEvent.click(confirm())
    await act(async () => vi.advanceTimersByTimeAsync(31_000))
    expect(dialog()).toBeNull()
    expect(screen.getByRole('alert')).toHaveTextContent('Not stopped.')
    expect(stop()).toBeEnabled()
    expect(posts()).toHaveLength(1)
    expect(onChanged).toHaveBeenCalledOnce()
  } finally {
    vi.useRealTimers()
  }
})

it('returns to inventory review when refresh hangs after a confirmed stop', async () => {
  vi.useFakeTimers()
  try {
    const onChanged = vi.fn(() => new Promise(() => {}))
    renderStop({ onChanged })
    fireEvent.click(stop())
    fireEvent.click(confirm())
    await act(async () => vi.advanceTimersByTimeAsync(31_000))
    expect(dialog()).toBeNull()
    expect(screen.getByRole('alert')).toHaveTextContent(/inventory refresh/i)
    expect(stop()).toBeEnabled()
    expect(fetch).toHaveBeenCalledOnce()
    expect(onChanged).toHaveBeenCalledOnce()
  } finally {
    vi.useRealTimers()
  }
})

it('expires a pending stop after a same-name running registration is replaced', () => {
  const { update } = renderStop({ databases: [orders] })
  fireEvent.click(stop())
  expect(dialog()).toBeVisible()
  update({ databases: [{ ...orders, registration_key: 'd'.repeat(64) }] })
  expect(dialog()).toBeNull()
  expect(fetch).not.toHaveBeenCalled()
})

it('validates registration identity for running members of a fleet release too', () => {
  const { update } = renderStop({ selectedDB: 'all' })
  fireEvent.click(resume())
  expect(dialog()).toHaveTextContent('orders')
  update({ databases: [stopped, { ...logs, registration_key: undefined }] })
  expect(dialog()).toBeNull()
  expect(resume()).toBeNull()
  expect(stop()).toBeEnabled()
  expect(fetch).not.toHaveBeenCalled()
})

it('never posts an unreviewed resume for incomplete requests or unknown controls', async () => {
  const scope = controlScope({ databases: [stopped, logs], user: operator, selectedDB: 'orders' })
  for (const [action, target] of [
    ['restart', scope], ['resume', { ...scope, review: null }],
    ['resume', { ...scope, review: {} }], ['stop', null], ['stop', { ...scope, name: '' }],
    ['stop', { ...scope, all: true }], ['resume', { ...scope, all: true }],
  ]) {
    const result = await postControl(target, action)
    expect(result.error).toBeTruthy()
    expect(fetch).not.toHaveBeenCalled()
  }
})

it('recovers a fleet stop left on future members after the last live release', async () => {
  fetch.mockResolvedValueOnce(Response.json({ status: 'resumed', resumed: 0 }))
  const { onChanged } = renderStop({ selectedDB: 'all', fleetStop: fleet, databases: [orders] })
  expect(resume()).toHaveTextContent(/future databases/i)
  fireEvent.click(resume())
  expect(dialog()).toHaveTextContent(/existing databases/i)
  expect(dialog()).toHaveTextContent(/orders/)
  fireEvent.click(confirm())
  await waitFor(() => expect(onChanged).toHaveBeenCalledOnce())
  expect(payload()).toEqual({ scope: 'all', user_id: 47, role: 'operator', fleet_stopped_at: at,
    targets: [{ name: 'orders', database_id: 8, registration_key: runtime }] })
  expect(screen.getByText(/resume recorded/i)).toBeVisible()
})

it('refuses a fleet release with no inventory even if the fleet stop is active', () => {
  renderStop({ selectedDB: 'all', fleetStop: fleet, databases: [] })
  expect(resume()).toBeNull()
  expect(screen.queryByTestId('header-emergency-stop')).toBeNull()
  expect(fetch).not.toHaveBeenCalled()
})

it('identifies running members when a partial release leaves the fleet stop active', () => {
  const { update } = renderStop({ selectedDB: 'all', fleetStop: fleet })
  const badge = screen.getByTestId('emergency-stop-badge')
  expect(badge).toHaveTextContent('1 of 2 databases stopped')
  expect(badge).toHaveTextContent(/new databases.*lead/i)
  expect(badge).not.toHaveTextContent(/fleet stopped by/i)
  update({ selectedDB: 'logs' })
  expect(badge).toHaveTextContent(/changes may run on logs/i)
  expect(resume()).toBeNull()
  update({ selectedDB: 'orders' })
  expect(badge).toHaveTextContent(/changes stopped on orders/i)
  expect(resume()).toBeNull()
  update({ databases: [orders, logs] })
  expect(badge).toHaveTextContent('0 of 2 databases stopped')
  expect(resume()).toHaveTextContent(/future databases/i)
  expect(fetch).not.toHaveBeenCalled()
})
