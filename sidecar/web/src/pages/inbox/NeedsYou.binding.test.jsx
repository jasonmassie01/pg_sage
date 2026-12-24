import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { NeedsYou } from './NeedsYou'

// Real components, dialogs, keys, request encoding and transitions. The HTTP boundary is
// simulated to exercise mismatched and delayed replies that a single lab cannot synthesize.
const hooks = vi.hoisted(() => ({
  read: vi.fn(), toast: { success: vi.fn(), error: vi.fn() },
}))
vi.mock('../../hooks/useAPI', () => ({ useAPI: hooks.read }))
vi.mock('../../components/Toast', () => ({ useToast: () => hooks.toast }))

const item = (id, patch = {}) => ({
  id: String(id), database: 'orders', title: 'Review table ' + id, class: 'analyze_table',
  kind: 'change_approval', risk: 'safe', actionable: true, created_at: '2026-11-10T15:00:00Z',
  source: 'sage.action_queue', href: '#/actions?tab=pending&queue=' + id, ...patch,
})
const card = (id, patch = {}) => ({
  queue_id: id, database: 'orders', title: 'Analyze table ' + id,
  card_hash: 'hash-' + id, risk: { tier: 'safe' }, sql: 'ANALYZE public.t' + id,
  action_type: 'analyze_table', status: 'pending', expires_at: '2099-01-01T00:00:00Z', ...patch,
})
const reply = data => new Response(JSON.stringify(data), { status: 200 })
const list = (items = [item(1)]) => <NeedsYou items={items} onDecided={vi.fn()} />
const box = id => screen.getByTestId('bulk-select-orders-' + id)
const open = () => fireEvent.click(screen.getByTestId('bulk-approve-button'))
const approve = () => screen.queryByTestId('bulk-approve-dialog-confirm')
const visible = () => screen.queryByRole('dialog')
const review = () => fireEvent.click(screen.getByRole('button', { name: 'Review' }))
const posts = () => fetch.mock.calls.filter(([, init]) => init?.method === 'POST')
const good = { card: card(1), eligible: true }

beforeEach(() => {
  hooks.read.mockReset().mockReturnValue({ data: good, loading: false })
  hooks.toast.success.mockClear()
  hooks.toast.error.mockClear()
  vi.stubGlobal('fetch', vi.fn(async () => reply(good)))
})
afterEach(() => vi.unstubAllGlobals())

const mismatches = [
  ['another database', { database: 'billing' }],
  ['another local ID', { queue_id: 9 }],
  ['empty queue', { queue_id: 0 }],
  ['wrong type', { queue_id: [1] }],
  ['missing hash', { card_hash: undefined }],
  ['blank hash', { card_hash: '  ' }],
  ['invalid hash', { card_hash: 1 }],
  ['missing status', { status: undefined }],
  ['already scheduled', { status: 'scheduled' }],
  ['execution started', { status: 'executing' }],
  ['unsupported risk', { risk: { tier: 'maybe' } }],
  ['missing risk', { risk: null }],
]

it.each(mismatches)('withholds inline card for %s', async (_, patch) => {
  hooks.read.mockReturnValue({ data: { ...good, card: card(1, patch) } })
  render(list())
  review()
  expect(screen.queryByText('ANALYZE public.t1')).toBeNull()
  expect(screen.queryByTestId('approval-actions')).toBeNull()
  expect(screen.getByRole('alert')).toHaveTextContent(/refresh/i)
  await userEvent.setup().keyboard('a')
  expect(visible()).toBeNull()
  expect(posts()).toHaveLength(0)
})

it.each([undefined, null, 0, 'false', {}, []])(
  'rejects a missing or mis-typed readiness signal %j', eligible => {
    hooks.read.mockReturnValue({ data: { ...good, eligible } })
    render(list())
    review()
    expect(screen.queryByTestId('approval-approve')).toBeNull()
    expect(screen.getByRole('alert')).toHaveTextContent(/eligib|readiness/i)
    expect(posts()).toHaveLength(0)
  },
)

