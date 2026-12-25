import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs, mockAuthMe } from './fixtures'
import { fleetInventory } from './mocks/cases'

// Mirrors API inbox_observe_routes_test.go. The runtime queue has no observe-only records.
const coverage = '/api/v1/databases/discovered?view=coverage'
const destination = '#/manage-databases?tab=discovered&registration_id='
const exposure = {
  registration_id: '23', discovery_id: '9007199254740993', discovery_status: 'enrolled',
  tier: 'observe_only', enabled: true, name: 'checkout-preview', dbname: 'checkout',
  source: 'agent', owner: 'checkout-team', status: 'ok', swept_at: '2026-12-21T03:57:00Z',
  overdue: false, coverage_pct: 100, limited: false, exposure_findings: 2, ttl_state: 'active',
  urgency: 'high', next_action: 'review_exposure',
  reason: 'Exposure checks found access to review. Verify the grants with the owner.',
}
const expires = {
  ...exposure, name: 'docs-preview', dbname: 'docs', registration_id: '14', discovery_id: '801',
  urgency: 'review', next_action: 'review_ttl', exposure_findings: 0, ttl_state: 'due',
  expires_at: '2026-12-21T10:00:00Z', ttl_review: true,
  reason: 'Confirm with the current owner whether to retain this database.',
}
const snapshot = {
  as_of: '2026-12-21T04:00:00Z', members: [expires, exposure], partial: false,
  truncated: false, interval_seconds: 900, stale_after_seconds: 1800,
}

function runtime(n: number) {
  const view = fleetInventory()
  return {
    mode: 'meta', databases: view.databases.slice(0, n),
    summary: { ...view.summary, total_databases: n, total_warning: n * 2, healthy: n },
  }
}

async function visit(page: Page, count: number, feed = snapshot) {
  await mockAllAPIs(page)
  const routes: Record<string, unknown> = {
    '/api/v1/auth/me': { ...mockAuthMe, id: 8 },
    '/api/v1/databases': runtime(count),
    '/api/v1/onboarding': { databases: [] },
    '/api/v1/first-look': { databases: [] },
    '/api/v1/inbox': { items: [], total: 0, errors: [], lower_bound: false, truncated: false },
    '/api/v1/inbox/count': { total: count ? 0 : 2, errors: [], lower_bound: false },
    '/api/v1/inbox/seen': { seen_at: null },
    '/api/v1/outcomes': { rows: [], errors: [], truncated: false },
    '/api/v1/value': {},
  }
  await page.route(url => url.pathname in routes, route => route.fulfill({
    json: routes[new URL(route.request().url()).pathname],
  }))
  await page.route(url => url.pathname === '/api/v1/databases/discovered', route => {
    const id = new URL(route.request().url()).searchParams.get('registration_id')
    const members = feed.members.filter(m => !id || m.registration_id === id)
    return route.fulfill({ json: { ...feed, members } })
  })
  const requests: string[] = []
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.pathname.startsWith('/api/')) {
      requests.push(request.method() + ' ' + url.pathname + url.search)
    }
  })
  await page.goto('/#/')
  await expect(page.getByTestId(count ? 'inbox-page' : 'setup-wizard')).toBeVisible()
  if (count) await expect(page.getByTestId('database-picker')).toHaveValue('orders')
  await expect(page.getByText('Checking periodic visits…')).toHaveCount(0)
  await page.waitForLoadState('networkidle')
  return requests
}

