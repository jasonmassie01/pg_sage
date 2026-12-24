import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { LoginPage } from '../LoginPage'
import { UsersPage } from '../UsersPage'
import { signOut } from './signOut'

afterEach(() => vi.unstubAllGlobals())

it.each([401, 429])('shows the same first sign-in instructions on %i', async status => {
  const login = vi.fn()
  const calls = vi.fn(async url => url.endsWith('config')
    ? Response.json({ enabled: false }) : new Response('', { status }))
  vi.stubGlobal('fetch', calls)
  render(<LoginPage onLogin={login} />)
  const help = screen.getByText('First time here?').closest('details')
  expect(help.open).toBe(false)
  expect(help).toHaveTextContent('admin@pg-sage.local')
  expect(help).toHaveTextContent('INITIAL ADMIN PASSWORD')
  fireEvent.change(screen.getByLabelText('Email'), { target: { value: 'one@test.invalid' } })
  fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'x' } })
  fireEvent.click(screen.getByTestId('login-submit'))
  await waitFor(() => expect(help.open).toBe(true))
  expect(screen.getByLabelText('Email')).toHaveValue('one@test.invalid')
  expect(login).not.toHaveBeenCalled()
})

it.each([[200, true], [204, true], [401, true], [403, false], [502, false], [0, false]])(
  'keeps the session until a confirmed sign-out for status %i', async (status, expected) => {
    vi.stubGlobal('fetch', vi.fn(async () => {
      if (!status) throw new TypeError('offline')
      return new Response(null, { status })
    }))
    expect(await signOut()).toBe(expected)
    expect(fetch).toHaveBeenCalledWith('/api/v1/auth/logout', expect.objectContaining({
      method: 'POST', headers: { 'Content-Type': 'application/json' },
    }))
  },
)

it('confirms before raising access and preserves the current role on refusal', async () => {
  const users = [{ id: 12, email: 'one@test.invalid', role: 'viewer' }]
  const api = vi.fn(async url => url === '/api/v1/users'
    ? Response.json({ users }) : Response.json({ error: 'Role unchanged' }, { status: 403 }))
  vi.stubGlobal('fetch', api)
  render(<UsersPage currentUser={{ id: 1, role: 'admin' }} />)
  const role = await screen.findByLabelText('Role for one@test.invalid')
  fireEvent.change(role, { target: { value: 'admin' } })
  const save = screen.getByRole('button', { name: /Save role/ })
  fireEvent.click(save)
  expect(await screen.findByText('Make one@test.invalid an admin?')).toBeVisible()
  fireEvent.click(screen.getByTestId('confirm-dialog-cancel'))
  await waitFor(() => expect(save).not.toBeDisabled())
  expect(api).toHaveBeenCalledTimes(1)
  fireEvent.click(save)
  fireEvent.click(await screen.findByTestId('confirm-dialog-confirm'))
  expect(await screen.findByRole('alert')).toHaveTextContent('Role unchanged')
  expect(api).toHaveBeenLastCalledWith('/api/v1/users/12/role', expect.objectContaining({
    method: 'PUT', body: '{"role":"admin"}',
  }))
  expect(screen.queryByText(/is now an admin/)).toBeNull()
})
