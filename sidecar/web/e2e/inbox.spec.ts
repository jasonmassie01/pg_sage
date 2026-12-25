// inbox.spec.ts (ux-01b): the Inbox as the home page in the real bundle
// with real clicks: approve in place, Undo with a reason, the one badge.
// Payloads: e2e/mocks/inbox.ts.
// No concurrency tests here: two tabs marking the seen time at once is
// api.TestInboxSeenDB_ConcurrentMarksKeepTheLaterTime on PostgreSQL.

import { expect, test } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { inboxItem, ledgerRow, routeInbox, THROUGH } from './mocks/inbox'

test.beforeEach(async ({ page }) => {
  await page.clock.install({ time: new Date('2026-11-11T04:00:02Z') })
  await mockAllAPIs(page)
})

test('home is the Inbox: approve in place, the item leaves and the badge drops',
  async ({ page }) => {
    const state = { items: [
      inboxItem('change_approval', '42', { title: 'Add index on orders(customer_id)' }),
      inboxItem('fact', '7', { title: 'idx_legacy belongs to billing', risk: 'safe' }),
      inboxItem('autonomy_promotion', 'p-3', { title: 'Let pg_sage add indexes' }),
    ], rows: [] }
    const posts = await routeInbox(page, state)
    await page.goto('/#/')
    await expect(page.locator('header h1')).toHaveText('Inbox')
    const badge = page.getByTestId('nav-inbox').getByTestId('nav-badge')
    await expect(badge).toHaveText('3')
    await expect(page.getByTestId('nav-actions').getByTestId('nav-badge')).toHaveCount(0)
    await expect(page.getByTestId(/^inbox-item-/)).toHaveCount(3)

    const item = page.getByTestId('inbox-item-change_approval-42')
    await item.getByRole('button', { name: 'Review' }).click()
    await item.getByTestId('approval-approve').click()
    await expect(page.getByTestId('inbox-item-change_approval-42')).toHaveCount(0)
    await expect(badge).toHaveText('2')
    const approve = posts.find(p => p.url.includes('/approve'))
    expect(approve?.url).toBe('/api/v1/approvals/42/approve?database=primary')
    expect(approve?.body).toEqual({ card_hash: 'h42' })
    expect(approve?.headers['x-sage-surface']).toBe('inbox')
  })

test('Undo asks why and sends the reason; the row shows it rolled back', async ({ page }) => {
  const posts = await routeInbox(page, { items: [], rows: [ledgerRow] })
  await page.goto('/#/')
  const row = page.getByTestId('inbox-change-primary-12')
  await row.getByRole('button', { name: 'Undo' }).click()
  const dialog = page.getByRole('dialog', { name: /Roll back action 12/ })
  await expect(dialog.getByTestId('confirm-dialog-sql'))
    .toContainText('DROP INDEX CONCURRENTLY IF EXISTS idx_c')
  const confirm = dialog.getByTestId('confirm-dialog-confirm')
  await dialog.getByTestId('confirm-dialog-reason').fill('  ')
  await expect(confirm).toBeDisabled()
  await dialog.getByTestId('confirm-dialog-reason').fill('checkout writes slowed down')
  await confirm.click()
  await expect(dialog).toBeHidden()
  await expect(row).toContainText('Rolled back: checkout writes slowed down')
  const rollback = posts.find(p => p.url.includes('/rollback'))
  expect(rollback?.url).toBe('/api/v1/actions/12/rollback?database=primary')
  expect(rollback?.body).toEqual({ reason: 'checkout writes slowed down',
    record_kind: 'executed' })
  expect(rollback?.headers['x-sage-surface']).toBe('inbox')
  expect(rollback?.headers['if-match']).toBe('"' + 'c'.repeat(64) + '"')
})

test('the badge caps at 99+ and never implies the missing requests were resolved',
  async ({ page }) => {
    await routeInbox(page, { items: [], rows: [ledgerRow], total: 120 })
    await page.goto('/#/')
    await expect(page.getByTestId('nav-inbox').getByTestId('nav-badge')).toHaveText('99+')
    await expect(page.getByTestId('inbox-summary')).toContainText('Coverage incomplete.')
    await expect(page.getByTestId('inbox-goal')).toHaveCount(0)
  })

