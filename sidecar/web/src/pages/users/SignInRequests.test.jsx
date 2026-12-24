import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { SignInRequest, EmergencyAccess } from './SignInRequests'
import { safeForEmergency } from './emergencyOrigin'
import { ssoErrorMessage } from './ssoErrors'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

describe('sign-in decisions', () => {
  it('binds a specific role to the waiting person', async () => {
    const fetch = vi.fn().mockResolvedValue({ ok: true })
    vi.stubGlobal('fetch', fetch)
    const reload = vi.fn()
    render(<SignInRequest user={{ id: 7, email: 'one@test.invalid' }} reload={reload} />)
    expect(screen.getByRole('combobox')).toHaveValue('viewer')
    fireEvent.change(screen.getByRole('combobox'), { target: { value: 'operator' } })
    fireEvent.click(screen.getByRole('button', { name: 'Let in' }))
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1))
    expect(fetch.mock.calls[0][0]).toBe('/api/v1/users/7/status')
    expect(JSON.parse(fetch.mock.calls[0][1].body)).toEqual({ approve: true, role: 'operator' })
    expect(ssoErrorMessage('waiting')).toMatch(/administrator/)
  })
  it('never offers remote cleartext emergency access', () => {
    expect(safeForEmergency({ protocol: 'https:', hostname: 'elsewhere' })).toBe(true)
    expect(safeForEmergency({ protocol: 'http:', hostname: '127.0.0.1' })).toBe(true)
    expect(safeForEmergency({ protocol: 'http:', hostname: 'localhost.example' })).toBe(false)
    render(<EmergencyAccess location={{ protocol: 'http:', hostname: 'other' }} />)
    expect(screen.getByText(/needs https/)).toBeVisible()
    expect(screen.queryByLabelText('Emergency password')).toBeNull()
  })
})
