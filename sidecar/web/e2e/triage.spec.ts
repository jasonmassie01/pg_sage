import { pendingQueued, routeActions, routeApprovalCards } from './mocks/actions'
import { incidentCase, routeCases, routeFleet } from './mocks/cases'
import { test, expect } from '@playwright/test'
import { mockAllAPIs, mockAuthMe } from './fixtures'
import { routeTrust, selfRow, trustBody } from './mocks/trust'
import { approvalCard } from './mocks/inbox'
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
    await expect(link).toHaveAttribute('href', '#/changes?action=7&database=orders')
    await expect(history.getByRole('link', { name: 'Review request 7' }))
      .toHaveAttribute('href', '#/changes?tab=pending&queue=7&database=orders')
    await history.getByText('What does verified mean?').click()
    await expect(history.getByText(/follow-up check passed/)).toBeVisible()
    expect(await history.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
  })
}

test('approval shortcuts follow same-tab links and stop for missing requests', async ({ page }) => {
  await mockAllAPIs(page)
  const pending = [40, 41].map(id => ({ ...pendingQueued(), id, eligible: true }))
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

test('a missing eligibility decision blocks approval by button and key', async ({ page }) => {
  await mockAllAPIs(page)
  const posts = await routeActions(page, {
    ledger: () => [], pending: () => ({ pending: [pendingQueued()], scheduled: [] }),
  })
  await routeFleet(page)
  await routeApprovalCards(page, [41])
  await page.goto('/#/changes?tab=pending&queue=41&database=orders')
  const card = page.getByTestId('approval-card-focused')
  await expect(card).toHaveAttribute('data-selected', 'true')
  await expect(card.getByTestId('approval-approve')).toBeDisabled()
  await page.keyboard.press('a')
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await expect(card.getByTestId('approval-blocker')).toContainText(/eligibility/i)
  expect(posts).toEqual([])
})

test('an operator opens the card database in Autonomy without granting any change',
  async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    await mockAllAPIs(page)
    await page.route('**/api/v1/auth/me', route =>
      route.fulfill({ json: { ...mockAuthMe, role: 'operator' } }))
    await routeFleet(page)
    const posts = await routeActions(page, { ledger: () => [],
      pending: () => ({ pending: [{ ...pendingQueued(), eligible: true }] }) })
    const card = { ...approvalCard, queue_id: 41, database: 'orders',
      trust: { line: 'Trust level L1' } }
    await page.route(url => url.pathname === '/api/v1/approvals', route =>
      route.fulfill({ json: { cards: [card], total: 1, errors: [] } }))
    const decisions = await routeTrust(page, () => ({ json: trustBody([selfRow(true)]) }))
    await page.goto('/#/changes?tab=pending&queue=41&database=orders')
    const link = page.getByRole('link', { name: 'Autonomy for orders' })
    await expect(link).toHaveAttribute('href', '#/autonomy?database=orders')
    const request = page.waitForRequest(url => new URL(url.url()).pathname === '/api/v1/trust')
    await link.press('Enter')
    expect(new URL((await request).url()).search).toBe('?database=orders')
    await expect(page).toHaveURL(/#\/autonomy\?database=orders$/)
    await expect(page.getByTestId('trust-row-orders-hygiene-vacuum')).toBeVisible()
    await expect(page.getByRole('button', { name: 'Re-approve' })).toHaveCount(0)
    expect(posts).toEqual([])
    expect(decisions).toEqual([])
  })
