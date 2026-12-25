import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { CopyRetirement } from './CopyRetirement'

const detail = { kind: 'standby', name: 'west', addr: '192.0.2.9', unrelated: true }
const issue = { id: 'finding:shop:copy_gone:replication:slot', state: 'open',
  database_name: 'shop', evidence: [{ detail }] }
afterEach(() => vi.unstubAllGlobals())

it('binds a removal answer to the missing copy and reports a stale receipt', async () => {
  const send = vi.fn(async () => Response.json({ error: 'Copy changed' }, { status: 409 }))
  vi.stubGlobal('fetch', send)
  render(<CopyRetirement details={issue} admin />)
  fireEvent.click(screen.getByRole('button', { name: 'We removed this copy' }))
  expect(send).not.toHaveBeenCalled()
  expect(screen.getByRole('dialog')).toHaveTextContent('west')
  fireEvent.click(screen.getByRole('button', { name: 'Record removal' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('Copy changed')
  const [url, req] = send.mock.calls[0]
  expect(url).toBe('/api/v1/databases/shop/copies/retire')
  expect(JSON.parse(req.body)).toEqual({ kind: 'standby', name: 'west', addr: '192.0.2.9' })
})

it('offers no answer for a viewer or missing evidence', () => {
  render(<><CopyRetirement details={issue} admin={false} />
    <CopyRetirement details={{ ...issue, evidence: [] }} admin /></>)
  expect(screen.queryByRole('button')).toBeNull()
})
