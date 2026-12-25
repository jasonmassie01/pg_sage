// Keep the server, 50-row page size and mounted controls realistic. The existing React
// Profiler assertion is the timing gate. Browser frame timings are diagnostic only.
import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs, mockAuthMe } from './fixtures'

const managed = Array.from({ length: 500 }, (_, i) => ({
  id_text: String(i + 1), removal_key: (i + 1).toString(16).padStart(64, '0'),
  id: i + 1, name: `worker-${String(i + 1).padStart(3, '0')}`, host: 'cluster.example.test',
  port: 5432, database_name: 'app', trust_level: 'advisory', execution_mode: 'approval',
  enabled: true, tags: {},
}))
const runtime = managed.map(({ id, name }) => ({
  id, database_id: id, name, tags: [], status: {
    connected: true, health_score: 90, findings_open: 0, findings_critical: 0,
  },
}))
const summary = { total_databases: 500, healthy: 500, degraded: 0,
  total_critical: 0, total_warning: 0, emergency_stopped: false }

async function openFleet(page: Page) {
  await mockAllAPIs(page)
  const writes: string[] = []
  await page.route('**/api/v1/databases**', route => {
    if (route.request().method() !== 'GET') {
      writes.push(route.request().method())
      return route.fulfill({ status: 405 })
    }
    const url = new URL(route.request().url())
    if (url.pathname.endsWith('/managed')) return route.fulfill({ json: { databases: managed } })
    if (!url.searchParams.has('sort')) {
      return route.fulfill({ json: { summary, databases: runtime } })
    }
    const start = Number(url.searchParams.get('cursor'))
    const end = start + Number(url.searchParams.get('limit'))
    return route.fulfill({ json: { mode: 'fleet', summary, total: 500, total_capped: false,
      databases: runtime.slice(start, end), next_cursor: end < 500 ? String(end) : '' } })
  })
  await page.goto('/#/manage-databases')
  await expect(page.getByTestId('db-row')).toHaveCount(50)
  return writes
}

// Start in Chromium after locating the button, then wait for a frame with the expected
// DOM and a second frame to include style, layout and one opportunity to paint.
async function timeUpdate(page: Page, button: string, selector: string, count: number) {
  return page.getByTestId(button).evaluate((node, args) => {
    if (!(node instanceof HTMLElement)) throw new Error('No fleet control')
    const start = performance.now()
    node.click()
    return new Promise<number>((resolve, reject) => {
      function check() {
        if (document.querySelectorAll(args.selector).length === args.count) {
          requestAnimationFrame(() => resolve(Math.round(performance.now() - start)))
        } else if (performance.now() - start > 10000) {
          reject(new Error(`Expected ${args.count} ${args.selector}`))
        } else requestAnimationFrame(check)
      }
      requestAnimationFrame(check)
    })
  }, { selector, count })
}

test('page through 500 rows and select or clear them without changing a database',
  async ({ page }) => {
    const writes = await openFleet(page)
    const pages = []
    for (let count = 100; count <= 500; count += 50) {
      pages.push(await timeUpdate(page, 'db-load-more', '[data-testid="db-row"]', count))
    }
    const checked = '[data-testid="db-select"]:checked'
    const select = await timeUpdate(page, 'db-select-all', checked, 500)
    await expect(page.getByTestId('db-bulk-count')).toHaveText('500 selected')
    const clear = await timeUpdate(page, 'db-bulk-clear', checked, 0)
    console.log('fleet browser (ms)', JSON.stringify({ pages, select, clear }))
    await expect(page.getByTestId('db-bulk-count')).toHaveCount(0)
    await expect(page.getByTestId('db-row')).toHaveCount(500)
    await expect(page.getByTestId('db-select')).toHaveCount(500)
    await expect(page.getByTestId('db-row').last()).toContainText('worker-500')
    await expect(page.getByTestId('db-load-more')).toHaveCount(0)
    expect(writes).toEqual([])
  })

