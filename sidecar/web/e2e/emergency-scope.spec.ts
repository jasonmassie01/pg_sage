import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs, mockAuthMe } from './fixtures'
import { fleetDatabase, fleetInventory } from './mocks/cases'
import { controlVisibility, setHidden } from './mocks/shell'

const longName = 'orders_' + 'a'.repeat(56)
const at = '2026-12-19T12:00:00.000000421Z'
const runtime = '1'.repeat(64)

async function mockScope(page: Page, name: string, stopped = false) {
  await mockAllAPIs(page)
  const view = fleetInventory()
  Object.assign(view.databases[0], { name, emergency_stopped: stopped, registration_key: runtime,
    ...(stopped ? { emergency_stopped_at: at, stop_key: 'k1',
      emergency_stopped_by: 'lead' } : {}) })
  Object.assign(view.summary, { emergency_stopped: stopped, fleet_stopped: false })
  const requests: { path: string, body: string | null }[] = []
  await page.route('**/api/v1/auth/me', route =>
    route.fulfill({ json: { ...mockAuthMe, id: 8 } }))
  await page.route(url => url.pathname === '/api/v1/databases',
    route => route.fulfill({ json: view }))
  await page.route(url => /^\/api\/v1\/(?:emergency-stop|resume)$/.test(url.pathname), route => {
    const req = route.request()
    const path = new URL(req.url())
    requests.push({ path: path.pathname + path.search, body: req.postData() })
    return route.fulfill({ status: 409, json: { error: 'Scope changed, refresh first' } })
  })
  await page.goto('/#/changes?database=' + name)
  await expect(page.getByTestId('database-picker')).toHaveValue(name)
  return requests
}

for (const [width, height] of [[320, 640], [390, 844], [1366, 768]]) {
  test('stop names its scope and Escape returns to the button at ' + width, async ({ page }) => {
    await page.setViewportSize({ width, height })
    const name = width === 320 ? longName : 'orders'
    const requests = await mockScope(page, name)
    const button = page.getByTestId('header-emergency-stop')
    await expect(button).toHaveText('Stop changes on ' + name)
    await expect(button).toBeInViewport({ ratio: 1 })
    await button.press('Enter')
    const dialog = page.getByRole('alertdialog', { name: 'Stop pg_sage changes on ' + name + '?' })
    await expect(dialog).toBeInViewport({ ratio: 1 })
    await expect(dialog).toContainText(/PostgreSQL stays online/i)
    const box = await dialog.boundingBox()
    if (!box) throw new Error('Missing stop confirmation')
    expect(Math.abs(width - 2 * box.x - box.width)).toBeLessThan(3)
    expect(Math.abs(height - 2 * box.y - box.height)).toBeLessThan(3)
    const confirm = dialog.getByRole('button', { name: 'Confirm stop' })
    const cancel = dialog.getByRole('button', { name: 'Cancel' })
    await expect(cancel).toBeFocused()
    await expect(confirm).toBeInViewport({ ratio: 1 })
    await expect(cancel).toBeInViewport({ ratio: 1 })
    await page.screenshot({ path: 'stop-' + width + '.png' })
    expect(await dialog.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
    const spill = await page.locator('.sage-main').evaluate(el => {
      if (el.scrollWidth <= el.clientWidth) return []
      return [el, ...el.querySelectorAll('*')].filter(node =>
        node.getBoundingClientRect().right > innerWidth || node.scrollWidth > node.clientWidth
      ).map(node => [
        node.tagName, node.getAttribute('data-testid'), node.className.toString().slice(0, 44),
        node.scrollWidth, node.clientWidth,
      ]).slice(0, 20)
    })
    expect(spill).toEqual([])
    await page.keyboard.press('Shift+Tab')
    await expect(confirm).toBeFocused()
    await page.keyboard.press('Tab')
    await expect(cancel).toBeFocused()
    await page.keyboard.press('Escape')
    await expect(dialog).toHaveCount(0)
    await expect(button).toBeFocused()
    expect(requests).toEqual([])
  })
}

test('a hash change cannot turn an individual stop into a fleet request', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  const requests = await mockScope(page, 'orders')
  await page.getByTestId('header-emergency-stop').click()
  await expect(page.getByRole('alertdialog')).toBeInViewport()
  await page.goto('/#/changes?database=reporting')
  await expect(page.getByTestId('database-picker')).toHaveValue('reporting')
  await expect(page.locator('dialog[open]')).toHaveCount(0)
  await expect(page.getByTestId('header-emergency-stop')).toContainText('reporting')
  expect(requests).toEqual([])
})