test('a quiet inbox does not imply good health with missing monitoring data',
  async ({ page }) => {
    await routeInbox(page, { items: [], rows: [] })
    const databases = [{ name: 'primary', status: { connected: true } }]
    const home = { state: 'watching', databases: [{ name: 'primary', state: 'watching' }] }
    await page.route('**/api/v1/databases', route => route.fulfill({ json: {
      databases, summary: { total_databases: 1 }, home,
    } }))
    await page.route('**/api/v1/home*', route => route.fulfill({ json: {
      ...home, total_issues: 0, cards: [], session_reviews: [],
    } }))
    await page.goto('/#/')
    const status = page.getByTestId('monitoring-context')
    await expect(status).toContainText('Execution policy unknown')
    await expect(status).toContainText('Evidence freshness is unknown')
    const lead = page.getByTestId('inbox-lead')
    await expect(lead).toContainText('No follow-up due')
    await expect(lead).toContainText('No requests or changes in this window.')
    const muted = await status.locator('p').last().evaluate(p => getComputedStyle(p).color)
    await expect(lead).toHaveCSS('border-left-color', muted)
  })

test('a complete queue reports the one improvement and #/value still works',
  async ({ page }) => {
    await routeInbox(page, { items: [], rows: [ledgerRow] })
    await page.goto('/#/')
    await expect(page.getByTestId('inbox-goal')).toContainText('No requests here. 1 change')
    await expect(page.getByTestId('inbox-goal')).toContainText('marked improved.')
    // ux-11: #/value opens the ledger's Value summary.
    await page.goto('/#/value')
    await expect(page.locator('header h1')).toHaveText('Outcome ledger')
    await expect(page.getByTestId('ledger-value')).toHaveAttribute('open', '')
  })

test('the page marks itself seen after 5 s visible', async ({ page }) => {
  const posts = await routeInbox(page, { items: [], rows: [] })
  const seen = page.waitForRequest(req => req.method() === 'POST'
    && new URL(req.url()).pathname === '/api/v1/inbox/seen', { timeout: 15000 })
  await page.goto('/#/')
  await seen
  await expect.poll(() => posts.filter(p => p.url === '/api/v1/inbox/seen').length).toBe(1)
  const mark = posts.find(p => p.url === '/api/v1/inbox/seen')
  expect(mark?.body).toEqual({ seen_at: THROUGH })
})

test('a reused ID whose execution differs by a microsecond cannot be undone', async ({ page }) => {
  const posts = await routeInbox(page, {
    items: [], rows: [ledgerRow], detailAt: '2026-11-11T03:00:00.000001Z',
  })
  await page.goto('/#/')
  const row = page.getByTestId('inbox-change-primary-12')
  await row.getByRole('button', { name: 'Undo' }).click()
  await expect(page.getByText(/no longer matches this record/)).toBeVisible()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  expect(posts.filter(p => p.url.includes('/rollback'))).toEqual([])
})

test('legacy execution evidence cannot authorize Undo', async ({ page }) => {
  const posts = await routeInbox(page, { items: [], rows: [ledgerRow], legacy: true })
  await page.goto('/#/')
  const row = page.getByTestId('inbox-change-primary-12')
  await expect(row).toBeVisible()
  await expect(row.getByRole('button', { name: 'Undo' })).toHaveCount(0)
  expect(posts).toEqual([])
})

test('a missed database leaves the visit unread and prevents Undo', async ({ page }) => {
  const posts = await routeInbox(page, { items: [], rows: [ledgerRow], missed: true })
  await page.goto('/#/')
  await expect(page.getByTestId('inbox-ledger-partial')).toBeVisible()
  await expect(page.getByTestId('inbox-change-primary-12')).toBeVisible()
  await page.clock.fastForward(6000)
  await expect(page.getByRole('button', { name: 'Undo' })).toHaveCount(0)
  await expect(page.getByTestId('inbox-goal')).toHaveCount(0)
  expect(posts).toEqual([])
})
