import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { GuidedSetup } from './GuidedSetup'

vi.mock('../BackupAnswer', () => ({ BackupAnswer: () => <p>Recovery choices</p> }))
vi.mock('../../pages/autonomy/PermissionControl',
  () => ({ PermissionControl: () => <p>Permission choices</p> }))
afterEach(() => vi.unstubAllGlobals())
const steps = ['connect', 'access', 'backup', 'permission', 'reach'].map((id, i) => ({
  id, title: id, state: i < 2 ? 'done' : 'todo',
}))
const progress = { database: 'orders', registration_key: 'a', steps, of: 5,
  done: 2, next: { step: 3, title: 'backup' } }

it('uses server evidence and preserves the current step on a refused skip', async () => {
  const fetch = vi.fn().mockResolvedValueOnce(Response.json(progress))
    .mockResolvedValueOnce(Response.json({ error: 'The database changed.' }, { status: 409 }))
  vi.stubGlobal('fetch', fetch)
  render(<GuidedSetup database="orders" user={{ role: 'admin' }} />)
  expect(await screen.findByText('Recovery choices')).toBeInTheDocument()
  expect(screen.getByRole('button', { name: /3.*backup/ })).toHaveAttribute('aria-current', 'step')
  fireEvent.click(screen.getByRole('button', { name: 'Skip for now' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('database changed')
  expect(screen.getByText('Recovery choices')).toBeInTheDocument()
  expect(JSON.parse(fetch.mock.calls[1][1].body)).toEqual({
    database: 'orders', registration_key: 'a', step: 'backup',
  })
  expect(screen.queryByText('Permission choices')).toBeNull()
})

it('never renders server state for a different database', async () => {
  vi.stubGlobal('fetch', async () => Response.json(progress))
  render(<GuidedSetup database="shop" user={{ role: 'admin' }} />)
  await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('setup'))
  expect(screen.queryByText('Recovery choices')).toBeNull()
  expect(screen.queryByRole('button', { name: 'Skip for now' })).toBeNull()
})
