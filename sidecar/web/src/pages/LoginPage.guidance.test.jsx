import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { LoginPage } from './LoginPage'

afterEach(() => {
  window.history.replaceState(null, '', '/')
  vi.unstubAllGlobals()
})

it('explains when an administrator must admit a new account', async () => {
  window.history.replaceState(null, '', '/#/login?sso_error=not_on_list')
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ enabled: false })))
  render(<LoginPage onLogin={vi.fn()} />)
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'This account may not use pg_sage. Ask an administrator.')
  expect(window.location.hash).toBe('#/login')
})

it.each([
  [503, 'pg_sage cannot reach its database. Your password was not checked.',
    'Wait 5 seconds, then try again.'],
  [429, 'There were too many tries to sign in.', 'Wait 2 minutes, then try again.'],
  [401, 'That email or password is not right.', 'Try again, or ask for a new password.'],
])('shows a safe next step and allows a later sign-in after %s', async (status, error, fix) => {
  const onLogin = vi.fn()
  const response = vi.fn()
    .mockResolvedValueOnce(Response.json({ enabled: false }))
    .mockResolvedValueOnce(Response.json({ error, fix }, { status }))
    .mockResolvedValueOnce(Response.json({ id: 7 }))
  // Health is a separate public read and cannot consume login responses.
  vi.stubGlobal('fetch', (url, opts) => url.endsWith('/reachability')
    ? Promise.resolve(Response.json({ state: 'ok' })) : response(url, opts))
  render(<LoginPage onLogin={onLogin} />)
  fireEvent.change(screen.getByTestId('login-email'), { target: { value: 'me@fixture.invalid' } })
  fireEvent.change(screen.getByTestId('login-password'), { target: { value: 'fixture' } })
  fireEvent.click(screen.getByTestId('login-submit'))
  const alert = await screen.findByRole('alert')
  expect(alert).toHaveTextContent(error)
  expect(alert).toHaveTextContent(fix)
  expect(onLogin).not.toHaveBeenCalled()
  fireEvent.click(screen.getByTestId('login-submit'))
  await waitFor(() => expect(onLogin).toHaveBeenCalledWith({ id: 7 }))
  expect(screen.queryByRole('alert')).toBeNull()
})
