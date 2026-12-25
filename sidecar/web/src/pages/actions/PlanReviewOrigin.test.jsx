import { render, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { PlanView } from './PlanView'
import { jsonResponse, proposedPlan } from './planTestData'

const pilot = { origin: 'generator', origin_ref: 'review-pilot:8' }

async function openOrigin(database, source, plan = pilot) {
  const answer = proposedPlan({ database: source, plan })
  vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(answer)))
  render(<PlanView database={database} id="7" pollMs={0} />)
  const header = await screen.findByTestId('plan-header')
  return within(header).queryByRole('link', { name: /source investigation/i })
}

afterEach(() => vi.unstubAllGlobals())

it('links to the exact originating run without rounding, regrading or approving it', async () => {
  const id = '9223372036854775807'
  const link = await openOrigin('orders & sales', 'orders & sales', {
    ...pilot, origin_ref: 'review-pilot:' + id,
  })
  expect(link).toHaveAttribute('href', '#/review?db=orders%20%26%20sales&run=' + id)
  expect(link).toHaveTextContent('Source investigation #' + id)
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(fetch.mock.calls[0][0]).toBe('/api/v1/plans/7?database=orders%20%26%20sales')
  expect(fetch.mock.calls[0][1].method).toBeUndefined()
})

it('uses the returned database for a plan opened from fleet scope', async () => {
  const link = await openOrigin('all', 'orders')
  expect(link).toHaveAttribute('href', '#/review?db=orders&run=8')
})

it.each([null, '', 'all', 'other'])(
  'omits the source link when the reply database is missing or different (%s)', async db => {
    expect(await openOrigin('orders', db)).toBeNull()
  })

it.each([
  { origin: 'model', origin_ref: 'review-pilot:8' },
  { ...pilot, id: 9 },
  { ...pilot, origin_ref: null },
  { ...pilot, origin_ref: 'review-pilot:8&db=other' },
  { ...pilot, origin_ref: 'review-pilot:0' },
  { ...pilot, origin_ref: 'review-pilot:9223372036854775808' },
  { ...pilot, origin_ref: 'created:8' },
])('does not guess a source run for %j', async plan => {
  expect(await openOrigin('orders', 'orders', plan)).toBeNull()
})

it('shows the receipt digest only in its own details, never as the author', async () => {
  const digest = 'cd'.repeat(32)
  await openOrigin('orders', 'orders', { ...pilot, created_by: 'review-pilot:' + digest })
  const header = screen.getByTestId('plan-header')
  const origin = within(header).getByText(/^Origin:/)
  expect(origin).toHaveTextContent('Origin: Deep Review investigation #8 (plan generator)')
  expect(origin.textContent).not.toMatch(/[0-9a-f]{64}/)
  expect(within(header).getByText('Receipt digest').closest('details'))
    .toHaveTextContent(digest)
})