for (const [width, height] of [[1366, 768], [390, 844]]) {
  for (const count of [0, 1]) {
    test(`review urgent periodic visit with ${count} runtimes at ${width}`, async ({ page }) => {
      await page.setViewportSize({ width, height })
      const requests = await visit(page, count)
      await page.screenshot({ path: `visits-${count}-${width}.png`, animations: 'disabled' })
      const card = page.getByTestId('periodic-visits')
      await expect(card).toBeVisible({ timeout: 2000 })
      await expect(card).toContainText('checkout-preview')
      await expect(card).toContainText(/read.only/i)
      await expect(card).toContainText(/access/i)
      await expect(card).toContainText(/2 .*review/i)
      const link = card.getByRole('link', { name: /checkout-preview/i })
      await expect(link).toHaveAttribute('href', destination + '23')
      await expect(link).toBeInViewport({ ratio: 1 })
      await expect(page.getByText(/no follow-up due/i)).toHaveCount(0)
      await expect(page.getByTestId('inbox-goal')).toHaveCount(0)
      const seen = () => requests.filter(r => r.includes('/databases/discovered'))
      expect(seen()).toEqual(['GET ' + coverage])
      if (width > 400) {
        await link.focus()
        await link.press('Enter')
      } else await link.click()
      await expect(page.getByTestId('discovered-table')).toContainText('checkout-preview')
      await expect(page.getByTestId('discovered-table')).not.toContainText('docs-preview')
      expect(seen()).toEqual(['GET ' + coverage, 'GET ' + coverage + '&registration_id=23'])
      expect(requests.filter(r => r.includes('/databases/managed'))).toEqual([])
      expect(requests.filter(r => !r.startsWith('GET '))).toEqual([])
    })
  }
}

test('small phone opens a reused name by its exact registration', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 })
  const target = {
    ...expires, registration_id: '1091', name: 'api-preview-january', status: 'failed',
    exposure_findings: null, limited: true, ttl_state: 'expired',
    expires_at: '2026-12-21T03:00:00Z',
  }
  const shadowed = { ...exposure, name: target.name, enabled: false, status: 'disabled' }
  const members = [shadowed, target]
  await mockAllAPIs(page)
  const requests: string[] = []
  await page.route('**/api/v1/**', route => {
    const req = route.request()
    const path = new URL(req.url())
    requests.push(req.method() + ' ' + path.pathname + path.search)
    if (path.pathname === '/api/v1/databases') return route.fulfill({ json: runtime(0) })
    if (path.pathname === '/api/v1/onboarding') return route.fulfill({ json: { databases: [] } })
    if (path.pathname === '/api/v1/databases/discovered') {
      const id = path.searchParams.get('registration_id')
      return route.fulfill({ json: { ...snapshot, partial: true,
        members: members.filter(m => !id || m.registration_id === id) } })
    }
    return route.fallback()
  })
  await page.goto('/#/')
  const card = page.getByTestId('periodic-visits')
  await expect(card).toContainText(target.name)
  await page.screenshot({ path: 'visits-0-320.png', animations: 'disabled' })
  await expect(card).toContainText(/expired/i)
  await expect(card).toContainText(/incomplete/i)
  await expect(card).toContainText(/read.only/i)
  const link = card.getByRole('link', { name: /api-preview-january/ })
  await expect(link).toHaveAttribute('href', destination + target.registration_id)
  await expect(link).toBeInViewport({ ratio: 1 })
  await link.click()
  await expect(page.getByTestId('discovered-table')).toContainText(target.name)
  expect(requests.filter(r => r.includes('/databases/discovered'))).toEqual([
    'GET ' + coverage, 'GET ' + coverage + '&registration_id=' + target.registration_id,
  ])
  expect(requests.filter(r => !r.startsWith('GET '))).toEqual([])
})

