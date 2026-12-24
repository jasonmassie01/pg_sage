import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { DatabaseChecks } from './DatabaseChecks'

vi.mock('../BackupAnswer', () => ({
  BackupAnswer: ({ database, canEdit }) => <p>{database} · {canEdit ? 'edit' : 'read'}</p>,
}))

afterEach(() => vi.unstubAllGlobals())

it('requests checks only after opening and can repeat them after a narrow grant', async () => {
  const grant = 'GRANT SELECT ON public.invoice TO reader'
  const fetch = vi.fn().mockResolvedValueOnce(new Response(JSON.stringify({ checks: [
    { id: 'table_read', title: 'Table access', status: 'warn', fix: grant }] })))
    .mockResolvedValueOnce(new Response(JSON.stringify({ checks: [
      { id: 'table_read', title: 'Table access', status: 'pass' }] })))
  vi.stubGlobal('fetch', fetch)
  render(<DatabaseChecks database="shop" role="operator" />)
  expect(fetch).not.toHaveBeenCalled()
  fireEvent.click(screen.getByRole('button', { name: /Access and backups/ }))
  expect(await screen.findByText(grant)).toBeInTheDocument()
  expect(screen.getByText('shop · read')).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Check again' }))
  expect(await screen.findByText('pass')).toBeInTheDocument()
  expect(screen.queryByText(grant)).toBeNull()
})

it('offers no ambiguous checks or grants for a whole fleet', () => {
  render(<DatabaseChecks database="all" role="admin" />)
  expect(screen.queryByRole('button')).toBeNull()
})
