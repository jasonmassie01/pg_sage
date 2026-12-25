import { fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { DatabasesPage } from './DatabasesPage'

afterEach(() => vi.unstubAllGlobals())

function registerFixture() {
  const registrations = [{ id: 1, name: 'orders', database_name: 'orders' }]
  vi.stubGlobal('fetch', vi.fn(async (url, init) => {
    if (url === '/api/v1/config/global') return Response.json({ read_only: false })
    if (url === '/api/v1/databases/managed' && init?.method === 'POST') {
      const added = { ...JSON.parse(init.body), id: 2 }
      registrations.push(added)
      return Response.json(added, { status: 201 })
    }
    if (url.startsWith('/api/v1/databases')) {
      return Response.json({ databases: registrations, total: registrations.length })
    }
    return Response.json({ findings: [], errors: [] })
  }))
}

it('uses one visible heading for the registration dialog', async () => {
  registerFixture()
  render(<DatabasesPage />)
  fireEvent.click(await screen.findByTestId('add-database-button'))
  const dialog = screen.getByRole('dialog', { name: 'Add Database' })
  expect(within(dialog).getByRole('heading', { name: 'Add Database' })).toBeVisible()
  expect(within(dialog).getByTestId('db-form')).toBeVisible()
})

it('shows a new registration in the paged table before the next poll', async () => {
  registerFixture()
  render(<DatabasesPage />)
  expect(await screen.findByRole('cell', { name: 'orders' })).toBeVisible()
  fireEvent.click(screen.getByTestId('add-database-button'))
  fireEvent.change(screen.getByTestId('db-name'), { target: { value: 'billing' } })
  fireEvent.submit(screen.getByTestId('db-form'))
  const table = await screen.findByTestId('databases-table')
  expect(await within(table).findByRole('cell', { name: 'billing' })).toBeVisible()
  expect(within(table).getAllByTestId('db-row')).toHaveLength(2)
})
