// ledger.spec.ts (ux-02a): the outcome ledger page renders one row per
// change, opens the change in Actions, and Value's incident evidence id
// links to the ledger rows that cite it. Payloads: e2e/mocks/outcomes.ts.
// No concurrency tests: the page is a read-only view one person drives.

import { expect, test } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { ledger, ledgerRow, routeOutcomes, valueWithIncident } from './mocks/outcomes'

test.beforeEach(async ({ page }) => {
  await mockAllAPIs(page)
})

test('renders a row with its verdict in words', async ({ page }) => {
  const seen = await routeOutcomes(page)
  await page.goto('/#/ledger')
  const row = page.getByTestId('ledger-row-primary-12')
  await expect(row).toContainText('Add an index')
  await expect(row).toContainText('Improved')
  await expect(row).toContainText('-42% blocks_per_call')
  await expect(page.getByTestId('ledger-summary')).toContainText('1 of 1 with a measured')
  expect(seen[0]).toContain('since=24h')
})

test('History and the linked change show the same result even with an undo count',
  async ({ page }) => {
    const state = { run_state: 'done', result_state: 'checking',
      label: 'Done, checking that it helps', result_text: 'Checking the effect.' }
    const row = { ...ledgerRow, ...state, verdict: 'pending', measured: null,
      why: 'Lookup on order_items' }
    await page.route(url => url.pathname === '/api/v1/outcomes', route =>
      route.fulfill({ json: { ...ledger, rows: [row], summary: { ...ledger.summary,
        verified: 0, pending: 1, measured: 0, measured_share: 0 } } }))
    await page.route(url => url.pathname === '/api/v1/actions/12', route =>
      route.fulfill({ json: {
        ...state, id: '12', record_kind: 'executed', database_name: row.database,
        action_type: 'create_index', outcome: 'success', executed_at: row.executed_at,
        index_target: 'public.order_items',
      } }))
    await page.route(url => url.pathname === '/api/v1/value', route =>
      route.fulfill({ json: { change_counts: { total: { done: 8, undone: 2 } } } }))
    await page.goto('/#/ledger?section=value')
    await expect(page.getByTestId('ledger-value')).toContainText('Undone')
    const item = page.getByTestId('ledger-row-primary-12')
    await expect(item).toContainText(state.label)
    await expect(item).not.toContainText('Undone')
    await item.getByRole('link', { name: /open action 12/i }).click()
    const change = page.getByTestId('executed-actions-table').getByRole('row')
      .filter({ hasText: 'order_items' })
    await expect(change).toContainText(state.label)
    await expect(change).not.toContainText('Undone')
  })

test('opens the row in Actions', async ({ page }) => {
  await routeOutcomes(page)
  const requests: string[] = []
  await page.route(url => url.pathname === '/api/v1/actions', route =>
    route.fulfill({ json: { actions: [
      { id: '12', database_name: 'replica', record_kind: 'executed', action_type: 'vacuum' },
    ], total: 1 } }))
  await page.route(url => url.pathname === '/api/v1/actions/12', route => {
    const request = route.request()
    requests.push(request.method() + new URL(request.url()).search)
    return route.fulfill({ json: { id: '12', action_type: 'analyze', record_kind: 'executed',
      executed_at: '2026-10-25T12:00:00Z', outcome: 'success' } })
  })
  await page.goto('/#/ledger')
  await page.getByRole('link', { name: /open action 12/i }).click()
  await expect(page).toHaveURL(/#\/changes\?action=12&database=primary$/)
  const table = page.getByTestId('executed-actions-table')
  await expect(table).toContainText('Updated statistics')
  await expect(table).not.toContainText('Vacuum')
  expect(requests).toEqual(['GET?database=primary'])
  await page.getByTestId('actions-ledger-link').click()
  await expect(page).toHaveURL(/#\/ledger\?database=primary$/)
})

test("Value's evidence id is a link to the ledger", async ({ page }) => {
  const seen = await routeOutcomes(page)
  await page.route(url => url.pathname === '/api/v1/value', route =>
    route.fulfill({ json: valueWithIncident }))
  await page.goto('/#/value') // ux-01b: Value moved from home to #/value
  await page.getByRole('link', { name: /ev-xid-7/ }).click()
  await expect(page).toHaveURL(/#\/ledger\?evidence=ev-xid-7$/)
  await expect(page.getByTestId('ledger-evidence-filter')).toContainText('ev-xid-7')
  await expect.poll(() => seen.some(s => s.includes('evidence=ev-xid-7'))).toBe(true)
})
