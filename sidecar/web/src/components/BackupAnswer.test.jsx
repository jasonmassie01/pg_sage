import { describe, it, vi, expect, afterEach } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { BackupAnswer } from './BackupAnswer'

const state = { database: 'shop', who: 'own', version: 2, registration_key: 'r',
  state: 'plan', text: 'Test a copy.', can_edit: true, remind_months: 3 }
const response = row => ({ ok: true, json: async () => row })

describe('backup report', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('records only a dated statement and carries the registration through undo', async () => {
    const fetch = vi.fn().mockResolvedValueOnce(response(state))
      .mockResolvedValueOnce(response({ ...state, version: 3, tested_on: '2026-01-01' }))
      .mockResolvedValueOnce(response({ ...state, version: 4 }))
    vi.stubGlobal('fetch', fetch)
    render(<BackupAnswer database="shop" canEdit />)
    fireEvent.change(await screen.findByLabelText('Last successful test restore'),
      { target: { value: '2026-01-01' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save answer' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Undo' }))
    expect(fetch).toHaveBeenCalledTimes(3)
    expect(JSON.parse(fetch.mock.calls[1][1].body)).toMatchObject({
      registration_key: 'r', version: 2, tested_on: '2026-01-01' })
    expect(JSON.parse(fetch.mock.calls[2][1].body)).toMatchObject({
      registration_key: 'r', version: 3, tested_on: '' })
  })

  it('ignores mismatched evidence and never requests history before it opens', async () => {
    const fetch = vi.fn().mockResolvedValue(response({ ...state, database: 'other' }))
    vi.stubGlobal('fetch', fetch)
    render(<BackupAnswer database="shop" canEdit />)
    expect(await screen.findByRole('alert')).toHaveTextContent(/could not confirm/i)
    expect(screen.queryByRole('button', { name: 'Save answer' })).toBeNull()
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(fetch).toHaveBeenCalledWith('/api/v1/databases/shop/backup',
      expect.objectContaining({ cache: 'no-store' }))
  })

  it('shows no editor when the server disallows changes', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response({ ...state, can_edit: false })))
    render(<BackupAnswer database="shop" canEdit />)
    expect(await screen.findByText('Test a copy.')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Save answer' })).toBeNull()
  })
})
