import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { fleetInventory } from './mocks/cases'
import { fivePlan, routePlans } from './mocks/plans'

const planURL = '/#/changes?tab=plans&plan=7&database=orders'
const extra = /^(?:approvals|cases|managed-changes|actions|recommendations)(?:\/pending)?$/

async function setup(page: Page) {
  await mockAllAPIs(page)
  const inventory = fleetInventory()
  const [owner] = inventory.databases
  owner.status.trust_level = 'observation'
  Object.assign(owner.status, { collector_last_run: '2026-12-19T04:10:00Z' })
  await page.route(url => url.pathname === '/api/v1/databases',
    route => route.fulfill({ json: inventory }))
  const detail = fivePlan()
  detail.plan.steps = detail.plan.steps.slice(0, 1)
  detail.plan.edges = []
  detail.coverage = detail.coverage.slice(0, 1)
  Object.assign(detail.plan, { origin: 'generator', origin_ref: 'review-pilot:3',
    created_by: 'review-pilot:' + 'cd'.repeat(32), evidence_expires_at: '2099-12-30T00:00:00Z' })
  const decisions = await routePlans(page, detail)
  const unrelated: string[] = []
  page.on('request', req => {
    const path = new URL(req.url()).pathname
    if (extra.test(path.replace(/^\/api\/v1\//, ''))) unrelated.push(path)
  })
  await page.goto(planURL)
  await expect(page.getByTestId('plan-stage-sql-1')).toContainText('CREATE INDEX')
  return { decisions, unrelated }
}

for (const [width, height] of [[390, 844], [1366, 768]]) {
  test('one scoped plan is readable on the first screen at ' + width, async ({ page }) => {
    await page.setViewportSize({ width, height })
    const { decisions, unrelated } = await setup(page)
    await page.evaluate(() => document.fonts.ready)
    const head = page.getByTestId('plan-header')
    await expect(head).toContainText('orders · Plan #7')
    await expect(head).toContainText('Awaiting approval')
    const sql = page.getByTestId('plan-stage-sql-1')
    const sqlBox = await sql.boundingBox()
    const details = await page.getByTestId('plan-view').boundingBox()
    console.log(JSON.stringify({ width, sqlBox, details, unrelated }))
    await page.screenshot({ path: 'focus-' + width + '.png' })
    await expect.soft(sql).toBeInViewport({ ratio: 1 })
    await expect.soft(head).toBeInViewport({ ratio: 1 })
    await expect(page.getByTestId('monitoring-context')).toBeInViewport()
    await expect(page.getByTestId('monitoring-context')).toContainText('Observation')
    const pageWidth = await page.evaluate(() => document.documentElement.scrollWidth)
    expect(pageWidth).toBeLessThanOrEqual(width)
    expect(unrelated).toEqual([])
    await expect(page.getByTestId('plan-stage-rollback-1')).toContainText('DROP INDEX')
    expect(decisions).toEqual([])
  })
}

test('read the plan help on a phone by keyboard without losing the selected request', async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 })
  const { decisions } = await setup(page)
  const help = page.getByRole('button', { name: 'Help for Changes' })
  await expect(help).toBeInViewport()
  await help.press('Enter')
  const dialog = page.getByRole('dialog', { name: 'Help for Changes' })
  await expect(dialog).toContainText(/approval/i)
  await expect(dialog).toContainText(/rollback/i)
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(help).toBeFocused()
  await expect(page.getByTestId('plan-header')).toContainText('orders · Plan #7')
  expect(decisions).toEqual([])
})

test('a linked plan can exit through tabs and browser Back', async ({ page }) => {
  const { decisions } = await setup(page)
  await page.getByTestId('actions-tab-plans').press('ArrowRight')
  await expect(page.getByTestId('actions-tab-recommendations')).toHaveAttribute(
    'aria-selected', 'true')
  await expect(page.getByTestId('actions-tab-recommendations')).toBeFocused()
  expect(page.url()).not.toContain('plan=7')
  await page.goBack()
  await expect(page.getByTestId('plan-header')).toContainText('orders · Plan #7')
  expect(decisions).toEqual([])
})

test('resizing during mobile help releases the page and keeps the selected plan', async ({
  page,
}) => {
  await page.setViewportSize({ width: 375, height: 844 })
  const { decisions } = await setup(page)
  const help = page.getByRole('button', { name: 'Help for Changes' })
  await help.click()
  await expect(page.getByRole('dialog', { name: 'Help for Changes' })).toBeVisible()
  await page.setViewportSize({ width: 768, height: 844 })
  await expect(page.locator('dialog[open]')).toHaveCount(0)
  const about = page.getByRole('button', { name: 'About this page' })
  await expect(about).toHaveAttribute('aria-expanded', 'true')
  await about.click()
  await expect(about).toHaveAttribute('aria-expanded', 'false')
  await expect(page.getByTestId('plan-header')).toContainText('orders · Plan #7')
  await page.setViewportSize({ width: 375, height: 844 })
  await expect(help).toBeVisible()
  await expect(page.locator('dialog[open]')).toHaveCount(0)
  expect(decisions).toEqual([])
})

test('an unavailable plan link never opens the same number elsewhere', async ({ page }) => {
  await mockAllAPIs(page)
  const calls: string[] = []
  page.on('request', req => {
    const path = new URL(req.url()).pathname
    if (path.includes('/api/v1/plans')) calls.push(path)
  })
  await page.goto(planURL)
  await expect(page.getByText(/linked database is unavailable/)).toBeVisible()
  await expect(page.getByRole('link', { name: 'Open the plan list' })).toBeVisible()
  expect(calls).toEqual([])
  await expect(page.getByTestId('plan-approval-actions')).toHaveCount(0)
})

for (const width of [320, 390, 1366]) {
  test('keeps the table name together and tabs readable at ' + width, async ({ page }) => {
    await page.setViewportSize({ width, height: width > 700 ? 768 : 844 })
    const { decisions } = await setup(page)
    const tabs = page.getByRole('tablist', { name: 'Change tasks' }).getByRole('tab')
    await expect(tabs).toHaveCount(6)
    for (const tab of await tabs.all()) await expect(tab).toBeInViewport({ ratio: 1 })
    const sql = page.getByTestId('plan-stage-sql-1')
    const lines = await sql.evaluate(el => {
      const range = new Range()
      const text = el.firstChild!
      const start = text.textContent!.indexOf('public.orders')
      range.setStart(text, start)
      range.setEnd(text, start + 'public.orders'.length)
      return range.getClientRects().length
    })
    expect(lines).toBe(1)
    const gate = page.getByTestId('plan-stage-1').getByText(/^Gate:/)
    const style = await gate.evaluate(el => {
      const font = parseFloat(getComputedStyle(el).fontSize)
      return { font, width: el.getBoundingClientRect().width }
    })
    expect(style.font).toBeGreaterThanOrEqual(13)
    expect(style.width).toBeLessThanOrEqual(670)
    expect(decisions).toEqual([])
  })
}
