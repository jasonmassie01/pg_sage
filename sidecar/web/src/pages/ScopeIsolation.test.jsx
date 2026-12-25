import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { hideTab, resetVisibility } from '../test/visibility'
import { AgentGrants } from './agents/AgentGrants'
import { coder, operator, pendingRequest, response, stubAPI } from './agents/testStub'
import { DatabasesPage } from './DatabasesPage'
import { DatabaseForm } from './databases/DatabaseForm'
import { FactsPage } from './FactsPage'
import { LogTab } from './notifications/LogTab'

const el = id => screen.getByTestId(id)
const edit = (id, value) => fireEvent.change(el(id), { target: { value } })
const first = { id: 1, name: 'alpha', host: 'a.example', port: 5432,
  database_name: 'events', username: 'observer' }

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  resetVisibility()
})

it('removes old decisions before the next database replies', async () => {
  const held = Promise.withResolvers()
  stubAPI({ [`GET /api/v1/agents/${coder.id}/grant-requests`]: ({ url }) =>
    url.searchParams.get('database') === 'shop'
      ? response(200, { items: [{ ...pendingRequest, request_hash: 'a'.repeat(64) }] })
      : held.promise })
  render(<AgentGrants agent={coder} databases={['shop', 'billing']} />)
  expect(await screen.findByTestId('agent-request-approve-12')).toBeEnabled()
  edit('agent-grants-database', 'billing')
  expect(screen.queryByTestId('agent-request-12')).toBeNull()
  expect(screen.queryByTestId('agent-grant-revoke-31')).toBeNull()
  await act(async () => held.resolve(response(200, { items: [] })))
  expect(screen.getByText('No requests on this database.')).toBeVisible()
})

it('does not offer approval when the server omits the review hash', async () => {
  stubAPI({ [`GET /api/v1/agents/${coder.id}/grant-requests`]: () =>
    response(200, { items: [{ ...pendingRequest, request_hash: undefined }] }) })
  render(<AgentGrants agent={coder} databases={['shop']} />)
  expect(await screen.findByTestId('agent-request-approve-12')).toBeDisabled()
  expect(el('agent-request-deny-12')).toBeDisabled()
})

it('starts over on another registration and submits the original target', async () => {
  const fetch = vi.fn(async () => Response.json({ id: 2, name: 'beta' }))
  vi.stubGlobal('fetch', fetch)
  const form = db => <DatabaseForm db={db} onClose={vi.fn()} onError={vi.fn()} />
  const { rerender } = render(form(first))
  edit('db-host', 'edited.example')
  const beta = { ...first, id: 2, name: 'beta', host: 'b.example' }
  rerender(form(beta))
  expect(el('db-host')).toHaveValue('b.example')
  edit('db-host', 'new.example')
  fireEvent.submit(el('db-form'))
  expect(fetch).not.toHaveBeenCalled()
  edit('db-password', 'replacement')
  fireEvent.submit(el('db-form'))
  await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1))
  const [url, init] = fetch.mock.calls[0]
  expect(url).toBe('/api/v1/databases/managed/2')
  expect(JSON.parse(init.body)).toMatchObject({ host: 'new.example', password: 'replacement',
    was: { name: 'beta', host: 'b.example', port: 5432,
      database_name: 'events', username: 'observer' } })
})

it('discards a late connection test and clears success on the next edit', async () => {
  const held = Promise.withResolvers()
  const success = () => Response.json({ status: 'ok', pg_version: '17' })
  vi.stubGlobal('fetch', vi.fn(async () => success()).mockReturnValueOnce(held.promise))
  render(<DatabaseForm db={first} onClose={vi.fn()} onError={vi.fn()} />)
  fireEvent.click(el('db-test-connection'))
  edit('db-host', 'new.example')
  await act(async () => held.resolve(success()))
  expect(screen.queryByText('Connected - 17')).toBeNull()
  expect(el('db-test-connection')).toBeDisabled()
  edit('db-password', 'replacement')
  fireEvent.click(el('db-test-connection'))
  expect(await screen.findByText('Connected - 17')).toBeVisible()
  edit('db-port', '5433')
  expect(el('db-password')).toHaveValue('')
  expect(el('db-test-connection')).toBeDisabled()
  expect(screen.queryByText('Connected - 17')).toBeNull()
})

it('clears a typed brief and fact on database change', async () => {
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ facts: [], suggestion: 'none' })))
  const page = database => <FactsPage database={database} user={operator} />
  const { rerender } = render(page('shop'))
  fireEvent.change(await screen.findByPlaceholderText('Payments team'),
    { target: { value: 'Store' } })
  edit('declare-subject', 'public.orders')
  rerender(page('billing'))
  expect(await screen.findByPlaceholderText('Payments team')).toHaveValue('')
  expect(el('declare-subject')).toHaveValue('')
  expect(el('brief-save')).toHaveTextContent('Save for billing')
  expect(el('declare-submit')).toHaveTextContent('Save for billing')
})

it('drops a late notification log and pauses polling when hidden', async () => {
  vi.useFakeTimers()
  const held = Promise.withResolvers()
  const log = event => Response.json({ log: [{ id: 1, event }] })
  const fetch = vi.fn(async () => log('billing event')).mockReturnValueOnce(held.promise)
  vi.stubGlobal('fetch', fetch)
  const { rerender } = render(<LogTab database="shop" />)
  rerender(<LogTab database="billing" />)
  await act(async () => { await vi.advanceTimersByTimeAsync(0) })
  expect(screen.getByText('billing event')).toBeVisible()
  await act(async () => held.resolve(log('shop event')))
  expect(screen.queryByText('shop event')).toBeNull()
  act(() => hideTab())
  await act(async () => { await vi.advanceTimersByTimeAsync(60_000) })
  expect(fetch).toHaveBeenCalledTimes(2)
})

it('opens the fleet editor in a dialog, with failures next to its inputs', async () => {
  vi.stubGlobal('fetch', vi.fn(async (url, init) => {
    if (init?.method === 'POST') return Response.json({ error: 'Check the host' }, { status: 400 })
    return Response.json(url === '/api/v1/config/global' ? {} : { databases: [] })
  }))
  render(<DatabasesPage />)
  fireEvent.click(await screen.findByTestId('add-database-button'))
  const dialog = screen.getByRole('dialog', { name: 'Add Database' })
  expect(dialog).toContainElement(el('db-form'))
  fireEvent.submit(el('db-form'))
  expect(dialog).toContainElement(await screen.findByText('Check the host'))
  await act(async () => { fireEvent.click(el('db-cancel-button')) })
  expect(screen.queryByRole('dialog')).toBeNull()
})
