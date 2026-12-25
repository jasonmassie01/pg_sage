import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { DatabaseForm } from './DatabaseForm'
import { DatabaseRow } from './DatabaseRow'
import { DatabaseTable } from './DatabaseTable'

const stamp = '2026-12-21T11:32:12.345678Z'
const unsafe = {
  name: 'all', id: 42, id_text: '42', updated_at: stamp, tier: 'full',
  alias_error: 'Choose a different alias.', database_name: '..',
  host: 'orders.invalid', enabled: true, username: 'dbreader',
}
const fixed = { ...unsafe, name: 'orders', alias_error: undefined, enabled: false,
  updated_at: '2026-12-21T11:39:00.000001Z' }

afterEach(() => vi.restoreAllMocks())

it('keeps a quarantined registration out of fleet actions', () => {
  const edit = vi.fn()
  render(<table><tbody><DatabaseRow db={unsafe} onEdit={edit} columns={14} /></tbody></table>)
  expect(screen.getByText(/choose a different alias/i)).toBeInTheDocument()
  expect(screen.queryByRole('link')).toBeNull()
  expect(screen.queryByRole('checkbox')).toBeNull()
  expect(screen.getAllByRole('button')).toHaveLength(1)
  fireEvent.click(screen.getByRole('button', { name: /rename/i }))
  expect(edit).toHaveBeenCalledWith(unsafe)
})

function showRepair(db = unsafe) {
  const close = vi.fn()
  const error = vi.fn()
  render(<DatabaseForm db={db} onClose={close} onError={error} />)
  return { close, error }
}

function choose(name) {
  fireEvent.change(screen.getByLabelText(/new.*name/i), { target: { value: name } })
  return screen.getByRole('button', { name: /rename and keep offline/i })
}

it('sends the exact seen revision and no target, credentials or policy', async () => {
  const send = vi.spyOn(globalThis, 'fetch').mockResolvedValue({
    ok: true, status: 200, json: async () => fixed,
  })
  const { close, error } = showRepair()
  expect(screen.queryByTestId('db-password')).toBeNull()
  expect(screen.getByText(/orders.invalid/)).toHaveTextContent('..')
  for (const name of ['', 'all', '.', '..', 'orders app', 'a'.repeat(64)]) {
    expect(choose(name)).toBeDisabled()
  }
  expect(choose('ALL')).toBeEnabled()
  fireEvent.click(choose('orders'))
  await waitFor(() => expect(close).toHaveBeenCalledTimes(1))
  expect(send).toHaveBeenCalledTimes(1)
  const [url, options] = send.mock.calls[0]
  expect(url).toBe('/api/v1/databases/managed/42')
  expect(options.method).toBe('PUT')
  expect(JSON.parse(options.body)).toEqual({
    alias_repair: { previous_name: 'all', updated_at: stamp, name: 'orders', keep_offline: true },
  })
  expect(error).not.toHaveBeenCalled()
})

it.each([
  ['newer record', 409, { error: 'Registration changed. Refresh before renaming.' }],
  ['wrong id', 200, { ...fixed, id: 43 }],
  ['wrong target', 200, { ...fixed, database_name: 'other' }],
  ['still enabled', 200, { ...fixed, enabled: true }],
  ['same revision', 200, { ...fixed, updated_at: stamp }],
  ['empty', 200, null],
])('keeps the repair open for an unconfirmed save (%s)', async (_, status, data) => {
  vi.spyOn(globalThis, 'fetch').mockResolvedValue({
    ok: status === 200, status, json: async () => data,
  })
  const { close, error } = showRepair()
  fireEvent.click(choose('orders'))
  await waitFor(() => expect(error).toHaveBeenCalledWith(expect.stringMatching(/refresh/i)))
  expect(close).not.toHaveBeenCalled()
  expect(choose('billing')).toBeDisabled()
})

it('does not submit a stale or mismatched registration', () => {
  const send = vi.spyOn(globalThis, 'fetch')
  showRepair({ ...unsafe, id_text: '43' })
  expect(screen.getByText(/refresh/i)).toBeInTheDocument()
  expect(screen.queryByRole('button', { name: /rename and keep offline/i })).toBeNull()
  expect(send).not.toHaveBeenCalled()
})

it('reserves selectors only for the alias, leaving the target untouched', () => {
  render(<DatabaseForm db={fixed} onClose={vi.fn()} onError={vi.fn()} />)
  const field = screen.getByTestId('db-name')
  const save = screen.getByTestId('db-save-button')
  for (const name of ['all', '.', '..']) {
    fireEvent.change(field, { target: { value: name } })
    expect(save).toBeDisabled()
    expect(screen.getByText(/reserved/i)).toBeInTheDocument()
    expect(screen.getByTestId('db-database')).toHaveValue('..')
  }
  fireEvent.change(field, { target: { value: 'orders.eu-1' } })
  expect(save).toBeEnabled()
})

it('keeps an interrupted rename locked until a fresh read', async () => {
  const send = vi.spyOn(globalThis, 'fetch').mockRejectedValue(new TypeError('offline'))
  const { close, error } = showRepair()
  fireEvent.click(choose('orders'))
  await waitFor(() => expect(error).toHaveBeenCalledWith(expect.stringMatching(/refresh/i)))
  expect(close).not.toHaveBeenCalled()
  expect(choose('orders')).toBeDisabled()
  expect(send).toHaveBeenCalledTimes(1)
})

it('omits invalid aliases from select all and bulk tests when runtime reads fail', async () => {
  const posts = []
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (url, init) => {
    if (init?.method === 'POST') {
      posts.push(url)
      return { ok: true, status: 200, json: async () => ({ status: 'ok' }) }
    }
    return { ok: false, status: 502, statusText: 'Bad Gateway', text: async () => '' }
  })
  const other = { ...fixed, enabled: true, name: 'billing', id: 43, id_text: '43' }
  render(<DatabaseTable databases={[unsafe, other]} runtimeKnown={false}
    onEdit={vi.fn()} onDelete={vi.fn()} onError={vi.fn()} />)
  await screen.findByTestId('db-list-error')
  fireEvent.click(screen.getByTestId('db-select-all'))
  expect(screen.getByTestId('db-bulk-count')).toHaveTextContent('1 selected')
  fireEvent.click(screen.getByTestId('db-bulk-test'))
  expect(await screen.findByText('test: connected')).toBeInTheDocument()
  expect(posts).toEqual(['/api/v1/databases/managed/43/test'])
})
