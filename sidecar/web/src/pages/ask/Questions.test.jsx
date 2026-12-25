import { afterEach, it, expect, vi } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { Questions } from './Questions'

afterEach(() => vi.unstubAllGlobals())
it('uses the database question id without sending a free prompt', async () => {
  const ask = vi.fn()
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: true, json: async () =>
    [{ id: 'backup', text: 'Are my backups OK?' }] }))
  render(<Questions database="shop" onAsk={ask} />)
  fireEvent.click(await screen.findByRole('button', { name: 'Are my backups OK?' }))
  expect(ask).toHaveBeenCalledWith('Are my backups OK?', 'backup')
})