test('a narrow screen supports keyboard selection and opening Why not? on the same row',
  async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    const writes = await openFleet(page)
    const reads: string[] = []
    await page.route('**/api/v1/whynot?*', route => {
      const database = new URL(route.request().url()).searchParams.get('database')
      reads.push(String(database))
      return route.fulfill({ json: { database, failing: [], links: [] } })
    })
    const row = page.getByTestId('db-row').last()
    const input = row.getByRole('checkbox', { name: 'Select worker-050' })
    await input.press('Space')
    await expect(input).toBeChecked()
    await page.keyboard.press('Tab')
    await expect(row.getByTestId('runtime-inspect')).toBeFocused()
    await page.keyboard.press('Tab')
    const why = row.getByRole('button', { name: 'Why not?' })
    await expect(why).toBeFocused()
    await page.keyboard.press('Enter')
    await expect(page.getByTestId('why-not-panel')).toBeVisible()
    const summary = page.getByTestId('why-not-summary')
    await expect(summary).toBeVisible()
    const bounds = await summary.evaluate(node => {
      const { left, right } = node.getBoundingClientRect()
      return { left, right }
    })
    expect(bounds.left).toBeGreaterThanOrEqual(0)
    expect(bounds.right).toBeLessThanOrEqual(390)
    expect(reads).toEqual(['worker-050'])
    await expect(input).toBeChecked()
    await expect(why).toHaveAttribute('aria-expanded', 'true')
    await why.press('Enter')
    await expect(page.getByTestId('why-not-panel')).toHaveCount(0)
    expect(writes).toEqual([])
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390)
    await expect(page.getByTestId('db-select-all')).toHaveJSProperty('indeterminate', true)
    const size = await input.evaluate(node => node.getBoundingClientRect().width)
    expect(size).toBeGreaterThanOrEqual(24)
  })

for (const role of ['viewer', 'operator']) {
  test(`a ${role} opening the direct URL cannot fetch or edit registrations`, async ({ page }) => {
    await mockAllAPIs(page)
    await page.route('**/api/v1/auth/me', route => route.fulfill({ json: { ...mockAuthMe, role } }))
    const access: string[] = []
    await page.route('**/api/v1/databases/managed**', route => {
      access.push(route.request().method())
      return route.fulfill({ status: 403 })
    })
    await page.goto('/#/manage-databases')
    await expect(page.getByTestId('access-denied')).toBeVisible()
    await expect(page.getByTestId('db-edit-button')).toHaveCount(0)
    await expect(page.getByTestId('db-select-all')).toHaveCount(0)
    expect(access).toEqual([])
  })
}

test('Fleet explains decisions on a phone without changing scope or granting access',
  async ({ page }) => {
    await page.setViewportSize({ width: 320, height: 780 })
    const writes = await openFleet(page)
    const tabs = page.getByTestId('fleet-tabs')
    for (const tab of await tabs.getByRole('tab').all()) {
      const lines = await tab.evaluate(el => {
        const range = document.createRange()
        range.selectNodeContents(el)
        return new Set([...range.getClientRects()].map(rect => rect.top)).size
      })
      expect(lines, await tab.innerText()).toBe(1)
    }
    const help = page.locator('summary').filter({ hasText: 'How Fleet decisions work' })
    const body = page.getByTestId('fleet-help')
    await expect(help).toBeVisible()
    await expect(body).toBeHidden()
    await help.press('Enter')
    await expect(body).toBeVisible()
    await expect(body).toContainText('Effective trust')
    await expect(body).toContainText('Emergency stop')
    await expect(body).toContainText('Why not?')
    await expect(body).toContainText('unknown')
    await expect(body).toContainText('token')
    await help.press('Escape')
    await expect(body).toBeHidden()
    await expect(help).toBeFocused()
    const first = page.getByTestId('db-row').first()
    await expect(first.getByTestId('runtime-stop')).toHaveText('unknown')
    expect(writes).toEqual([])
  })

test('scan a wide row without splitting the name, status or action group',
  async ({ page }) => {
    await page.setViewportSize({ width: 1920, height: 900 })
    const writes = await openFleet(page)
    const first = page.getByTestId('db-row').first()
    const spans = await first.evaluate(row => {
      const centers = [...row.querySelectorAll('.fleet-actions > *, .fleet-explore a')]
        .map(node => {
          const box = node.getBoundingClientRect()
          return box.top + box.height / 2
        })
      const wrap = [...row.querySelectorAll('.fleet-name, .fleet-status, .fleet-issues')]
        .filter(node => {
          const range = document.createRange()
          range.selectNodeContents(node)
          return range.getClientRects().length > 1
        })
      return { count: centers.length, spread: Math.max(...centers) - Math.min(...centers),
        wrapped: wrap.map(n => n.textContent) }
    })
    expect(spans.count).toBe(6)
    expect(spans.spread).toBeLessThanOrEqual(3)
    expect(spans.wrapped).toEqual([])
    expect(writes).toEqual([])
  })

test('separate Edit from Delete on a small touch screen', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 780 })
  const writes = await openFleet(page)
  const first = page.getByTestId('db-row').first()
  const edit = await first.getByTestId('db-edit-button').boundingBox()
  const del = await first.getByTestId('db-delete-button').boundingBox()
  if (!edit || !del) throw new Error('Expected both controls')
  expect(Math.max(del.x - edit.x - edit.width, del.y - edit.y - edit.height))
    .toBeGreaterThanOrEqual(12)
  expect(Math.min(edit.height, del.height)).toBeGreaterThanOrEqual(44)
  expect(del.x + del.width).toBeLessThanOrEqual(320)
  expect(writes).toEqual([])
})