it('only allows an explicit maintenance hold to schedule', async () => {
  hooks.read.mockReturnValue({ data: { ...good, eligible: false,
    policy_detail: { window_only: true } } })
  fetch.mockResolvedValue(reply({ status: 'scheduled', executed: false }))
  render(list())
  review()
  const button = screen.getByRole('button', { name: 'Approve for the next window' })
  expect(button).toBeEnabled()
  await act(async () => fireEvent.click(button))
  expect(posts()).toHaveLength(1)
  const [[url, opts]] = posts()
  expect(url).toBe('/api/v1/approvals/1/approve?database=orders')
  expect(JSON.parse(opts.body)).toEqual({ card_hash: 'hash-1' })
  expect(hooks.toast.success).toHaveBeenCalledWith(expect.stringMatching(/scheduled/i))
})

it('a new hold removes an open keyboard confirmation for the same request', async () => {
  const user = userEvent.setup()
  const view = render(list())
  await user.keyboard('a')
  expect(visible()).toHaveTextContent('ANALYZE public.t1')
  hooks.read.mockReturnValue({ data: { ...good, eligible: false,
    policy_detail: { window_only: 'true' }, defer_reason: 'policy_blocked' } })
  view.rerender(list())
  expect(visible()).toBeNull()
  expect(screen.getByTestId('approval-approve')).toBeDisabled()
  await user.keyboard('a')
  expect(visible()).toBeNull()
  expect(posts()).toHaveLength(0)
})

it('withdraws a displayed inline decision on loss of responsibility or stale data', async () => {
  const user = userEvent.setup()
  const view = render(list())
  await user.keyboard('a')
  expect(visible()).toHaveTextContent('Analyze table 1')
  hooks.read.mockReturnValue({ data: good, stale: true })
  view.rerender(list())
  expect(visible()).toBeNull()
  expect(screen.queryByTestId('approval-actions')).toBeNull()
  hooks.read.mockReturnValue({ data: good })
  view.rerender(list([item(1, { actionable: false })]))
  await user.keyboard('a')
  expect(screen.queryByTestId('approval-actions')).toBeNull()
  expect(visible()).toBeNull()
  expect(posts()).toHaveLength(0)
})

it('does not resolve a rounded bigint or malformed request to a usable approval', () => {
  const id = '9007199254740993'
  hooks.read.mockReturnValue({ data: { ...good, card: card(Number(id)) } })
  render(list([item(id)]))
  const button = screen.queryByRole('button', { name: 'Review' })
  if (button) fireEvent.click(button)
  expect(screen.queryByTestId('approval-actions')).toBeNull()
  expect(posts()).toHaveLength(0)
})

it('permits the last safely represented queue ID', async () => {
  const id = Number.MAX_SAFE_INTEGER
  hooks.read.mockReturnValue({ data: { ...good, card: card(id) } })
  render(list([item(id)]))
  review()
  await act(async () => fireEvent.click(screen.getByTestId('approval-approve')))
  expect(posts()[0][0]).toBe('/api/v1/approvals/9007199254740991/approve?database=orders')
  expect(JSON.parse(posts()[0][1].body)).toEqual({ card_hash: 'hash-' + id })
})

it.each(mismatches)('excludes %s in bulk and disallows empty submission', async (_, patch) => {
  fetch.mockResolvedValue(reply({ ...good, card: card(1, patch) }))
  render(list())
  fireEvent.click(box(1))
  await act(async () => open())
  expect(visible()).toHaveTextContent(/left out|cannot approve|no .*approve/i)
  expect(within(visible()).queryByTestId('bulk-approve-item')).toBeNull()
  expect(approve()).toBeDisabled()
  expect(visible()).not.toHaveTextContent('ANALYZE public.t1')
  expect(posts()).toHaveLength(0)
})

