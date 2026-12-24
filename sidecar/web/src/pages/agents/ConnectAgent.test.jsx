import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ConnectAgent } from './ConnectAgent'
import { KeyTools } from './Toolsets'

afterEach(() => vi.unstubAllGlobals())
const live = { enabled: true, transport: 'http', available: true }
const agent = { id: 'agp_' + 'a'.repeat(20), name: 'claude-code', status: 'active' }
const key = { id: 'key-id', principal_id: agent.id, kind: 'agent',
  token: 'example-value', scopes: ['read', 'propose'], databases: ['orders'],
  toolsets: ['core', 'ask'] }
const click = name => fireEvent.click(screen.getByRole('button', { name }))

it('connects an agent to selected databases only and observes the first key use', async () => {
  const send = vi.fn(async (url) => {
    if (url.includes('/settings/plain')) return Response.json({ database: 'all',
      values: { public_url: 'https://db.example/sage' } })
    if (url === '/api/v1/agents/connect') return Response.json({ agent, token: key },
      { status: 201 })
    return Response.json({ id: agent.id, status: 'active', last_call_at: '2026-01-01T04:03:00Z' })
  })
  vi.stubGlobal('fetch', send)
  render(<ConnectAgent databases={['orders', 'billing']} access={live} />)
  click('Connect a coding agent')
  expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled()
  fireEvent.click(screen.getByLabelText('orders'))
  expect(screen.getByText(/production database/)).toBeInTheDocument()
  fireEvent.click(screen.getByLabelText('Ask'))
  await waitFor(() => expect(screen.getByRole('button', { name: 'Create' })).toBeEnabled())
  click('Create')
  const result = await screen.findByLabelText('Private configuration')
  expect(result.value).toContain('https://db.example/sage/api/v1/mcp')
  expect(result.value).toContain(key.token)
  expect(await screen.findByText(/claude-code is connected/)).toBeInTheDocument()
  const call = send.mock.calls.find(([url]) => url.endsWith('/agents/connect'))
  expect(JSON.parse(call[1].body)).toEqual({ name: 'claude-code', tool: 'claude-code',
    databases: ['orders'], production: { orders: true }, toolsets: ['core', 'ask'] })
  click('Done')
  expect(screen.queryByLabelText('Private configuration')).toBeNull()
})

it('offers no key when HTTP access is unavailable', () => {
  render(<ConnectAgent databases={['orders']} access={{ enabled: false }} />)
  expect(screen.getByText(/Agent access is off/)).toBeInTheDocument()
  expect(screen.queryByRole('button', { name: 'Create' })).toBeNull()
})

it('does not accept a toolset receipt for a different key', async () => {
  const send = vi.fn(async () => Response.json({ ...key, id: 'different' }))
  vi.stubGlobal('fetch', send)
  render(<KeyTools token={key} reload={vi.fn()} />)
  fireEvent.click(screen.getByText(/Tools for/))
  fireEvent.click(screen.getByLabelText('Ask'))
  click('Save tools')
  expect(await screen.findByRole('alert')).toHaveTextContent('unconfirmed')
  expect(JSON.parse(send.mock.calls[0][1].body)).toEqual({ toolsets: ['core'] })
  expect(send.mock.calls[0][0]).toBe('/api/v1/mcp/tokens/key-id/toolsets')
})
