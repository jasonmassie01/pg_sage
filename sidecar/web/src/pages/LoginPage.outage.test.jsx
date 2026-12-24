import { act, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { LoginPage } from './LoginPage'

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

it('preserves focus and credentials until sign-in becomes available', async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  let state = 'unreachable'
  vi.stubGlobal('fetch', vi.fn(async (url) => ({
    ok: true, json: async () => url.endsWith('reachability')
      ? { state, since: '2025-03-02T14:02:00Z' }
      : { enabled: true, ready: true, provider: 'oidc' },
  })))
  render(<LoginPage onLogin={vi.fn()} />)
  const field = screen.getByTestId('login-password')
  field.focus()
  expect(await screen.findByText(/You can sign in when the database answers/)).toBeVisible()
  expect(screen.getByTestId('login-submit')).toBeDisabled()
  expect(screen.getByTestId('oauth-login')).toBeDisabled()
  state = 'ok'
  await act(async () => { await vi.advanceTimersByTimeAsync(15100) })
  expect(field).toHaveFocus()
  expect(screen.getByTestId('login-submit')).toBeEnabled()
  expect(screen.getByTestId('oauth-login')).toBeEnabled()
})
