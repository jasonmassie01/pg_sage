import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { DatabaseForm } from './DatabaseForm'

const db = {
  id: 2, name: 'shop', host: 'first', port: 5432, database_name: 'shop', username: 'monitor',
  action_identity: { configured: true, username: 'actor' },
}
afterEach(() => vi.unstubAllGlobals())
const input = field => screen.getByTestId('db-' + field)
const set = (field, value) => fireEvent.change(input(field), { target: { value } })

it.each([['host', 'second'], ['port', '5433']])(
  'does not reuse either password after changing %s', async (field, value) => {
    const send = vi.fn().mockResolvedValue(Response.json({ status: 'ok' }))
    vi.stubGlobal('fetch', send)
    render(<DatabaseForm db={db} onError={vi.fn()} />)
    set('password', 'original')
    set('action-password', 'original')
    set(field, value)
    expect(input('password')).toHaveValue('')
    expect(input('action-password')).toHaveValue('')
    expect(screen.getByRole('alert')).toHaveTextContent('server changed')
    fireEvent.submit(input('form'))
    expect(input('test-connection')).toBeDisabled()
    expect(input('save-button')).toBeDisabled()
    set('password', 'new-one')
    expect(input('save-button')).toBeDisabled()
    expect(send).not.toHaveBeenCalled()
    set('action-password', 'new-two')
    fireEvent.click(input('test-connection'))
    expect(await screen.findByText(/Connected - OK/)).toBeInTheDocument()
    expect(JSON.parse(send.mock.calls[0][1].body)).toMatchObject({
      password: 'new-one', action_username: 'actor', action_password: 'new-two',
    })
  })

it('requires only the matching password after changing a user', () => {
  render(<DatabaseForm db={db} onError={vi.fn()} />)
  set('action-username', 'new_actor')
  expect(input('save-button')).toBeDisabled()
  set('action-password', 'new')
  expect(input('save-button')).toBeEnabled()
  set('username', 'new_reader')
  expect(input('test-connection')).toBeDisabled()
  set('password', 'new')
  expect(input('test-connection')).toBeEnabled()
})

it.each([
  ['database', 'other', 'shop', 'database'],
  ['sslmode', 'disable', 'require', 'SSL mode'],
])('requires fresh passwords for a different %s and lets you undo the edit',
  (field, value, saved, label) => {
    const send = vi.fn()
    vi.stubGlobal('fetch', send)
    render(<DatabaseForm db={db} onError={vi.fn()} />)
    set('password', 'original')
    set('action-password', 'original')
    set(field, value)
    expect(input('password')).toHaveValue('')
    expect(input('action-password')).toHaveValue('')
    expect(screen.getByRole('alert')).toHaveTextContent(label + ' changed')
    fireEvent.submit(input('form'))
    expect(input('test-connection')).toBeDisabled()
    expect(input('save-button')).toBeDisabled()
    set('password', 'again')
    expect(input('save-button')).toBeDisabled()
    set('action-password', 'actor-again')
    expect(input('save-button')).toBeEnabled()
    set(field, saved)
    expect(input('password')).toHaveValue('')
    expect(input('action-password')).toHaveValue('')
    expect(input('test-connection')).toBeEnabled()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(send).not.toHaveBeenCalled()
  })
