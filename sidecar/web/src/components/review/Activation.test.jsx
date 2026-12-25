import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ReviewPage } from '../../pages/ReviewPage'
import { gradePayload } from '../../test/reviewFixtures'
import { formatTime } from '../../lib/time'

const mock = vi.hoisted(() => ({ useAPI: vi.fn() }))
vi.mock('../../hooks/useAPI', () => ({ useAPI: (...args) => mock.useAPI(...args) }))

const db = 'orders & stock'
const when = '2026-12-20T13:00:00Z'
const active = {
  mode: 'report', state: 'ready', can_request: true, model_pass: 'off',
  interval_hours: 24, schedule_days: 7, discovery_enabled: true,
  model_possible: false, hash_identifiers: true, fleet_triage_possible: false,
  model_runs: 1, max_tokens: 100000, max_steps: 12, max_seconds: 300, max_tool_calls: 20,
  clone_experiments: false,
  coverage: { hours: 268, required_hours: 269, window_hours: 336, ready: false },
}
const role = (name = 'admin', database = db) =>
  <ReviewPage route="/review" database={database} user={{ role: name }} />
const start = () => screen.queryByRole('button', { name: 'Request first investigation' })
const confirm = () => within(screen.getByRole('dialog'))
  .getByRole('button', { name: 'Queue review' })
const panel = () => screen.getByRole('region', { name: 'Senior DBA' })
const refresh = vi.fn()
function serve(patch, extra) {
  const data = gradePayload({ latest: null, viewed_at: when, activation: { ...active, ...patch },
    ...extra })
  mock.useAPI.mockReturnValue({ data, updatedAt: 1, refetch: refresh })
}
const response = (status, body) => ({
  ok: status === 202, status, text: async () => JSON.stringify(body),
})

beforeEach(() => {
  refresh.mockClear()
  vi.stubGlobal('fetch', vi.fn())
  serve({})
})
afterEach(() => vi.unstubAllGlobals())

it('says when grades do not start an investigation and offers a conservative configuration', () => {
  serve({ mode: 'grade_only', state: 'disabled', can_request: false })
  render(role())
  expect(panel()).toHaveTextContent(/grades only/i)
  expect(panel()).toHaveTextContent(/restart/i)
  expect(panel()).toHaveTextContent(/all databases/i)
  expect(panel()).toHaveTextContent(/disables new draft changes and clone experiments/i)
  expect(panel()).toHaveTextContent('proposals_enabled: false')
  expect(panel()).toHaveTextContent('clone_experiments: false')
  expect(panel()).toHaveTextContent('model_pass: "off"')
  expect(start()).toBeNull()
  expect(screen.queryByText('First grade runs after the first look.')).toBeNull()
  expect(fetch).not.toHaveBeenCalled()
})

it.each(['operator', 'viewer', ''])('keeps scheduling with administrators for %s', name => {
  render(role(name))
  expect(panel()).toHaveTextContent(/administrator/i)
  expect(panel()).toHaveTextContent('268 of 269')
  expect(start()).toBeNull()
  expect(fetch).not.toHaveBeenCalled()
})

it.each([
  { state: 'queued', not_before: when }, { state: 'running' }, { state: 'waiting_grade' },
  { state: 'unavailable' }, { state: 'stopped' }, { mode: 'off', state: 'disabled' },
  { can_request: false }, { state: 'ready', mode: 'unknown' }, { interval_hours: 0 },
  { state: 'reviewed' }, { state: 'alien' }, { mode: 'grade_only' }, { can_request: 'yes' },
])('does not offer scheduling when ambiguous, active, disabled or stale %#', patch => {
  serve(patch)
  render(role())
  expect(start()).toBeNull()
  expect(panel()).toHaveTextContent(/Senior DBA/i)
  if (patch.state === 'queued') {
    expect(panel()).toHaveTextContent(formatTime(when))
    expect(panel()).toHaveTextContent(/earliest/i)
  }
  expect(fetch).not.toHaveBeenCalled()
})

