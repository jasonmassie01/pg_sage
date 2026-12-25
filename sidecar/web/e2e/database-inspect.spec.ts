import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs, mockAuthMe } from './fixtures'
import { fleetInventory, managedFleet } from './mocks/cases'
import { modelTier, packSHA, storedPack } from './mocks/workloadPacks'

// Same synthetic operator journey as the Fleet drill-down, with two visible targets.
// Scoped hooks should use the header inventory, even when its runtime is republished.
test.use({ timezoneId: 'America/Chicago' })

const db = '/api/v1/databases/orders'
const unknown = {
  database: 'orders', status: 'unknown', reason: 'clone.provider is none',
  advice: 'pg_sage cannot prove this database restores without a clone. ' +
    'Set clone.provider and grant it the permissions listed in docs/managed-clouds.md. ' +
    'Until then D7 keeps agent writes at L2.',
}
const grade = {
  latest: {
    database: 'orders', status: 'done', finished_at: '2026-12-21T03:40:00Z',
    grade: { overall: 'F', overall_score: 50, coverage_pct: 62.5, known_dimensions: 5 },
  },
}
const pack = { ...storedPack, built_at: '2026-12-21T04:25:00Z', built_by: 'on-call' }
const stamp = '2026-12-21T04:30:00Z'

async function inspection(page: Page) {
  await mockAllAPIs(page)
  const view = fleetInventory()
  Object.assign(view.databases[0].status, {
    collector_last_run: stamp, analyzer_last_run: stamp, collection_freshness: 'fresh',
    health_score: 85, health_reasons: ['3 warnings'], findings_critical: 0,
    findings_open: 4, findings_warning: 3,
  })
  const routes: Record<string, unknown> = {
    '/api/v1/auth/me': { ...mockAuthMe, id: 8 },
    '/api/v1/databases': view,
    '/api/v1/databases/managed': managedFleet,
    '/api/v1/fleet/lookalikes': { database: 'orders', lookalikes: [] },
    '/api/v1/fleet/health': { databases: {} },
    '/api/v1/snapshots/latest': { database: 'orders', snapshot: { tables: 32 } },
    [db + '/review/grade']: grade,
    [db + '/restore-drills']: unknown,
    [db + '/workload-packs']: { database: 'orders', packs: [pack] },
  }
  await page.route(url => url.pathname in routes, route => route.fulfill({
    json: routes[new URL(route.request().url()).pathname],
  }))
  await page.goto('/#/manage-databases')
  const orders = page.getByRole('row').filter({ hasText: 'orders' })
  await expect(orders).toContainText('4 open')
  const requests: string[] = []
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.pathname.startsWith('/api/')) {
      requests.push(request.method() + ' ' + url.pathname + url.search)
    }
  })
  await orders.getByRole('link', { name: 'Inspect database' }).click()
  return requests
}

async function capture(page: Page, width: number) {
  await expect(page.getByTestId('database-picker')).toHaveValue('orders')
  await expect(page.getByTestId('summary-health')).toContainText('85')
  await expect(page.getByTestId('grade-chip')).toContainText('Grade: F')
  await expect(page.getByTestId('recoverability-status')).toContainText('Unknown')
  await expect(page.getByTestId('evidence-packs')).toContainText('on-call')
  await expect(page.getByTestId('fleet-health-chart-empty')).toBeVisible()
  await page.screenshot({ path: `inspect-${width}.png`, animations: 'disabled' })
  await page.getByTestId('recoverability').screenshot({
    path: `recovery-${width}.png`, animations: 'disabled',
  })
  await page.getByTestId('evidence-packs').screenshot({
    path: `evidence-${width}.png`, animations: 'disabled',
  })
  await page.locator('.sage-main').evaluate(el => el.scrollTo(0, 0))
}

