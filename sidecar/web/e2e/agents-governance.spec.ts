import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { ADMIN1, AgentsMock, installAgentsMock, type MockUser } from './mocks/agents'

// Synthetic routes only. A successful read and a cancelled dialog never issue a command.
async function visit(page: Page, missing: boolean, user: MockUser = ADMIN1) {
  const mock = new AgentsMock()
  await mockAllAPIs(page)
  await installAgentsMock(page, mock, user)
  let absent = missing
  const writes: string[] = []
  const sponsorReads: string[] = []
  page.on('request', r => {
    const path = new URL(r.url()).pathname
    if (r.method() !== 'GET' && path.startsWith('/api/v1/agents')) writes.push(path)
    if (path === '/api/v1/users') sponsorReads.push(path)
  })
  await page.route('**/api/v1/agents**', route => {
    if (!absent) return route.fallback()
    const path = new URL(route.request().url()).pathname
    if (path === '/api/v1/agents/freezes') {
      const error = 'the agent kill switch needs mode: meta or agents.control_database ' +
        'and at least one monitored database'
      return route.fulfill({ status: 503, json: { code: 'unavailable', error } })
    }
    if (path === '/api/v1/agents') {
      return route.fulfill({ status: 503, json: { error: 'agent store unavailable' } })
    }
    return route.fallback()
  })
  await page.goto('/#/agents')
  if (missing) {
    await expect(page.getByTestId('agents-freezes-unavailable')).toBeVisible()
    await expect(page.getByTestId('agents-error')).toBeVisible()
  } else {
    await expect(page.getByTestId('agents-table')).toBeVisible()
  }
  return { recover: () => { absent = false }, writes, sponsorReads }
}

async function capture(page: Page, label: string) {
  const rect = await page.getByTestId('agents-page').evaluate(el => {
    const item = (id: string) => el.querySelector(`[data-testid="${id}"]`)
    const bottom = (id: string) => item(id)?.getBoundingClientRect()?.bottom
    return { controls: !!item('agents-kill-open'), create: !!item('agent-create-form'),
      kill: bottom('agents-kill-open'), next: bottom('agents-refresh'),
      alert: bottom('agents-error'), freezes: bottom('agents-freezes-unavailable'),
      first: bottom('agent-open-alpha'),
      overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth }
  })
  console.log(label, JSON.stringify(rect))
  await test.info().attach(label, { body: await page.screenshot(), contentType: 'image/png' })
  return rect
}

test.describe('Agent governance on a phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true })

  test('an unconfigured sidecar offers a safe next step before the fold', async ({ page }) => {
    const walk = await visit(page, true)
    const box = await capture(page, 'agent-missing')
    expect(box.controls).toBe(false)
    expect(box.create).toBe(false)
    expect(box.overflow).toBe(0)
    expect(box.alert).toBeLessThanOrEqual(844)
    expect(box.next).toBeLessThanOrEqual(844)
    expect(box.freezes).toBeLessThanOrEqual(844)
    const panel = page.getByTestId('agents-page')
    await expect(panel).toContainText('agents.control_database')
    await expect(panel).toContainText(/sign-in database/i)
    await expect(panel).toContainText(/status unknown/i)
    await expect(panel).toContainText(/fleet emergency stop/i)
    walk.recover()
    const retry = page.getByRole('button', { name: 'Refresh agent status' })
    expect((await retry.boundingBox())?.height).toBeGreaterThanOrEqual(40)
    await retry.tap()
    await expect(page.getByTestId('agent-row-alpha')).toBeVisible()
    await expect(page.getByTestId('agents-kill-open')).toBeVisible()
    await expect(page.getByTestId('agents-error')).toHaveCount(0)
    await expect(page.getByTestId('agents-freezes-unavailable')).toHaveCount(0)
    expect(walk.writes).toEqual([])
  })

  test('working controls stay reachable and scoped without acting', async ({ page }) => {
    const walk = await visit(page, false)
    await expect(page.getByTestId('agents-kill-open')).toBeVisible()
    const box = await capture(page, 'agent-working')
    expect(box.overflow).toBe(0)
    expect(box.kill).toBeLessThanOrEqual(844)
    expect(box.first).toBeLessThanOrEqual(844)
    const identity = await page.getByTestId('agent-open-alpha').boundingBox()
    expect(identity?.height).toBeGreaterThanOrEqual(40)
    expect(identity?.width).toBeGreaterThanOrEqual(44)
    const sponsor = page.getByTestId('agent-sponsor-alpha')
    expect((await sponsor.boundingBox())?.height).toBeLessThanOrEqual(40)
    await page.getByTestId('agents-kill-open').tap()
    await page.getByTestId('agents-kill-scope').selectOption('database')
    await page.getByTestId('agents-kill-database').selectOption('orders')
    await expect(page.getByTestId('agents-kill-dialog')).toContainText(/tokens stay valid/i)
    await expect(page.getByTestId('agents-kill-confirm')).toBeDisabled()
    await page.getByTestId('agents-kill-cancel').tap()
    await expect(page.getByTestId('agents-kill-dialog')).toHaveCount(0)
    expect(walk.writes).toEqual([])
  })
})

test('an operator can recover the list with Enter and inspect one agent', async ({ page }) => {
  const walk = await visit(page, true, { ...ADMIN1, role: 'operator' })
  const panel = page.getByTestId('agents-page')
  await expect(panel).toContainText(/ask an admin/i)
  walk.recover()
  const retry = page.getByRole('button', { name: 'Refresh agent status' })
  await retry.focus()
  await page.keyboard.press('Enter')
  await expect(page.getByTestId('agent-row-alpha')).toBeVisible()
  await expect(page.getByTestId('agents-kill-open')).toHaveCount(0)
  await expect(page.getByTestId('agent-create-form')).toHaveCount(0)
  await page.getByTestId('agent-open-alpha').click()
  await expect(page.getByTestId('agent-freeze')).toBeVisible()
  await expect(page.getByTestId('agent-detail-name')).toBeFocused()
  await expect(page.getByTestId('agent-detail-name')).toBeInViewport()
  await page.getByTestId('agent-detail-close').click()
  await expect(page.getByTestId('agent-open-alpha')).toBeFocused()
  expect(walk.sponsorReads).toEqual([])
  expect(walk.writes).toEqual([])
})