for (const width of [320, 375, 390, 768, 1366, 1920]) {
  test(`one ${width}px row keeps its identity, status and controls together`, async ({ page }) => {
    await page.setViewportSize({ width, height: width < 768 ? 844 : 768 })
    const writes = await openFleet(page)
    const table = page.getByTestId('databases-table')
    const row = page.getByTestId('db-row').first()
    await expect(row.getByRole('checkbox', { name: 'Select worker-001' })).toBeVisible()
    await expect(row.getByTestId('runtime-connection')).toHaveText('connected')
    await expect(row.getByTestId('runtime-health')).toContainText('90')
    await expect(row.getByTestId('runtime-inspect'))
      .toHaveAttribute('href', '#/database?database=worker-001')
    await expect(table.getByRole('button', { name: /Health/ })).toBeVisible()
    await row.evaluate(el => el.scrollIntoView({ block: 'center', inline: 'start' }))
    const clipped = await row.evaluate(el => {
      const box = el.closest('.fleet-scroll')?.getBoundingClientRect()
      if (!box) throw new Error('Missing database list')
      return [...el.querySelectorAll('td, button, a, input')].filter(node => {
        const bounds = node.getBoundingClientRect()
        return bounds.width && (bounds.left < box.left || bounds.right > box.right ||
          bounds.top < 0 || bounds.bottom > innerHeight)
      }).map(node => node.textContent || node.getAttribute('aria-label'))
    })
    expect(clipped).toEqual([])
    await expect(row.getByTestId('db-test-button')).toBeEnabled()
    expect(writes).toEqual([])
  })
}

for (const width of [390, 1366, 1920]) {
  test(`removal at ${width}px stays separate and returns to the same registration`,
    async ({ page }) => {
      await page.setViewportSize({ width, height: 844 })
      const writes = await openFleet(page)
      const row = page.getByTestId('db-row').nth(1)
      const edit = await row.getByTestId('db-edit-button').boundingBox()
      const button = row.getByTestId('db-delete-button')
      const del = await button.boundingBox()
      if (!edit || !del) throw new Error('Both management controls must be present')
      expect(Math.max(del.x - edit.x - edit.width, del.y - edit.y - edit.height))
        .toBeGreaterThanOrEqual(12)
      await button.press('Enter')
      const dialog = page.getByRole('dialog', { name: 'Remove from Fleet?' })
      await expect(dialog).toContainText('worker-002')
      await expect(dialog).toContainText('cluster.example.test:5432/app')
      await expect(dialog.getByRole('button', { name: 'Cancel' })).toBeFocused()
      await page.keyboard.press('Tab')
      await expect(page.getByTestId('delete-confirm-yes')).toBeFocused()
      await page.keyboard.press('Escape')
      await expect(button).toBeFocused()
      expect(writes).toEqual([])
    })
}

test('a stale removal cannot be repeated from an open dialog', async ({ page }) => {
  const writes = await openFleet(page)
  const checks: string[] = []
  await page.route('**/api/v1/databases/managed/2', route => {
    checks.push(route.request().method() + ' ' + route.request().headers()['if-match'])
    return route.fulfill({ status: 412, json: { error: 'registration changed' } })
  })
  const button = page.getByTestId('db-row').nth(1).getByTestId('db-delete-button')
  await button.click()
  await page.getByTestId('delete-confirm-yes').click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.getByRole('alert')).toContainText('Registration changed')
  await expect(page.getByTestId('delete-confirm-yes')).toHaveCount(0)
  await page.keyboard.press('Escape')
  await expect(button).toBeFocused()
  expect(checks).toEqual(['DELETE "' + managed[1].removal_key + '"'])
  expect(writes).toEqual([])
})

test('refresh an uncertain removal by reading Fleet without repeating the request',
  async ({ page }) => {
    const writes = await openFleet(page)
    const calls: string[] = []
    await page.route('**/api/v1/databases/managed/1', route => {
      calls.push(route.request().method())
      return route.abort('failed')
    })
    await page.route('**/api/v1/databases/managed', route => {
      calls.push(route.request().method())
      return route.fulfill({ json: { databases: managed.slice(1) } })
    })
    await page.getByTestId('db-row').first().getByTestId('db-delete-button').click()
    const dialog = page.getByRole('dialog')
    await dialog.getByTestId('delete-confirm-yes').click()
    await expect(dialog.getByRole('alert')).toContainText('Removal unconfirmed')
    await dialog.getByRole('button', { name: 'Refresh Fleet' }).click()
    await expect(dialog).toHaveCount(0)
    await expect(page.getByTestId('db-row').first()).toContainText('worker-002')
    expect(calls).toEqual(['DELETE', 'GET'])
    expect(writes).toEqual([])
  })
