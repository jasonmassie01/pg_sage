import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { ConfigChanges, SessionReview, VerifyLog } from './AccountReview'
import { StatusStrip } from './StatusStrip'

afterEach(() => vi.unstubAllGlobals())
const click = name => fireEvent.click(screen.getByRole('button', { name }))

it('requires confirmation, accepts zero and keeps this session', async () => {
  const send = vi.fn(async () => Response.json({ revoked: 0 }))
  vi.stubGlobal('fetch', send)
  render(<SessionReview />)
  click('Sign out other sessions')
  expect(send).not.toHaveBeenCalled()
  click('Cancel')
  click('Sign out other sessions')
  click('Confirm sign out')
  expect(await screen.findByText(/No other sessions/)).toBeInTheDocument()
  expect(send).toHaveBeenCalledWith('/api/v1/auth/sessions',
    expect.objectContaining({ method: 'DELETE' }))
})

it('rejects a malformed receipt instead of treating it as zero', async () => {
  vi.stubGlobal('fetch', async () => Response.json({ revoked: -1 }))
  render(<SessionReview />)
  click('Sign out other sessions')
  click('Confirm sign out')
  expect(await screen.findByRole('alert')).toHaveTextContent('Could not confirm')
})

it('requests the newest 50 records only on demand and never renders secret values', async () => {
  const fetch = vi.fn(async () => Response.json({ audit: [
    { key: 'llm.api_key', changed_by: 3, id: 1, changed_at: '2026-01-01T02:00:00Z',
      new_value: 'do-not-display', old_value: 'nor-this', database_id: 7 },
  ] }))
  vi.stubGlobal('fetch', fetch)
  render(<ConfigChanges />)
  expect(fetch).not.toHaveBeenCalled()
  click('Who changed what')
  expect(await screen.findByText('llm.api_key')).toBeVisible()
  expect(screen.getByText(/User 3/)).toHaveTextContent('database 7')
  expect(screen.queryByText(/do-not-display|nor-this/)).toBeNull()
  expect(fetch.mock.calls[0][0]).toBe('/api/v1/config/audit?limit=50')
})

it('checks a single database and distinguishes failure, no rows and the wrong database', async () => {
  const report = { chain: 'audit', rows_checked: 4, legacy_rows: 0 }
  const fetch = vi.fn()
    .mockResolvedValueOnce(Response.json({ database: 'shop', ok: false, reports: [report] }))
    .mockResolvedValueOnce(Response.json({ database: 'shop', ok: true, reports: [] }))
    .mockResolvedValueOnce(Response.json({ database: 'other', ok: true, reports: [report] }))
  vi.stubGlobal('fetch', fetch)
  const { rerender } = render(<VerifyLog database="all" />)
  expect(screen.queryByRole('button')).toBeNull()
  rerender(<VerifyLog database="shop" />)
  click('Check that nothing was altered')
  expect(await screen.findByRole('alert')).toHaveTextContent('could not be verified')
  click('Check that nothing was altered')
  expect(await screen.findByText(/No signed records/)).toBeVisible()
  click('Check that nothing was altered')
  expect(await screen.findByRole('alert')).toHaveTextContent('does not match')
  expect(fetch.mock.calls[0][0]).toBe('/api/v1/audit/verify?database=shop')
})

it('surfaces an interrupted AI connection on Home even with no urgent database', () => {
  const data = { home: { databases: [], ai_problem: { text: 'The model did not answer.' } } }
  const { rerender } = render(<StatusStrip home data={data} admin />)
  expect(screen.getByText(/model did not answer/)).toBeVisible()
  expect(screen.getByRole('link')).toHaveAttribute('href', '#/settings?section=ai')
  rerender(<StatusStrip data={data} />)
  expect(screen.queryByText(/model did not answer/)).toBeNull()
})
