import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { canonicalRoute } from '../routes'
import { StatusStrip } from '../components/StatusStrip'
import { IssueReader } from './cases/IssueReader'
import { IssuesByPriority } from './cases/IssuesByPriority'

const item = {
  id: 'finding:shop:duplicate_index:index:orders.idx',
  database: 'shop', title: 'orders has two copies of the same index',
  urgency: 'tidy', effect: 'Writes need more work.', todo: 'Look at the evidence.',
  names: 'Removes idx2, keeps idx1.',
}
const billing = { name: 'billing', state: 'act_now', sentence: 'Check billing.' }
const shop = { name: 'shop', state: 'unreachable', sentence: 'Cannot reach shop.' }
const data = { home: { databases: [billing, shop] } }
afterEach(() => vi.unstubAllGlobals())

it('puts urgent work ahead of a quiet queue and names off-scope alerts separately', () => {
  const { rerender } = render(<StatusStrip data={data} database="all" />)
  expect(screen.getByRole('alert')).toHaveTextContent('Check billing.')
  rerender(<StatusStrip data={data} database="shop" />)
  expect(screen.getByRole('alert')).toHaveTextContent('Cannot reach shop.')
  expect(screen.getByRole('link', { name: /billing/ })).toHaveAttribute(
    'href', '#/issues?database=billing')
  rerender(<StatusStrip data={data} database="shop" error="Unavailable" />)
  expect(screen.queryByText('Cannot reach shop.')).toBeNull()
})

it('keeps former links and database parameters when a single issue opens', () => {
  const id = 'finding:shop:x:t:one/two'
  const link = canonicalRoute('#/issue?database=shop&id=' + encodeURIComponent(id))
  expect(link).toBe('/issues?database=shop&id=' + encodeURIComponent(id))
  expect(canonicalRoute('/permission?database=shop')).toBe('/autonomy?database=shop')
  expect(canonicalRoute('/cases?database=shop&finding=1')).toBe('/issues?database=shop&finding=1')
})

it('does not load or select an issue on an unspecified target', () => {
  const mock = vi.fn()
  vi.stubGlobal('fetch', mock)
  render(<IssueReader database="all" id={item.id} />)
  expect(screen.getByText(/Choose one database/)).toBeVisible()
  expect(mock).not.toHaveBeenCalled()
})

it('rejects a response for another target or identity', async () => {
  const mock = vi.fn(async () => Response.json({
    card: { ...item, database: 'billing' }, details: { id: item.id },
  }))
  vi.stubGlobal('fetch', mock)
  render(<IssueReader database="shop" id={item.id} />)
  expect(await screen.findByRole('alert')).toHaveTextContent('does not match')
  expect(screen.queryByText(item.title)).toBeNull()
})

it('shows the exact name and links to the evidence without inventing write rights', async () => {
  const mock = vi.fn(async () => Response.json({
    card: item, details: { id: item.id, database_name: 'shop', state: 'open' },
    agent_text: 'shop · orders',
  }))
  vi.stubGlobal('fetch', mock)
  render(<IssueReader database="shop" id={item.id} />)
  expect(await screen.findByText(item.names)).toBeVisible()
  expect(screen.getByRole('link', { name: /Open evidence/ })).toHaveAttribute(
    'href', '#/issues?database=shop&case=' + encodeURIComponent(item.id))
  expect(screen.queryByRole('button', { name: /approve/i })).toBeNull()
  expect(mock).toHaveBeenCalledTimes(1)
})

it('folds related issues, separates targets and uses literal text in searches', async () => {
  const issues = Array.from({ length: 8 }, (_, n) => ({ ...item, id: item.id + n }))
  const mock = vi.fn(async () => Response.json({ total: 8, issues }))
  vi.stubGlobal('fetch', mock)
  render(<IssuesByPriority database="shop" />)
  expect(await screen.findByText(/8 related issues/)).toBeVisible()
  expect(mock).toHaveBeenCalledTimes(1)
  fireEvent.change(screen.getByLabelText('Search issues'), { target: { value: "a%'b" } })
  fireEvent.click(screen.getByRole('button', { name: 'Search' }))
  await waitFor(() => expect(mock).toHaveBeenCalledTimes(2))
  const query = new URL(mock.mock.calls[1][0], 'https://test.invalid').searchParams
  expect(query.get('q')).toBe("a%'b")
  expect(query.get('database')).toBe('shop')
})

