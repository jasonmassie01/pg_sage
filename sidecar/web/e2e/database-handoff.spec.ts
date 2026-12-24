import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs, mockDatabases } from './fixtures'
import { routeInbox } from './mocks/inbox'
import { ledger, valueWithIncident } from './mocks/outcomes'
import { reviewGrade } from './mocks/review'
import { reviewScorecard } from './mocks/scorecard'

// These fixtures cover the operator's cross-page journey. The live API contract
// and concurrent decision tests run against PostgreSQL separately.
async function session(page: Page) {
  await mockAllAPIs(page)
  await routeInbox(page, { items: [], rows: [] })
  const routes: Record<string, unknown> = {
    '/api/v1/databases/primary/review/grade': {
      ...reviewGrade(), viewed_at: '2026-11-16T09:00:00Z',
    },
    '/api/v1/databases/primary/review/scorecard': reviewScorecard(),
    '/api/v1/value': valueWithIncident,
  }
  await page.route(url => url.pathname in routes, route =>
    route.fulfill({ json: routes[new URL(route.request().url()).pathname] }))
  await page.route(url => url.pathname === '/api/v1/outcomes' &&
    !url.searchParams.has('view'), route => route.fulfill({ json: ledger }))
  const reads: string[] = []
  const writes: string[] = []
  page.on('request', request => {
    const { pathname, search } = new URL(request.url())
    if (!pathname.startsWith('/api/v1/')) return
    if (request.method() !== 'GET') writes.push(pathname + search)
    else if (/\/(inbox|inbox\/seen|outcomes|value|review\/grade)$/.test(pathname)) {
      reads.push(pathname + search)
    }
  })
  return { reads, writes }
}

async function widthCheck(page: Page, width: number) {
  await page.evaluate(() => document.fonts.ready)
  const size = await page.evaluate(() => Math.max(document.documentElement.scrollWidth,
    document.querySelector('.sage-main')?.scrollWidth ?? 0))
  expect(size).toBeLessThanOrEqual(width)
}

for (const [width, height] of [[1366, 768], [390, 844], [375, 812]]) {
  test('one database from grade to ledger to decision and value at ' + width, async ({ page }) => {
    await page.setViewportSize({ width, height })
    const { reads, writes } = await session(page)
    await page.goto('/#/database?database=primary')
    const review = page.getByRole('link', { name: /open review for primary/i })
    const outcomes = page.getByRole('link', { name: 'Open ledger for primary' })
    await expect(review).toHaveAttribute('href', '#/review?db=primary')
    await expect(outcomes).toHaveAttribute('href', '#/ledger?database=primary')
    await widthCheck(page, width)
    await review.focus()
    await page.keyboard.press('Tab')
    await expect(outcomes).toBeFocused()
    await page.keyboard.press('Control+k')
    const palette = page.getByTestId('command-palette-input')
    await expect(palette).toBeFocused()
    await palette.press('Escape')
    await expect(outcomes).toBeFocused()
    await page.keyboard.press('Enter')
    await expect(page.getByTestId('ledger-summary')).toContainText('1')
    expect(reads).toContain('/api/v1/outcomes?since=24h&database=primary')
    await widthCheck(page, width)
    await page.keyboard.press('Control+k')
    await palette.fill('Go to Review')
    await palette.press('Enter')
    await expect(page).toHaveURL(/#\/advanced\/checkup\?database=primary$/)
    const inbox = page.getByRole('link', { name: 'Approve in the Inbox' })
    await expect(inbox).toHaveAttribute('href', '#/?database=primary')
    await widthCheck(page, width)
    await inbox.press('Enter')
    await expect(page.getByTestId('inbox-page')).toBeVisible()
    const value = page.getByRole('link', { name: 'Open Value' })
    await expect(value).toHaveAttribute('href', '#/ledger?section=value&database=primary')
    expect(reads).toContain('/api/v1/inbox?attention=true&database=primary')
    await widthCheck(page, width)
    await value.press('Enter')
    await expect(page.getByTestId('value-page')).toBeVisible()
    await expect(page.getByTestId('ledger-value')).toHaveJSProperty('open', true)
    await widthCheck(page, width)
    expect(reads.some(url => url.includes('replica'))).toBe(false)
    expect(writes.filter(url => url !== '/api/v1/inbox/seen?database=primary')).toEqual([])
  })
}

for (const path of ['/review?db=retired', '/ledger?database=retired', '/?database=retired',
  '/database?database=retired']) {
  test('a retired target stays blocked until explicitly replaced on ' + path, async ({ page }) => {
    await page.setViewportSize({ width: 375, height: 812 })
    const { reads, writes } = await session(page)
    await page.route(url => url.pathname === '/api/v1/databases', route =>
      route.fulfill({ json: { total: 1, databases: mockDatabases.databases.slice(0, 1),
        summary: { ...mockDatabases.summary, total_databases: 1, healthy: 1 } } }))
    await page.goto('/#' + path)
    const alert = page.getByTestId('database-link-unavailable')
    await expect(alert).toBeVisible()
    await widthCheck(page, 375)
    expect(reads).toEqual([])
    expect(writes).toEqual([])
    const recovery = alert.getByRole('link', { name: 'Open primary' })
    const next = path.startsWith('/review') ? '/advanced/checkup' : path.split('?')[0]
    await expect(recovery).toHaveAttribute('href', '#' + next + '?database=primary')
    await recovery.press('Enter')
    await expect(alert).toHaveCount(0)
    const view = path.startsWith('/review') ? 'grade-card'
      : path.startsWith('/ledger') ? 'ledger-summary'
        : path.startsWith('/database') ? 'grade-chip' : 'inbox-page'
    if (view === 'grade-card') {
      const previous = page.getByText('Previous scoring and detailed evidence')
      await expect(page.getByTestId(view)).not.toBeVisible()
      await previous.press('Enter')
    }
    await expect(page.getByTestId(view)).toBeVisible()
    await expect.poll(() => page.evaluate(() => localStorage.getItem('pg_sage_db')))
      .toBe('primary')
    await page.reload()
    if (view === 'grade-card') {
      const previous = page.getByText('Previous scoring and detailed evidence')
      await expect(page.getByTestId(view)).not.toBeVisible()
      await previous.press('Enter')
    }
    await expect(page.getByTestId(view)).toBeVisible()
    expect(reads.some(url => url.includes('retired'))).toBe(false)
  })
}