it('keeps only verified and eligible requests in a mixed selection', async () => {
  const batch = [item(1), item(2), item(3), item(4)]
  fetch.mockImplementation(async (url, init) => {
    if (init?.method === 'POST') {
      return reply({ results: [{ id: 4, database: 'orders', status: 'approved' }], approved: 1 })
    }
    const id = Number(url.match(/approvals\/(\d+)/)[1])
    if (id === 1) throw new Error('connection interrupted')
    if (id === 2) return reply({ card: card(id), eligible: false, defer_reason: 'denied' })
    if (id === 3) return reply({ card: card(id) })
    return reply({ card: card(id), eligible: true })
  })
  render(list(batch))
  for (const i of [1, 2, 3, 4]) fireEvent.click(box(i))
  await act(async () => open())
  expect(within(visible()).getAllByTestId('bulk-approve-item')).toHaveLength(1)
  expect(visible()).toHaveTextContent('ANALYZE public.t4')
  expect(visible()).toHaveTextContent(/connection interrupted/i)
  expect(within(visible()).getAllByTestId('bulk-approve-skipped')).toHaveLength(3)
  await act(async () => fireEvent.click(approve()))
  expect(JSON.parse(posts()[0][1].body)).toEqual({
    items: [{ id: 4, database: 'orders', card_hash: 'hash-4' }],
  })
  expect(box(4)).not.toBeChecked()
  expect(box(3)).toBeChecked()
})

it('cancels an outdated load without reviving it on a delayed reply', async () => {
  const later = Promise.withResolvers()
  fetch.mockReturnValueOnce(later.promise)
  const view = render(list([item(1), item(2)]))
  fireEvent.click(box(1))
  open()
  expect(visible()).toHaveTextContent(/reading/i)
  view.rerender(list([item(2)]))
  expect(visible()).toBeNull()
  fireEvent.click(box(2))
  fetch.mockResolvedValue(reply({ ...good, card: card(2) }))
  await act(async () => open())
  expect(visible()).toHaveTextContent('ANALYZE public.t2')
  await act(async () => later.resolve(reply(good)))
  expect(visible()).not.toHaveTextContent('ANALYZE public.t1')
  expect(visible()).toHaveTextContent('ANALYZE public.t2')
  view.rerender(list([item(1), item(2)]))
  expect(box(1)).not.toBeChecked()
  expect(posts()).toHaveLength(0)
})

it('can close a slow read, review again and ignore the late first reply', async () => {
  const first = Promise.withResolvers()
  fetch.mockReturnValueOnce(first.promise)
  render(list())
  fireEvent.click(box(1))
  open()
  expect(approve()).toBeDisabled()
  await userEvent.setup().keyboard('{Escape}')
  expect(visible()).toBeNull()
  const newer = card(1, { sql: 'ANALYZE public.current', card_hash: 'current' })
  fetch.mockResolvedValue(reply({ ...good, card: newer }))
  await act(async () => open())
  await act(async () => first.resolve(reply(good)))
  await waitFor(() => expect(visible()).toHaveTextContent('ANALYZE public.current'))
  expect(visible()).not.toHaveTextContent('ANALYZE public.t1')
  expect(posts()).toHaveLength(0)
})

it('does not revive a selection when the operator loses and regains a decision', async () => {
  const view = render(list())
  fireEvent.click(box(1))
  await act(async () => open())
  expect(visible()).toHaveTextContent('orders')
  view.rerender(list([item(1, { actionable: false })]))
  expect(visible()).toBeNull()
  view.rerender(list())
  expect(box(1)).not.toBeChecked()
  expect(posts()).toHaveLength(0)
})

it('labels maintenance scheduling before and after POST', async () => {
  fetch.mockImplementation(async (_, init) => init?.method === 'POST'
    ? reply({ scheduled: 1, results: [{ id: 1, database: 'orders', status: 'scheduled' }] })
    : reply({ ...good, eligible: false, policy_detail: { window_only: true } }))
  render(list())
  fireEvent.click(box(1))
  await act(async () => open())
  expect(visible()).toHaveTextContent(/maintenance window/i)
  expect(approve()).toHaveTextContent(/schedul/i)
  await act(async () => fireEvent.click(approve()))
  expect(hooks.toast.success).toHaveBeenCalledWith('1 scheduled')
  expect(posts()).toHaveLength(1)
})

it('never replays an unused shortcut after closing and reopening a bad card', async () => {
  hooks.read.mockReturnValue({ data: { card: null } })
  render(list())
  await userEvent.setup().keyboard('a')
  expect(screen.getByRole('alert')).toHaveTextContent(/refresh/i)
  fireEvent.click(screen.getByRole('button', { name: 'Hide review' }))
  hooks.read.mockReturnValue({ data: good })
  review()
  expect(visible()).toBeNull()
  expect(screen.getByTestId('approval-approve')).toBeEnabled()
  expect(posts()).toHaveLength(0)
})
