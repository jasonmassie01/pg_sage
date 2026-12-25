import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { routeTrust, selfRow, trustBody } from './mocks/trust'

// The trust API returns one row per database, family and class. Keep one
// uncommon restriction last to measure the effort of finding it on a phone.
const watch = () => Array.from({ length: 36 }, (_, i) => ({
  ...selfRow(false), class: i === 0 ? 'vacuum' : 'maintenance_' + String(i),
  level: 'L1', effective: 'L1', supported: 'L1', evidence: {}, last_change: {},
  mode: 'observes', mode_because: ['trust ceiling observation'],
}))

function mixed() {
  const rows = watch()
  return [
    { ...rows[0], pending: { id: '44444444-4444-4444-8444-444444444444',
      from: 'L1', to: 'L2' } },
    { ...rows[1], mode: 'acts_then_tells', mode_because: ['earned level L3'],
      level: 'L3', effective: 'L3' },
    { ...rows[2], mode: 'acts_in_window', mode_because: ['maintenance window'],
      level: 'L3', effective: 'L3' },
    ...rows.slice(3, -1),
    { ...selfRow(true), family: 'tuning', class: 'index_create', mode: 'asks_first',
      mode_because: ['earned level L2'] },
  ]
}

async function open(page: Page, rows: unknown[]) {
  await mockAllAPIs(page)
  await routeTrust(page, () => ({ json: trustBody(rows) }))
  const writes: string[] = []
  page.on('request', request => {
    if (request.method() !== 'GET' && request.url().includes('/api/v1/sre/autonomy')) {
      writes.push(request.method())
    }
  })
  await page.goto('/#/autonomy')
  await expect(page.getByTestId('autonomy-waiting')).toBeVisible()
  return writes
}

async function measure(page: Page, label: string) {
  const dimensions = await page.getByTestId('autonomy-hub').evaluate(hub => {
    const pos = (id: string) => hub.querySelector(`[data-testid="${id}"]`)
      ?.getBoundingClientRect()
    const width = (el: Element) => el.scrollWidth - el.clientWidth
    return { start: hub.getBoundingClientRect().y,
      answer: pos('autonomy-answer')?.bottom,
      handoff: pos('autonomy-handoff')?.bottom,
      waiting: pos('autonomy-waiting')?.y,
      overflow: Math.max(0, ...Array.from(hub.querySelectorAll('.overflow-x-auto'), width)),
      pageOverflow: width(document.documentElement),
      rows: hub.querySelectorAll('[data-testid^="trust-row-"]').length }
  })
  console.log(label, JSON.stringify(dimensions))
  await test.info().attach(label, { body: await page.screenshot(), contentType: 'image/png' })
  return dimensions
}

test.describe('First day on a phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true })
  test('learn whether to intervene before reading any row', async ({ page }) => {
    const writes = await open(page, watch())
    const box = await measure(page, 'phone-watch')
    const answer = page.getByTestId('autonomy-answer')
    await expect(answer).toContainText('Watch only')
    await expect(answer).toContainText('36 classes')
    await expect(page.getByTestId('autonomy-handoff')).toContainText('No promotions waiting')
    expect(box.answer).toBeLessThanOrEqual(844)
    expect(box.handoff).toBeLessThanOrEqual(844)
    expect(box.overflow).toBe(0)
    expect(box.pageOverflow).toBe(0)
    await page.getByRole('button', { name: 'Explore 36 classes' }).tap()
    const search = page.getByRole('searchbox', { name: 'Find a class' })
    await search.fill('vacuum')
    await expect(page.locator('[data-testid^="trust-row-"]')).toHaveCount(1)
    await page.getByRole('button', { name: 'Clear filters' }).tap()
    await expect(page.locator('[data-testid^="trust-row-"]')).toHaveCount(36)
    expect(writes).toEqual([])
  })

  test('one tap isolates the exception, another opens the evidence', async ({ page }) => {
    const writes = await open(page, mixed())
    const box = await measure(page, 'phone-mixed')
    expect(box.handoff).toBeLessThanOrEqual(844)
    const limits = page.getByRole('button', { name: '1 limited' })
    expect((await limits.boundingBox())?.height).toBeGreaterThanOrEqual(40)
    await limits.tap()
    const row = page.getByTestId('trust-row-orders-tuning-index_create')
    await expect(page.locator('[data-testid^="trust-row-"]')).toHaveCount(1)
    await row.locator('summary').tap()
    await expect(row.getByTestId('trust-major-cap')).toBeVisible()
    await expect(row.getByTestId('trust-evidence')).toContainText('7 improved')
    await row.scrollIntoViewIfNeeded()
    const detail = await measure(page, 'phone-evidence')
    expect(detail.overflow).toBe(0)
    expect(detail.pageOverflow).toBe(0)
    expect(await row.evaluate(el => el.scrollWidth - el.clientWidth)).toBe(0)
    expect(writes).toEqual([])
  })
})

test('keyboard can inspect decisions and evidence without approving', async ({ page }) => {
  const writes = await open(page, mixed())
  const go = page.getByRole('button', { name: 'Go to waiting promotions' })
  await go.focus()
  await go.press('Enter')
  await expect(page.getByRole('region', { name: 'Waiting promotions' })).toBeFocused()
  await expect(page.getByRole('button', { name: 'Approve' })).toHaveCount(1)
  await page.getByRole('button', { name: '1 limited' }).press('Space')
  const row = page.getByTestId('trust-row-orders-tuning-index_create')
  const toggle = row.locator('summary')
  await toggle.focus()
  await toggle.press('Enter')
  await expect(row.getByTestId('trust-evidence')).toBeVisible()
  await toggle.press('Enter')
  await expect(row.getByTestId('trust-evidence')).not.toBeVisible()
  expect(writes).toEqual([])
})

test('follow a pending class across a narrow screen and a long server reason', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 820 })
  const token = 'external_condition_'.repeat(14)
  const rows = watch()
  const writes = await open(page, [...rows.slice(0, -1), {
    ...rows[35], mode_because: [token], pending: { id: 'id-35', from: 'L1', to: 'L2' },
  }])
  const show = page.getByRole('button', { name: 'Promotion evidence' })
  await show.click()
  const summary = page.getByTestId('trust-row-orders-hygiene-maintenance_35').locator('summary')
  await expect(summary).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByTestId('trust-mode-because')).toHaveText(token)
  const box = await measure(page, 'narrow')
  expect(box.pageOverflow).toBe(0)
  expect(box.rows).toBe(1)
  expect(writes).toEqual([])
})

test('desktop links to actual outcomes without asking for permission', async ({ page }) => {
  const writes = await open(page, mixed())
  await measure(page, 'desktop')
  await page.getByRole('link', { name: 'Outcomes', exact: true }).click()
  await expect(page.locator('h1')).toHaveText('Outcome ledger')
  expect(writes).toEqual([])
})
