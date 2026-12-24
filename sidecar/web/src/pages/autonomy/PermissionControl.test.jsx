import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { PermissionControl, PermissionSummary } from './PermissionControl'

const row = {
  database: 'shop', registration_key: 'first', version: 3, level: 'watch',
  source: 'settings', read_only: false, executor_enabled: true,
  kinds: [{ kind: 'upkeep', text: 'Clean up a table', now: 'tell', ask: 'ask', act: 'run' }],
  always_ask: ['Delete data'],
}
const endpoint = '/api/v1/databases/shop/permission'
it('shows the current permission, registration state and handoff without offering a write', async () => {
  const mock = fakeRead({ ...row, level: 'ask', executor_enabled: false })
  render(<PermissionSummary database="shop" />)
  expect(await screen.findByText('Ask me first')).toBeVisible()
  expect(screen.getByText(/automatic work is inactive/i)).toBeVisible()
  expect(screen.getByRole('link', { name: 'Review permission for shop' }))
    .toHaveAttribute('href', '#/autonomy?database=shop')
  expect(screen.queryByRole('radio')).toBeNull()
  expect(mock).toHaveBeenCalledTimes(1)
  expect(mock.mock.calls[0][0]).toBe(endpoint)
})

it('never reports a different database permission or asks about all databases', async () => {
  const mock = fakeRead({ ...row, database: 'elsewhere' })
  const view = render(<PermissionSummary database="all" />)
  expect(mock).not.toHaveBeenCalled()
  view.rerender(<PermissionSummary database="shop" />)
  expect(await screen.findByText(/could not confirm permission/i)).toBeVisible()
  expect(screen.queryByText('Watch only')).toBeNull()
})

const saveName = 'Save permission for shop'
const admin = { role: 'admin' }

afterEach(() => vi.unstubAllGlobals())

function fakeRead(data, response) {
  const mock = vi.fn(async (_, init) => init?.method === 'PUT' ? response() : Response.json(data))
  vi.stubGlobal('fetch', mock)
  return mock
}

it('saves the exact reviewed target and confirms Ask via its receipt', async () => {
  const next = { ...row, level: 'ask', version: 4 }
  const mock = fakeRead(row, () => Response.json(next))
  const done = vi.fn()
  render(<PermissionControl database="shop" user={admin} onSaved={done} />)
  fireEvent.click(await screen.findByRole('radio', { name: /Ask me first/ }))
  expect(mock).toHaveBeenCalledTimes(1)
  fireEvent.click(screen.getByRole('button', { name: saveName }))
  await waitFor(() => expect(done).toHaveBeenCalledWith(next))
  const [url, init] = mock.mock.calls.find(([, x]) => x.method === 'PUT')
  expect(url).toBe(endpoint)
  expect(JSON.parse(init.body)).toEqual({ level: 'ask', registration_key: 'first', version: 3 })
})

it.each([
  { database: 'elsewhere' }, { registration_key: '' }, { version: 0 },
  { version: 1.2 }, { level: 'auto' }, { read_only: true }, { kinds: null },
])('never edits an invalid or read-only reply %j', async patch => {
  const mock = fakeRead({ ...row, ...patch })
  render(<PermissionControl database="shop" user={admin} />)
  await screen.findByTestId('permission-state')
  expect(screen.queryByRole('button', { name: saveName })).toBeNull()
  expect(mock).toHaveBeenCalledTimes(1)
})

it('does not write for a viewer or load permissions for fleet scope', async () => {
  const mock = fakeRead(row)
  const { rerender } = render(<PermissionControl database="all" user={admin} />)
  expect(mock).not.toHaveBeenCalled()
  rerender(<PermissionControl database="shop" user={{ role: 'viewer' }} />)
  await screen.findByTestId('permission-state')
  expect(screen.queryByRole('radio')).toBeNull()
})

it('asks for the database name before automatic work', async () => {
  const mock = fakeRead(row)
  render(<PermissionControl database="shop" user={admin} />)
  fireEvent.click(await screen.findByRole('radio', { name: /Do safe things/ }))
  fireEvent.click(screen.getByRole('button', { name: saveName }))
  expect(await screen.findByTestId('confirm-dialog-confirm')).toBeDisabled()
  fireEvent.click(screen.getByTestId('confirm-dialog-cancel'))
  expect(mock).toHaveBeenCalledTimes(1)
})

it.each([
  () => Response.json({ error: 'Changed' }, { status: 409 }),
  () => Response.json({ ...row, version: 4, database: 'other' }),
  () => Response.json({ ...row, version: 4, level: 'ask', registration_key: 'replacement' }),
  () => Response.json({ ...row, level: 'ask' }),
  () => { throw new TypeError('offline') },
])('holds an uncertain change without resubmitting', async reply => {
  const mock = fakeRead(row, reply)
  const done = vi.fn()
  render(<PermissionControl database="shop" user={admin} onSaved={done} />)
  fireEvent.click(await screen.findByRole('radio', { name: /Ask me first/ }))
  fireEvent.click(screen.getByRole('button', { name: saveName }))
  expect(await screen.findByRole('alert')).toHaveTextContent('Review')
  expect(done).not.toHaveBeenCalled()
  expect(mock.mock.calls.filter(([, init]) => init.method === 'PUT')).toHaveLength(1)
})
