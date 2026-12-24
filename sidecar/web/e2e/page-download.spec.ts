import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs, mockAuthMe } from './fixtures'

const users = '/#/users?database=primary'

async function home(page: Page) {
  await mockAllAPIs(page)
  await page.route('**/api/v1/users', route => route.fulfill({ json: { users: [] } }))
  await page.goto('/#/')
  await expect(page.getByTestId('inbox-page')).toBeVisible()
}

test('the first Inbox does not download other workspaces', async ({ page }) => {
  const scripts: Promise<{ name: string, bytes: number }>[] = []
  page.on('response', response => {
    if (response.request().resourceType() !== 'script') return
    const name = new URL(response.url()).pathname
    scripts.push(response.body().then(data => ({ name, bytes: data.length })))
  })
  await home(page)
  await page.waitForLoadState('networkidle')
  const downloads = await Promise.all(scripts)
  const bytes = downloads.reduce((sum, row) => sum + row.bytes, 0)
  const largest = Math.max(...downloads.map(row => row.bytes))
  console.log(JSON.stringify({ bytes, largest, chunks: downloads.length }))
  expect(bytes).toBeGreaterThan(0)
  for (const row of downloads) {
    expect(row.name).not.toMatch(/(AgentsHub|UsersPage|FleetHealthChart|SettingsPage)/)
  }
  // The dev server transforms each module and also sends hot-reload code.
  if (downloads.some(row => row.name.startsWith('/assets/'))) {
    expect.soft(bytes).toBeLessThan(750000)
    expect(largest).toBeLessThanOrEqual(500000)
  } else {
    expect(downloads.some(row => row.name.endsWith('/src/main.jsx'))).toBe(true)
  }
})

test('a missing view does not take out navigation or replay a decision', async ({ page }) => {
  const writes: string[] = []
  page.on('request', request => {
    const path = new URL(request.url()).pathname
    if (!['GET', 'HEAD'].includes(request.method()) && !path.endsWith('/inbox/seen')) {
      writes.push(path)
    }
  })
  await home(page)
  const block = /\/(?:assets|src\/pages)\/UsersPage[^/]*\.jsx?(?:\?.+)?$/
  let attempts = 0
  await page.route(block, async route => {
    attempts++
    await route.fulfill({ status: 404, body: 'Unpublished module' })
  })
  await page.goto(users)
  const missing = page.getByTestId('view-unavailable')
  await expect(missing).toHaveText(/could not load/i)
  await expect(page.getByTestId('header-emergency-stop')).toBeVisible()
  await expect(page.getByTestId('nav-inbox')).toBeVisible()
  await expect(page.getByTestId('add-user-email')).toHaveCount(0)
  expect(attempts).toBe(1)
  await page.unroute(block)
  await missing.getByRole('button', { name: /reload/i }).click()
  await expect(page).toHaveURL(/#\/users\?database=primary$/)
  await expect(page.getByTestId('add-user-email')).toBeVisible()
  await expect(page.getByTestId('database-picker')).toHaveValue('primary')
  await expect(missing).toHaveCount(0)
  expect(writes).toEqual([])
})

test('access checks run before loading an admin workspace', async ({ page }) => {
  await mockAllAPIs(page)
  await page.route('**/api/v1/auth/me', route =>
    route.fulfill({ json: { ...mockAuthMe, role: 'viewer' } }))
  const requests: string[] = []
  page.on('request', req => {
    const path = new URL(req.url()).pathname
    if (/UsersPage|\/api\/v1\/users/.test(path)) requests.push(path)
  })
  await page.goto(users)
  await expect(page.getByTestId('access-denied')).toBeVisible()
  await expect(page.getByTestId('add-user-email')).toHaveCount(0)
  expect(requests).toEqual([])
})

test('leaving a slow route never exposes its late controls', async ({ page }) => {
  await home(page)
  let release = () => {}
  const gate = new Promise<void>(resolve => { release = resolve })
  const held = /\/(?:assets|src\/pages)\/UsersPage[^/]*\.jsx?(?:\?.+)?$/
  await page.route(held, async route => {
    await gate
    await route.continue()
  })
  const request = page.waitForResponse(held)
  try {
    await page.goto(users)
    await expect(page.getByTestId('view-loading')).toContainText(/loading users/i)
    await expect(page.getByTestId('header-emergency-stop')).toBeVisible()
    await page.getByTestId('nav-inbox').click()
    await expect(page.getByTestId('inbox-page')).toBeVisible()
  } finally {
    release()
  }
  expect((await request).ok()).toBe(true)
  await expect(page.getByTestId('add-user-email')).toHaveCount(0)
  await expect(page.getByTestId('inbox-page')).toBeVisible()
})
