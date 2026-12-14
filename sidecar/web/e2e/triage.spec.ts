import { pendingQueued, routeActions, routeApprovalCards } from './mocks/actions'
import { incidentCase, routeCases, routeFleet } from './mocks/cases'
import { test, expect } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { inboxItem, ledgerRow, routeInbox } from './mocks/inbox'

// One browser session. Polling during selection is covered in InboxPage.test.jsx.
for (const width of [390, 1440]) {
  test(`triage across databases at ${width}px without making a decision`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    await mockAllAPIs(page)
    const posts = await routeInbox(page, { items: [
      inboxItem('change_approval', '42', {
        title: 'Add an index on orders(customer_id)', risk: 'high',
        why: 'Recent orders searches scan the entire table.',
      }),
      inboxItem('fact', '42', {
        title: 'Confirm the owner of customer_accounts', database: 'billing', risk: 'none',
        why: 'The owner determines who reviews future changes.', href: '#/facts',
      }),
    ], rows: [ledgerRow] })
    await page.goto('/#/')
    const inbox = page.getByTestId('inbox-page')
    await expect(inbox.getByRole('time').first()).toBeVisible()
    const needs = page.getByRole('region', { name: 'Needs you' })
    const digest = page.getByTestId('digest-card')
    expect((await needs.boundingBox())!.y).toBeLessThan((await digest.boundingBox())!.y)
    const help = inbox.getByText('How to review')
    await help.focus()
    await page.keyboard.press('Enter')
    await expect(inbox.getByText(/Risk describes/)).toBeVisible()
    expect(await page.evaluate(() => document.body.scrollWidth)).toBeLessThanOrEqual(width)
    await inbox.getByLabel('Filter by database').selectOption('billing')
    await expect(inbox.getByText('Confirm the owner of customer_accounts')).toBeVisible()
    await expect(inbox.getByRole('button', { name: 'Review' })).toHaveCount(0)
    await inbox.getByRole('button', { name: 'Clear filters' }).click()
    await expect(inbox.getByRole('button', { name: 'Review' })).toBeVisible()
    expect(posts.filter(p => !p.url.startsWith('/api/v1/inbox/seen'))).toEqual([])
  })
}

for (const width of [390, 1440]) {
  test(`handoff at ${width}px shows the execution separately from a proposal`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    await mockAllAPIs(page)
    await routeFleet(page)
    const issue = incidentCase({ actions: [
      { id: 'queue:7', type: 'analyze', status: 'pending',
        proposed_at: '2026-12-13T12:10:00Z' },
      { id: 'log:7', type: 'create_index', status: 'success',
        verification_status: 'failed', proposed_at: '2026-12-13T11:50:00Z' },
    ] })
    await routeCases(page, () => ({ cases: [issue], total: 1 }))
    await page.goto('/#/cases')
    await expect(page.getByTestId('case-latest')).toContainText('Verification failed')
    await page.getByRole('link', { name: 'Review issue' }).click()
    await expect(page.getByRole('article')).toContainText('review the pending change')
    const history = page.getByRole('region', { name: 'Recent activity' })
    await expect(history.getByRole('listitem').first()).toContainText('Awaiting review')
    const link = history.getByRole('link', { name: 'Open change 7' })
    await expect(link).toHaveAttribute('href', '#/actions?action=7&database=orders')
    await history.getByText('What does verified mean?').click()
    await expect(history.getByText(/follow-up check passed/)).toBeVisible()
    expect(await history.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
  })
}

test('approval shortcuts follow same-tab links and stop for missing requests', async ({ page }) => {
  await mockAllAPIs(page)
  const pending = [40, 41].map(id => ({ ...pendingQueued(), id }))
  await routeActions(page, { ledger: () => [], pending: () => ({ pending, scheduled: [] }) })
  await routeFleet(page)
  await routeApprovalCards(page, [40, 41])
  const link = (id: number) => '#/changes?tab=pending&queue=' + id + '&database=orders'
  await page.goto('/' + link(40))
  const focused = page.getByTestId('approval-card-focused')
  await expect(focused).toContainText('Approval card 40')
  await page.evaluate(hash => { window.location.hash = hash }, link(41))
  await expect(focused).toContainText('Approval card 41')
  await expect(focused).toHaveAttribute('data-selected', 'true')
  await page.keyboard.press('a')
  const dialog = page.getByRole('dialog')
  await expect(dialog.getByRole('heading')).toContainText('Approve: Approval card 41')
  await page.getByTestId('approval-key-confirm-cancel').click()
  await expect(dialog).toHaveCount(0)
  await page.evaluate(hash => { window.location.hash = hash }, link(42))
  await expect(page.getByTestId('approval-queue-missing')).toContainText('Request #42')
  await page.keyboard.press('a')
  await expect(dialog).toHaveCount(0)
  await expect(focused).toHaveCount(0)
})
