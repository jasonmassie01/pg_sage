import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { SharedSettings } from './Everyday'

afterEach(() => vi.unstubAllGlobals())
const response = { database: 'all', editable: true, values: { weekly_note: 'Friday',
  ai_limit: 50000, change_window: 'weeknights', public_url: '' },
  set_in_file: { ai_limit: 'llm.daily_tokens' } }

it('requires the exact old value and never reports success on conflict', async () => {
  const fetch = vi.fn().mockResolvedValueOnce(Response.json(response))
    .mockResolvedValueOnce(Response.json({ error: 'Someone else changed this value.' },
      { status: 409 }))
  vi.stubGlobal('fetch', fetch)
  render(<SharedSettings />)
  const weekly = await screen.findByLabelText('Weekly note')
  fireEvent.change(weekly, { target: { value: 'Off' } })
  fireEvent.click(screen.getByRole('button', { name: 'Save Weekly note' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('Someone else changed')
  expect(weekly).toHaveValue('Off')
  expect(screen.queryByText('Saved.')).toBeNull()
  expect(JSON.parse(fetch.mock.calls[1][1].body)).toEqual({ value: 'Off', was: 'Friday' })
  expect(fetch.mock.calls[1][0]).toBe('/api/v1/settings/plain/weekly_note?database=all')
  expect(screen.getByLabelText('Daily AI token limit')).toBeDisabled()
})

it('provides no writes for a scope-mismatched settings response', async () => {
  vi.stubGlobal('fetch', async () => Response.json({ ...response, database: 'shop' }))
  render(<SharedSettings />)
  expect(await screen.findByRole('alert')).toHaveTextContent('shared settings')
  expect(screen.queryByRole('button', { name: /Save/ })).toBeNull()
})