for (const [width, height] of [[1366, 768], [390, 844]]) {
  test('understand the score and follow a scoped issue link at ' + width, async ({ page }) => {
    await page.setViewportSize({ width, height })
    const requests = await inspection(page)
    await capture(page, width)
    const card = page.getByTestId('db-summary')
    await expect(card).toContainText('4 open')
    const issues = card.getByRole('link', { name: /issues/i })
    const review = card.getByRole('link', { name: /review/i })
    for (const item of [issues, review, card.getByTestId('summary-health'),
      card.getByTestId('summary-trust'), card.getByTestId('grade-context')]) {
      await expect(item).toBeInViewport({ ratio: 1 })
    }
    await expect(review).toHaveAttribute('href', '#/review?db=orders')
    await expect(card).toContainText('62.5%')
    await expect(card).toContainText('5 of 8')
    await expect(page.getByTestId('evidence-packs')).toContainText('2026-12-20 22:25 CST')
    expect(requests.filter(item => !item.startsWith('GET '))).toEqual([])
    expect(requests.filter(item => item.endsWith('/review/grade'))).toHaveLength(1)
    expect(requests.filter(item => item.endsWith('/api/v1/databases'))).toEqual([])
    const query = page.waitForRequest(req =>
      new URL(req.url()).pathname === '/api/v1/cases')
    await issues.press('Enter')
    expect(new URL((await query).url()).searchParams.get('database')).toBe('orders')
    await expect(page).toHaveURL(/#\/issues\?database=orders$/)
    await expect(page.getByTestId('database-picker')).toHaveValue('orders')
  })
}

async function reportingViewer(page: Page) {
  await mockAllAPIs(page)
  await page.addInitScript(() => localStorage.setItem('pg_sage_db', 'orders'))
  const view = fleetInventory(false)
  Object.assign(view.databases[1].status, {
    collection_freshness: 'stale', trust_level: 'observation',
    health_reasons: ['disconnected', 'collector stale 35m'],
    findings_open: 2, findings_critical: 1,
  })
  const root = '/api/v1/databases/reporting'
  const routes: Record<string, unknown> = {
    '/api/v1/auth/me': { user: 'viewer', role: 'viewer', id: 19 },
    '/api/v1/databases': view,
    '/api/v1/fleet/health': { databases: {
      orders: [{ health: 90, t: stamp }], reporting: [{ health: 0, t: stamp }],
    } },
    '/api/v1/fleet/lookalikes': { database: 'reporting', lookalikes: [] },
    [root + '/review/grade']: { latest: {
      database: 'reporting', status: 'partial', finished_at: stamp,
      grade: { overall: null, known_dimensions: 3, coverage_pct: 37.5 },
    } },
    [root + '/restore-drills']: { database: 'reporting', status: 'never_drilled' },
    [root + '/workload-packs']: { database: 'reporting', packs: [pack] },
  }
  const requests: string[] = []
  await page.route(url => url.pathname in routes, route => route.fulfill({
    json: routes[new URL(route.request().url()).pathname],
  }))
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.pathname.startsWith('/api/')) {
      requests.push(request.method() + ' ' + url.pathname + url.search)
    }
  })
  await page.goto('/#/database?database=reporting')
  return requests
}

test('a phone viewer inspects a stale database with incomplete evidence', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 })
  const requests = await reportingViewer(page)
  const card = page.getByTestId('db-summary')
  await expect(card).toContainText('Last known: 2 open issues · 1 critical')
  await expect(card).toContainText('3 of 8 areas graded, 4 needed')
  await expect(card).toContainText('Grade: Unknown')
  await expect(page.getByTestId('database-picker')).toHaveValue('reporting')
  const plot = page.getByTestId('fleet-health-chart')
  await expect(plot).toContainText('Health over time · reporting')
  await expect(plot).not.toContainText('orders')
  const evidence = page.getByTestId('evidence-packs')
  await expect(evidence).toContainText('2026-12-20 22:25 CST')
  await page.screenshot({ path: 'viewer-320.png', animations: 'disabled' })
  await expect(card.getByTestId('summary-trust')).toBeInViewport({ ratio: 1 })
  const scope = page.getByTestId('monitoring-context')
  await expect(scope.getByText(/changes.+disabled/i)).toBeInViewport({ ratio: 1 })
  await expect(scope.getByRole('status')).toBeInViewport({ ratio: 1 })
  await expect(scope.getByRole('status')).toContainText(/health/i)
  await expect(card.getByRole('link', { name: /issues/i })).toBeInViewport({ ratio: 1 })
  await expect(card.getByRole('link', { name: /review/i })).toBeInViewport({ ratio: 1 })
  await expect(card.getByTestId('grade-context')).toBeInViewport({ ratio: 1 })
  expect(await page.locator('.sage-main').evaluate(el => el.scrollWidth <= el.clientWidth))
    .toBe(true)
  await expect(page.getByTestId('pack-build')).toHaveCount(0)
  await expect(evidence.getByText('Download signed export')).toHaveCount(0)
  await page.getByRole('combobox', { name: 'Time zone' }).selectOption('utc')
  await expect(evidence).toContainText('2026-12-21 04:25 UTC')
  await expect(card.getByTestId('grade-context')).toContainText('2026-12-21 04:30 UTC')
  expect(requests.filter(item => !item.startsWith('GET ') || item.includes('orders'))).toEqual([])
  expect(requests.filter(item => item.includes('/review/grade'))).toHaveLength(1)
})

test('an admin verifies exactly what would leave before any export', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 })
  const requests = await inspection(page)
  const path = db + '/workload-packs/' + packSHA
  await page.route(url => url.pathname === path, route => route.fulfill({
    json: { ...modelTier, manifest: { ...modelTier.manifest, database: 'orders' } },
  }))
  const panel = page.getByTestId('evidence-packs')
  await expect(panel).toContainText(/redacted.+statistics.+charts/i)
  await expect(panel).toContainText(/signed export.+SQL text/i)
  const preview = panel.getByRole('button', { name: 'What would leave' })
  await expect(preview).toHaveAttribute('aria-expanded', 'false')
  expect(requests.filter(req => req.includes('tier=model'))).toEqual([])
  await preview.press('Enter')
  await expect(panel.getByTestId('model-tier-size')).toContainText('Names are shown')
  await panel.getByTestId('model-section-texts.json').locator('summary').click()
  await expect(panel.getByTestId('model-tier')).toContainText("token = '?'")
  await panel.getByTestId('model-tier').screenshot({ path: 'outbound-320.png' })
  const sql = panel.getByTestId('model-section-texts.json').locator('pre')
  expect(await sql.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
  expect(await page.locator('.sage-main').evaluate(el => el.scrollWidth <= el.clientWidth))
    .toBe(true)
  expect(requests.filter(req => req.includes('tier=model')))
    .toEqual(['GET ' + path + '?tier=model'])
  expect(requests.filter(req => !req.startsWith('GET ') || req.endsWith('/export'))).toEqual([])
  await panel.getByRole('button', { name: 'Hide' }).click()
  await expect(panel.getByTestId('model-tier')).toHaveCount(0)
})

