import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { DeleteConfirm } from './DeleteConfirm'

const db = { id: 8, id_text: '8', name: 'billing-prod', database_name: 'bill', port: 5432,
  host: 'db.example.test', removal_key: 'ab'.repeat(32) }

function open(patch = {}) {
  const onClose = vi.fn()
  const onRemoved = vi.fn()
  const row = { ...db, ...patch }
  render(<DeleteConfirm db={row} onCancel={onClose} onRemoved={onRemoved} />)
  return { onClose, onRemoved, remove: () => screen.queryByTestId('delete-confirm-yes') }
}

beforeEach(() => vi.stubGlobal('fetch', vi.fn()))
afterEach(() => vi.unstubAllGlobals())

describe('Remove from Fleet', () => {
  it('starts on Cancel, names the physical target and cancels without writing', () => {
    const { onClose } = open()
    const view = screen.getByRole('dialog', { name: 'Remove from Fleet?' })
    expect(view).toHaveTextContent('billing-prod')
    expect(view).toHaveTextContent('db.example.test:5432/bill')
    expect(view).toHaveTextContent('PostgreSQL database stays in place')
    expect(screen.getByRole('button', { name: 'Cancel' })).toHaveFocus()
    fireEvent.keyDown(view, { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(1)
    expect(fetch).not.toHaveBeenCalled()
  })

  it.each([
    { id: 7 }, { id: 0, id_text: '0' }, { id_text: '08' }, { id_text: undefined },
    { removal_key: undefined }, { removal_key: 'ab' }, { removal_key: 'Z'.repeat(64) },
    { name: '' }, { host: '' }, { database_name: null }, { port: -1 }, { port: 65536 },
  ])('blocks a malformed registration %j', patch => {
    const { remove } = open(patch)
    expect(screen.getByRole('alert')).toHaveTextContent('Refresh Fleet')
    expect(remove()).toBeNull()
    expect(fetch).not.toHaveBeenCalled()
  })

  it('binds the confirmation, refuses a second click and waits for the exact receipt', async () => {
    const { onRemoved, onClose, remove } = open()
    let resolve
    fetch.mockReturnValueOnce(new Promise(res => { resolve = res }))
    fireEvent.click(remove())
    fireEvent.click(remove())
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
    expect(onClose).not.toHaveBeenCalled()
    expect(onRemoved).not.toHaveBeenCalled()
    expect(remove()).toBeDisabled()
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(fetch).toHaveBeenCalledWith('/api/v1/databases/managed/8', expect.objectContaining({
      method: 'DELETE', credentials: 'include', headers: { 'If-Match': '"' + db.removal_key + '"' },
    }))
    await act(async () => resolve(Response.json({ id: 8, ok: true })))
    expect(onRemoved).toHaveBeenCalledTimes(1)
  })

  it.each([
    [412, 'Registration changed'], [404, 'no longer listed'], [403, 'permission'],
    [500, 'unconfirmed'], [200, 'unconfirmed'], [202, 'unconfirmed'], ['offline', 'unconfirmed'],
    ['timeout', 'unconfirmed'], ['empty', 'unconfirmed'],
  ])('prevents replay after %s', async (status, message) => {
    const { onRemoved, remove } = open()
    if (status === 'offline') fetch.mockRejectedValueOnce(new TypeError('offline'))
    else if (status === 'timeout') {
      fetch.mockRejectedValueOnce(new DOMException('deadline', 'TimeoutError'))
    } else if (status === 'empty') fetch.mockResolvedValueOnce(new Response(''))
    else fetch.mockResolvedValueOnce(Response.json({ id: 7, ok: true }, { status }))
    fireEvent.click(remove())
    expect(await screen.findByRole('alert')).toHaveTextContent(message)
    expect(remove()).toBeNull()
    expect(onRemoved).not.toHaveBeenCalled()
    expect(fetch).toHaveBeenCalledTimes(1)
  })
})