test('a resume conflict preserves the stop without resending or rounding the identity',
  async ({ page }) => {
    await page.setViewportSize({ width: 320, height: 640 })
    const requests = await mockScope(page, longName, true)
    const button = page.getByTestId('header-emergency-resume')
    await expect(button).toBeVisible()
    await button.click()
    const dialog = page.getByRole('alertdialog')
    await expect(dialog).toContainText('lead')
    await expect(dialog).toBeInViewport({ ratio: 1 })
    await expect(dialog.getByRole('button', { name: 'Cancel' })).toBeFocused()
    const submit = dialog.getByRole('button', { name: 'Confirm resume' })
    await expect(submit).toBeInViewport({ ratio: 1 })
    await submit.click()
    await expect(page.getByText('Scope changed, refresh first')).toBeVisible()
    await expect(page.getByTestId('emergency-stop-badge')).toContainText('STOPPED')
    expect(requests).toHaveLength(1)
    expect(requests[0].path).toBe('/api/v1/resume?database=' + longName)
    const body: unknown = JSON.parse(requests[0].body ?? 'null')
    expect(body).toEqual({ scope: longName, user_id: 8, role: 'admin', targets: [
      { name: longName, database_id: 1, registration_key: runtime, stopped_at: at, stop_key: 'k1' },
    ] })
    await expect(button).toBeFocused()
  })

test('a phone can review the entire fleet with a keyboard before deciding', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 })
  await mockAllAPIs(page)
  const view = fleetInventory()
  view.databases = Array.from({ length: 48 }, (_, i) =>
    fleetDatabase('orders_' + i, i + 1, true))
  view.total = view.summary.total_databases = view.summary.healthy = view.databases.length
  await page.route(url => url.pathname === '/api/v1/databases',
    route => route.fulfill({ json: view }))
  const changes: string[] = []
  await page.route(url => /^\/api\/v1\/(?:emergency-stop|resume)$/.test(url.pathname), route => {
    changes.push(route.request().url())
    return route.abort()
  })
  await page.goto('/#/changes')
  const button = page.getByTestId('header-emergency-stop')
  await expect(button).toContainText('all 48 databases')
  await button.press('Enter')
  const dialog = page.getByRole('alertdialog')
  const list = dialog.getByRole('list', { name: 'Affected databases' })
  await expect(list.getByRole('listitem')).toHaveCount(48)
  await expect(dialog).toContainText('including databases added later')
  await expect(dialog).toBeInViewport({ ratio: 1 })
  await expect(dialog.getByRole('button', { name: 'Cancel' })).toBeFocused()
  await page.keyboard.press('Shift+Tab')
  await expect(list).toBeFocused()
  await page.keyboard.press('End')
  await expect(list.getByRole('listitem').last()).toBeInViewport({ ratio: 1 })
  await page.keyboard.press('Tab')
  await page.keyboard.press('Tab')
  await expect(dialog.getByRole('button', { name: 'Confirm stop' })).toBeFocused()
  await expect(dialog.getByRole('button', { name: 'Confirm stop' }))
    .toBeInViewport({ ratio: 1 })
  await page.screenshot({ path: 'stop-fleet.png' })
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(button).toBeFocused()
  expect(changes).toEqual([])
})

