import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs, mockAuthMe } from './fixtures'
import { routeFleet } from './mocks/cases'
import { pendingQueued, routeActions, type Posted } from './mocks/actions'

const url = '/#/changes?tab=pending&queue=41&database=orders'
const row = {
  ...pendingQueued(), eligible: true, action_risk: 'high_risk',
  rollback_sql: 'DROP INDEX CONCURRENTLY public.i', expires_at: '2099-01-01T00:00:00Z',
}
const card = {
  queue_id: row.id, database: 'orders', title: 'Speed up customer lookup',
  status: 'pending', action_type: row.action_type, targets: ['public.t'],
  sql: row.proposed_sql, rollback: { sql: row.rollback_sql },
  risk: { tier: row.action_risk, post_checks: ['Verify index use'] },
  card_hash: 'd'.repeat(64),
}
const expected = '/api/v1/approvals/41?database=orders'

async function serve(page: Page, detail = card, viewer = false, fields = {}) {
  await mockAllAPIs(page)
  await routeFleet(page)
  if (viewer) await page.route('**/api/v1/auth/me', route =>
    route.fulfill({ json: { ...mockAuthMe, id: 9, role: 'viewer' } }))
  const legacy = await routeActions(page, { ledger: () => [],
    pending: () => ({ pending: [{ ...row, ...fields }] }) })
  const posts: Posted[] = []
  const reads: string[] = []
  await page.route('**/api/v1/approvals**', route => {
    const req = route.request()
    const path = new URL(req.url())
    const target = path.pathname + path.search
    if (req.method() === 'POST') {
      posts.push({ url: target, body: req.postDataJSON() })
      if (path.pathname.endsWith('/reject')) {
        return route.fulfill({ json: { ok: true, status: 'rejected',
          queue_id: 41, database: 'orders' } })
      }
      return route.fulfill({ json: { ok: true, status: 'approved', executed: true,
        queue_id: 41, database: 'orders', verification_status: 'monitoring' } })
    }
    if (path.pathname === '/api/v1/approvals') {
      return route.fulfill({ json: { cards: [], total: 0 } })
    }
    reads.push(target)
    return route.fulfill({ json: { card: detail, eligible: true } })
  })
  await page.goto(url)
  return { posts, reads, legacy }
}

for (const width of [390, 1440]) {
  test(`review the exact change at ${width}px before approving`, async ({ page }) => {
    await page.setViewportSize({ width, height: 844 })
    const { posts, reads, legacy } = await serve(page)
    const table = page.getByTestId('pending-actions-table')
    await expect(table).toBeVisible()
    await table.scrollIntoViewIfNeeded()
    const approve = table.getByTestId('approve-button')
    const bounds = await approve.boundingBox()
    expect(bounds).not.toBeNull()
    expect(bounds!.x).toBeGreaterThanOrEqual(0)
    expect(bounds!.x + bounds!.width).toBeLessThanOrEqual(width)
    await approve.click()
    const dialog = page.getByRole('dialog')
    await expect(dialog).toBeVisible()
    await expect(dialog).toContainText('orders')
    await expect(dialog).toContainText(row.proposed_sql)
    await expect(dialog).toContainText(row.rollback_sql)
    await expect(dialog).toContainText('Verify index use')
    expect(await dialog.evaluate(d => d.scrollWidth <= d.clientWidth)).toBe(true)
    const phrase = dialog.getByRole('textbox')
    const confirm = dialog.getByRole('button', { name: 'Approve and run' })
    await expect(phrase).toBeFocused()
    await phrase.fill('reporting')
    await expect(confirm).toBeDisabled()
    await page.keyboard.press('Escape')
    await expect(dialog).toHaveCount(0)
    await expect(approve).toBeFocused()
    expect(reads).toEqual([expected])
    expect(posts).toEqual([])
    expect(legacy).toEqual([])
    await page.keyboard.press('Enter')
    await expect(phrase).toHaveValue('')
    await phrase.fill('orders')
    await confirm.click()
    await expect(table.locator('..')).toContainText('Approved and executed')
    expect(posts).toEqual([{ url: '/api/v1/approvals/41/approve?database=orders',
      body: { card_hash: card.card_hash } }])
    expect(reads).toEqual([expected, expected])
    expect(legacy).toEqual([])
    expect(await page.evaluate(() => document.body.scrollWidth)).toBeLessThanOrEqual(width)
  })
}

test('a mismatched detail cannot reveal foreign SQL or enable a write', async ({ page }) => {
  const { posts, reads, legacy } = await serve(page, { ...card, database: 'reporting',
    sql: 'ANALYZE private.entries' })
  await page.getByTestId('approve-button').click()
  await expect(page.getByTestId('pending-actions-table').getByRole('alert'))
    .toContainText(/request and database/)
  await expect(page.getByText('ANALYZE private.entries')).toHaveCount(0)
  await expect(page.getByRole('dialog')).toHaveCount(0)
  expect(reads).toEqual([expected])
  expect(posts).toEqual([])
  expect(legacy).toEqual([])
})

test('a viewer following the request link cannot review or change the queue', async ({ page }) => {
  const { posts, reads, legacy } = await serve(page, card, true)
  await expect(page.getByTestId('actions-page')).toBeVisible()
  await expect(page.getByTestId('actions-tab-pending')).toHaveCount(0)
  await expect(page.getByTestId('approve-button')).toHaveCount(0)
  await page.keyboard.press('a')
  await expect(page.getByRole('dialog')).toHaveCount(0)
  expect(reads).toEqual([])
  expect(posts).toEqual([])
  expect(legacy).toEqual([])
})

test('a 320px screen keeps optional fields and a reasoned rejection usable', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 700 })
  const { posts, legacy, reads } = await serve(page, card, false, {
    policy_decision: 'queue_for_approval', lifecycle_state: 'pending',
    recommendation_id: 830, recommendation_revision: 3,
  })
  const table = page.getByTestId('pending-actions-table')
  await expect(table.getByRole('columnheader', { name: 'Database' })).toHaveCount(1)
  await expect(table.getByRole('columnheader', { name: 'Policy' })).toHaveCount(1)
  await expect(table.getByText('#830 r3')).toBeVisible()
  await expect(table.getByText('queue_for_approval')).toBeVisible()
  const scroll = table.locator('.overflow-x-auto').first()
  expect(await scroll.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
  await table.getByTestId('reject-button').click()
  const reason = table.getByRole('textbox', { name: 'Reason for rejection' })
  await expect(reason).toBeFocused()
  const confirm = table.getByRole('button', { name: 'Confirm Reject' })
  await reason.fill('  ')
  await expect(confirm).toBeDisabled()
  await reason.fill('  postpone until Friday  ')
  expect(await scroll.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
  expect(posts).toEqual([])
  await confirm.click()
  await expect(table.locator('..')).toContainText('Action 41 rejected')
  expect(posts).toEqual([{ url: '/api/v1/approvals/41/reject?database=orders',
    body: { card_hash: card.card_hash, reason: 'postpone until Friday' } }])
  expect(reads).toEqual([expected])
  expect(legacy).toEqual([])
})