test('a narrow phone can inspect a complete grade and no open issues', async ({ page }) => {
  await page.setViewportSize({ width: 347, height: 667 })
  await mockAllAPIs(page)
  const inventory = fleetInventory()
  Object.assign(inventory.databases[1].status, {
    collector_last_run: '2026-12-20T19:25:00Z', collection_freshness: 'fresh',
    health_score: 100, findings_open: 0, findings_critical: 0, findings_warning: 0,
    trust_level: 'observation',
  })
  await page.route('**/api/v1/auth/me', route =>
    route.fulfill({ json: { role: 'viewer', user: 'reader', id: 12 } }))
  await page.route('**/api/v1/databases', route => route.fulfill({ json: inventory }))
  await page.route('**/api/v1/databases/reporting/review/grade', route =>
    route.fulfill({ json: { latest: {
      database: 'reporting', status: 'done', finished_at: '2026-12-20T19:00:00Z',
      grade: { overall: 'A', overall_score: 95, coverage_pct: 100, known_dimensions: 8 },
    } } }))
  await page.goto('/#/database?database=reporting')
  const card = page.getByTestId('db-summary')
  await expect(card).toContainText('Grade: A')
  await expect(card).toContainText('8 of 8 areas graded')
  await expect(card).not.toContainText(/missing checks|last known/i)
  await expect(card).toContainText('0 open issues · 0 critical')
  await expect(card).toContainText('Health 100/100')
  await page.screenshot({ path: 'reporting-347.png', animations: 'disabled' })
  await expect(card.getByTestId('summary-trust')).toBeInViewport({ ratio: 1 })
  await expect(card.getByRole('link', { name: /issues/i })).toBeInViewport({ ratio: 1 })
  await expect(card.getByRole('link', { name: /review/i })).toBeInViewport({ ratio: 1 })
  await expect(card.getByTestId('grade-context')).toBeInViewport({ ratio: 1 })
  await expect(page.getByTestId('monitoring-context')).toContainText('13:25 CST')
})

for (const [width, height] of [[1366, 768], [390, 844]]) {
  test('inspect survives Back and opening a second tab at ' + width, async ({ page, context }) => {
    await page.setViewportSize({ width, height })
    const requests = await inspection(page)
    await expect(page.getByTestId('grade-chip')).toContainText('Grade: F')
    await expect(page).toHaveURL(/#\/database\?database=orders$/)
    await page.goBack()
    const orders = page.getByRole('row').filter({ hasText: 'orders' })
    const link = orders.getByRole('link', { name: 'Inspect database' })
    await expect(link).toHaveAttribute('href', '#/database?database=orders')
    const picker = page.getByTestId('database-picker')
    await picker.selectOption('reporting')
    await expect(picker).toHaveValue('reporting')
    // A new page has no page-level routes, so give it its own deterministic backend.
    const routes: Record<string, unknown> = {
      '/api/v1/auth/me': mockAuthMe,
      '/api/v1/databases': fleetInventory(),
      [db + '/review/grade']: grade,
    }
    const opened: string[] = []
    await context.route('**/api/**', route => {
      const request = route.request()
      const { pathname, search } = new URL(request.url())
      opened.push(request.method() + ' ' + pathname + search)
      return route.fulfill({ json: routes[pathname] ?? {} })
    })
    const next = context.waitForEvent('page')
    await link.click({ modifiers: ['Control'] })
    const tab = await next
    await tab.setViewportSize({ width, height })
    await expect(tab).toHaveURL(/#\/database\?database=orders$/)
    await expect(tab.getByTestId('database-picker')).toHaveValue('orders')
    await expect(tab.getByRole('link', { name: /open ledger for orders/i }))
      .toHaveAttribute('href', '#/ledger?database=orders')
    await expect(tab.getByTestId('grade-chip')).toContainText('Grade: F')
    await expect(picker).toHaveValue('reporting')
    await expect(page).toHaveURL(/#\/manage-databases$/)
    await tab.reload()
    await expect(tab.getByTestId('grade-chip')).toContainText('Grade: F')
    expect(opened.filter(item => item.endsWith('/review/grade')))
      .toEqual(['GET ' + db + '/review/grade', 'GET ' + db + '/review/grade'])
    expect(opened.some(item => item.includes('reporting'))).toBe(false)
    expect([...requests, ...opened].filter(item => !item.startsWith('GET '))).toEqual([])
    await tab.close()
  })
}