test('an operator stops changes, checks cancellation, then resumes from new inventory',
  async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    await mockAllAPIs(page)
    const view = fleetInventory()
    const first = { ...view.databases[0], registration_key: runtime }
    let stopped = false
    const writes: string[] = []
    await page.route('**/api/v1/auth/me', route => route.fulfill({
      json: { ...mockAuthMe, id: 2, role: 'operator' },
    }))
    await page.route(url => url.pathname === '/api/v1/databases', route => {
      const current = { ...first, emergency_stopped: stopped,
        ...(stopped ? { emergency_stopped_at: at, stop_key: 'after-incident',
          emergency_stopped_by: 'operator' } : {}) }
      return route.fulfill({ json: { ...view, databases: [current, view.databases[1]] } })
    })
    await page.route('**/api/v1/emergency-stop?database=orders', route => {
      writes.push(route.request().method() + ' stop')
      stopped = true
      return route.fulfill({ json: { status: 'stopped', stopped: 1,
        cancelled_actions: { orders: [177] }, cancel_failures: {} } })
    })
    await page.route('**/api/v1/resume?database=orders', route => {
      const request = route.request()
      const body = request.postDataJSON()
      expect(request.headers()['x-pg-sage-resume']).toBe('reviewed-v1')
      expect(body.user_id).toBe(2)
      expect(body.role).toBe('operator')
      expect(body.scope).toBe('orders')
      expect(body.targets).toEqual([{ name: 'orders', database_id: 1, registration_key: runtime,
        stopped_at: at, stop_key: 'after-incident' }])
      writes.push(request.method() + ' resume')
      stopped = false
      return route.fulfill({ json: { status: 'resumed', resumed: 1 } })
    })
    await page.goto('/#/changes?database=orders')
    await verifyControlRoundTrip(page)
    expect(writes).toEqual(['POST stop', 'POST resume'])
  })

test('a hidden tab holds no event stream and a lost stop is read again', async ({ page }) => {
  const requests = await mockScope(page, 'orders')
  const streams: string[] = []
  await page.route('**/api/v1/events**', route => { streams.push(route.request().url()) })
  await controlVisibility(page)
  await page.reload()
  await expect.poll(() => streams.length).toBe(1)
  const dropped = page.waitForEvent('requestfailed', r => r.url().includes('/events'))
  await setHidden(page, true)
  await dropped
  await setHidden(page, false)
  await expect.poll(() => streams.length).toBe(2)

  await page.route(url => url.pathname === '/api/v1/emergency-stop', route => route.abort())
  await page.getByTestId('header-emergency-stop').click()
  await page.getByRole('button', { name: 'Confirm stop' }).click()
  await expect(page.getByRole('alert').filter({ hasText: 'Not stopped.' })).toBeVisible()
  await expect(page.getByText('Changes can still run.')).toBeVisible()
  await expect(page.getByRole('button', { name: 'Try again' })).toBeEnabled()
  expect(requests).toEqual([])
})

async function verifyControlRoundTrip(page: Page) {
  const stop = page.getByTestId('header-emergency-stop')
  const resume = page.getByTestId('header-emergency-resume')
  const badge = page.getByTestId('emergency-stop-badge')
  await stop.press('Enter')
  await page.getByRole('button', { name: 'Confirm stop' }).click()
  await expect(page.getByText('All changes on orders are stopped. '
    + '1 running change was stopped.')).toBeVisible()
  await expect(badge).toContainText('orders STOPPED by operator')
  await expect(page.locator('dialog[open]')).toHaveCount(0)
  await expect(stop).toBeFocused()
  await resume.press('Enter')
  await expect(page.getByRole('alertdialog')).toContainText('execution policy')
  await page.getByRole('button', { name: 'Confirm resume' }).click()
  await expect(page.getByText(/resume recorded/i)).toBeVisible()
  await expect(page.locator('dialog[open]')).toHaveCount(0)
  await expect(badge).toHaveCount(0)
  await expect(resume).toHaveCount(0)
  await expect(stop).toBeFocused()
}