const request = {
  id: 'queue:19', type: 'analyze', status: 'pending', proposed_at: '2026-12-10T12:00:00Z',
}
const change = {
  id: 'log:19', type: 'create_index', status: 'success', verification_status: 'failed',
  proposed_at: '2026-12-11T12:00:00Z',
}

async function openHistory(actions, role = 'operator', extra = {}) {
  const details = { id: item.id, database_name: 'shop', source_type: 'finding', actions, ...extra }
  const fetch = vi.fn(async () => Response.json({ card: item, details }))
  vi.stubGlobal('fetch', fetch)
  render(<IssueReader database="shop" id={item.id} user={{ role }} />)
  expect(await screen.findByText(item.title)).toBeVisible()
  expect(fetch).toHaveBeenCalledTimes(1)
  const path = '/api/v1/issue?database=shop&id=' + encodeURIComponent(item.id)
  expect(fetch.mock.calls[0][0]).toBe(path)
}

it('shows the newest change even after five requests in the issue response', async () => {
  const requests = Array.from({ length: 5 }, (_, i) => ({ ...request, id: 'queue:' + (19 + i) }))
  await openHistory([...requests, change])
  expect(screen.getByRole('heading', { name: 'What happened before' })).toBeVisible()
  const rows = screen.getAllByRole('listitem')
  expect(rows[0]).toHaveTextContent('Verification failed')
  expect(rows[0]).toHaveTextContent('Add an index')
  expect(screen.getByRole('link', { name: 'Open change 19' })).toHaveAttribute(
    'href', '#/changes?action=19&database=shop')
  expect(screen.getByRole('link', { name: 'Review request 19' })).toHaveAttribute(
    'href', '#/changes?tab=pending&queue=19&database=shop')
  expect(screen.getByRole('link', { name: 'Issue history' })).toHaveAttribute(
    'href', '#/changes?case=' + encodeURIComponent(item.id) + '&database=shop&tab=executed')
  fireEvent.click(screen.getByRole('button', { name: 'Show 3 older records' }))
  expect(screen.getAllByRole('listitem')).toHaveLength(6)
})

it('retains attempts and a partial read warning without showing server errors', async () => {
  const refusal = { ...request, status: 'failed', attempt_count: 2, blocked_reason: 'private' }
  await openHistory([refusal, change], 'viewer', { actions_unavailable: true })
  expect(screen.getByRole('status')).toHaveTextContent(/some action history could not be read/i)
  expect(screen.getByText('Verification failed')).toBeVisible()
  expect(screen.getByText('2 attempts')).toBeVisible()
  expect(screen.queryByText(/private/)).toBeNull()
  expect(screen.queryByText(/No linked changes/)).toBeNull()
})

it('keeps request links off a viewer’s issue and rejects malformed log IDs', async () => {
  await openHistory([request, { ...change, id: 'log:10&database=other' }], 'viewer')
  expect(screen.getByText('Awaiting review')).toBeVisible()
  expect(screen.queryByRole('link', { name: /review request|open change/i })).toBeNull()
})

it('keeps an unreadable history distinct from an empty history', async () => {
  await openHistory(null, 'operator', { actions_unavailable: true })
  expect(screen.getByRole('status')).toHaveTextContent(/some action history could not be read/i)
  expect(screen.queryByText(/No linked changes/)).toBeNull()
})

it('names the lack of prior records when the history read succeeded', async () => {
  await openHistory([])
  expect(screen.getByText(/No linked changes or requests/)).toBeVisible()
  expect(screen.queryByText(/could not be read/)).toBeNull()
})