it('requires consent after explaining model and clone costs, proposal authority and scope', () => {
  serve({ mode: 'approval', model_pass: 'auto', model_possible: true, hash_identifiers: false,
    clone_experiments: true, fleet_triage_possible: true })
  render(role())
  fireEvent.click(start())
  const modal = screen.getByRole('dialog')
  expect(modal).toHaveTextContent(db)
  expect(modal).toHaveTextContent('100,000')
  expect(modal).toHaveTextContent(/identifier/i)
  expect(modal).toHaveTextContent(/charges/i)
  expect(modal).toHaveTextContent(/clone/i)
  expect(modal).toHaveTextContent(/separate approval/i)
  expect(modal).toHaveTextContent(/24 hours/i)
  fireEvent.click(within(modal).getByRole('button', { name: 'Cancel' }))
  expect(fetch).not.toHaveBeenCalled()
})

it.each([true, false])('posts once and rereads when created=%s', async created => {
  let finish
  fetch.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
  render(role())
  fireEvent.click(start())
  fireEvent.click(confirm())
  await waitFor(() => expect(fetch).toHaveBeenCalledOnce())
  expect(start()).toBeDisabled()
  expect(fetch).toHaveBeenCalledWith('/api/v1/databases/orders%20%26%20stock/review/first',
    { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}',
      credentials: 'include' })
  await act(async () => finish(response(202, { state: 'queued', created })))
  expect(panel()).toHaveTextContent(created ? /request queued/i : /already queued/i)
  expect(refresh).toHaveBeenCalledOnce()
  expect(start()).toBeDisabled()
})

it.each([[409, { error: 'Review stopped' }], [202, {}], [503, { error: 'Scheduler offline' }]])(
  'does not claim a missing or invalid receipt on %s', async (status, body) => {
    fetch.mockResolvedValue(response(status, body))
    render(role())
    fireEvent.click(start())
    fireEvent.click(confirm())
    const alert = await within(panel()).findByRole('alert')
    expect(alert).toHaveTextContent(body.error || /receipt/i)
    expect(panel()).not.toHaveTextContent(/request queued/i)
    expect(refresh).toHaveBeenCalledOnce()
    expect(fetch).toHaveBeenCalledOnce()
  },
)

it('invalidates a stale confirmation when the active scope or cost changes', () => {
  const { rerender } = render(role())
  fireEvent.click(start())
  expect(confirm()).toBeEnabled()
  serve({ model_possible: true, model_pass: 'auto' })
  rerender(role())
  expect(screen.queryByRole('dialog')).toBeNull()
  fireEvent.click(start())
  rerender(role('admin', 'other'))
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(fetch).not.toHaveBeenCalled()
})

it('cannot refresh another database when a request settles late', async () => {
  let finish
  fetch.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
  const { rerender } = render(role())
  fireEvent.click(start())
  fireEvent.click(confirm())
  await waitFor(() => expect(fetch).toHaveBeenCalledOnce())
  rerender(role('admin', 'next'))
  await act(async () => finish(response(202, { state: 'queued', created: true })))
  expect(panel()).not.toHaveTextContent(/queued/i)
  expect(refresh).not.toHaveBeenCalled()
  expect(start()).toBeEnabled()
})

it('does not let a missing investigation masquerade as a first review', () => {
  serve({}, { investigation_error: 'Could not read investigation' })
  render(role())
  expect(screen.getByRole('alert')).toHaveTextContent(/could not read/i)
  expect(start()).toBeNull()
})

it('blocks a saved action on a stale grade even if a request was previously allowed', () => {
  const data = gradePayload({ activation: active, viewed_at: when })
  mock.useAPI.mockReturnValue({ data, updatedAt: 1, refetch: refresh, error: 'Timeout' })
  render(role())
  expect(panel()).toHaveTextContent(/refresh/i)
  expect(start()).toBeNull()
  expect(fetch).not.toHaveBeenCalled()
})

it('keeps a separate potential fleet cost visible when the investigation model is off', () => {
  serve({ fleet_triage_possible: true })
  render(role())
  fireEvent.click(start())
  const modal = screen.getByRole('dialog')
  expect(modal).toHaveTextContent(/fleet triage/i)
  expect(modal).toHaveTextContent(/model pass is off/i)
  expect(modal).not.toHaveTextContent(/free of charge/i)
})