test('expiry at the snapshot instant opens the right evidence', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 740 })
  await page.addInitScript(() => localStorage.setItem('pg_sage_time_zone', 'utc'))
  const row = { ...expires, registration_id: '580', name: 'ingest-pr-7746',
    expires_at: snapshot.as_of, ttl_state: 'expired' }
  const requests = await visit(page, 1, { ...snapshot, members: [row] })
  const card = page.getByTestId('periodic-visits')
  await expect(card).toHaveText(/ingest-pr-7746.*keep.*Expired 2026-12-21 04:00 UTC/i)
  await expect(card).toContainText(/read.only/i)
  await expect(card).toContainText(/no automatic changes/i)
  await expect(page.getByText(/no follow-up due/i)).toHaveCount(0)
  const link = card.getByRole('link', { name: /ingest-pr-7746/ })
  await page.screenshot({ path: 'visits-1-360.png', animations: 'disabled' })
  await expect(link).toBeInViewport({ ratio: 1 })
  await expect(link).toHaveAttribute('href', destination + row.registration_id)
  await link.click()
  await expect(page.getByTestId('discovered-table')).toContainText(row.name)
  expect(requests.filter(r => r.includes('/databases/discovered'))).toEqual([
    'GET ' + coverage, 'GET ' + coverage + '&registration_id=' + row.registration_id,
  ])
  expect(requests.filter(r => !r.startsWith('GET '))).toEqual([])
})

test('phone separates the next review from orders controls and can open it', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  const requests = await visit(page, 1)
  const panel = page.getByTestId('periodic-visits')
  await expect(panel).toContainText(/high priority/i)
  await expect(panel).toContainText(/last visit/i)
  await expect(panel).toContainText(/separate from orders/i)
  await expect(panel).toContainText(/next.*docs-preview.*(expire|keep|retention)/i)
  const next = panel.getByRole('link', { name: /docs-preview/ })
  await expect(next).toBeInViewport({ ratio: 1 })
  await expect(next).toHaveAttribute('href', destination + '14')
  await next.focus()
  await next.press('Enter')
  const records = page.getByTestId('discovered-table')
  await expect(records).toContainText('docs-preview')
  await expect(records).not.toContainText('checkout-preview')
  expect(requests.filter(r => r.includes('/databases/discovered'))).toEqual([
    'GET ' + coverage, 'GET ' + coverage + '&registration_id=14',
  ])
  expect(requests.filter(r => !r.startsWith('GET '))).toEqual([])
})

test('explicit scope hides the handoff until the admin returns to All', async ({ page }) => {
  await page.setViewportSize({ width: 412, height: 915 })
  const risk = { ...exposure, registration_id: '668', name: 'inventory-qa-99',
    exposure_findings: 1 }
  const other = { ...expires, registration_id: '88', name: 'receipts-qa-14' }
  const requests = await visit(page, 1, { ...snapshot, members: [risk, other] })
  const panel = page.getByTestId('periodic-visits')
  const picker = page.getByTestId('database-picker')
  await expect(panel).toContainText(/inventory-qa-99.*1 access issue · Last visit/i)
  await page.goto('/#/?database=orders')
  await expect(panel).toHaveCount(0)
  await expect(page.getByTestId('inbox-goal')).toBeVisible()
  await expect(picker).toHaveValue('orders')
  await page.goto('/#/?tag=region%3Deast')
  await expect(page.getByTestId('needs-one-database')).toBeVisible()
  await expect(panel).toHaveCount(0)
  await page.goto('/#/?database=retired')
  await expect(page.getByTestId('scope-notice')).toContainText('retired')
  await expect(panel).toHaveCount(0)
  const seen = () => requests.filter(r => r.includes('/databases/discovered'))
  expect(seen()).toEqual(['GET ' + coverage])
  await picker.selectOption('all')
  const open = panel.getByRole('link', { name: /inventory-qa-99/ })
  await expect(open).toBeInViewport({ ratio: 1 })
  await expect(open).toHaveAttribute('href', destination + '668')
  await page.screenshot({ path: 'visits-1-412.png', animations: 'disabled' })
  await open.click()
  await expect(page.getByTestId('discovered-table')).toContainText('inventory-qa-99')
  expect(seen()).toEqual([
    'GET ' + coverage, 'GET ' + coverage, 'GET ' + coverage + '&registration_id=668',
  ])
  expect(requests.filter(r => !r.startsWith('GET '))).toEqual([])
})
