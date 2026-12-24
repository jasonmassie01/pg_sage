import { test, expect, type Page } from '@playwright/test'
import { mockAllAPIs, mockAuthMe } from './fixtures'
import { fleetInventory } from './mocks/cases'
import { planDetail, routePlans } from './mocks/plans'
import { ledger, ledgerRow } from './mocks/outcomes'

const first = '9007199254740993'
const next = '9007199254740992'
const evidence = 'schema/table/public.orders + review'
const plan = '7'

function hash(action = first, database = 'orders') {
  return '#/ledger?' + new URLSearchParams({ evidence, database, action, plan })
}

function result(action = first) {
  const row = { ...ledgerRow, database: 'orders', origin: 'plan', action_id: Number(action),
    action_id_text: action, plan_id: 7, evidence_id: 'decision-only', matched_evidence_id: evidence,
    what: action === first ? 'Create orders index' : 'Second action' }
  return { ...ledger, rows: [row], since: '' }
}

async function stage(page: Page) {
  const detail = planDetail()
  detail.plan.steps = detail.plan.steps.slice(0, 1)
  detail.plan.edges = []
  detail.coverage = detail.coverage.slice(0, 1)
  detail.plan.status = 'running'
  Object.assign(detail.plan.steps[0], { evidence_ids: [evidence], action_log_id_text: first,
    runtime: { state: 'executed', action_log_id: Number(first) } })
  return routePlans(page, detail)
}

test.beforeEach(async ({ page }) => {
  await mockAllAPIs(page)
  await page.route(url => url.pathname === '/api/v1/databases', route =>
    route.fulfill({ json: fleetInventory() }))
  await page.route(url => url.pathname === '/api/v1/auth/me', route =>
    route.fulfill({ json: { ...mockAuthMe, role: 'viewer' } }))
})

test('a viewer can follow one executed stage and the exact action on mobile', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  const writes = await stage(page)
  const seen: string[] = []
  await page.route(url => url.pathname === '/api/v1/outcomes', route => {
    const req = route.request()
    const params = new URL(req.url()).searchParams
    if (params.has('evidence')) {
      expect(req.method()).toBe('GET')
      seen.push(params.toString())
    }
    return route.fulfill({ json: result() })
  })
  const opened: string[] = []
  await page.route(url => url.pathname === '/api/v1/actions/' + first, route => {
    const req = route.request()
    opened.push(req.method() + new URL(req.url()).search)
    return route.fulfill({ json: { id: first, action_type: 'analyze', database_name: 'orders',
      record_kind: 'executed', executed_at: ledgerRow.executed_at, outcome: 'success' } })
  })
  await page.goto('/#/changes?tab=plans&plan=7&database=orders')
  const link = page.getByTestId('plan-stage-1').locator('a[href^="#/ledger?"]')
  await expect(link).toHaveAttribute('href', hash())
  await link.press('Enter')
  const receipt = page.getByTestId('ledger-row-orders-' + first)
  await expect(receipt).toContainText('Create orders index')
  await expect(receipt).toContainText('-42%')
  expect(Object.fromEntries(new URLSearchParams(seen[0]))).toEqual({
    action_id: first, database: 'orders', evidence, plan_id: plan,
  })
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390)
  const action = receipt.getByRole('link', { name: 'Open action ' + first + ' on orders' })
  const bounds = await action.boundingBox()
  expect(bounds && bounds.x + bounds.width).toBeLessThanOrEqual(390)
  await action.click()
  await expect.poll(() => opened).toEqual(['GET?database=orders'])
  expect(writes).toHaveLength(0)
})

test('a partial read requires a fresh result before showing success', async ({ page }) => {
  let partial = true
  await page.route(url => url.pathname === '/api/v1/outcomes', route =>
    route.fulfill({ json: { ...result(), truncated: partial } }))
  await page.goto('/' + hash())
  const ledger = page.getByTestId('ledger-page')
  await expect(ledger.getByRole('alert')).toContainText(/confirm|unavailable/i)
  await expect(ledger).not.toContainText('Improved')
  partial = false
  await ledger.getByRole('button', { name: /retry|try again/i }).click()
  await expect(ledger).toContainText('Create orders index')
  await expect(ledger).toContainText('Improved')
})

test('changing the hash clears the prior answer before a delayed reply', async ({ page }) => {
  let release = () => {}
  const blocked = new Promise<void>(resolve => { release = resolve })
  const seen: string[] = []
  await page.route(url => url.pathname === '/api/v1/outcomes', async route => {
    const params = new URL(route.request().url()).searchParams
    if (!params.has('evidence')) return route.fulfill({ json: ledger })
    const id = params.get('action_id') || ''
    seen.push(id)
    if (id === next) await blocked
    return route.fulfill({ json: result(id || first) })
  })
  await page.goto('/' + hash())
  const ledgerPage = page.getByTestId('ledger-page')
  await expect(ledgerPage).toContainText('Create orders index')
  try {
    await page.evaluate(value => { location.hash = value }, hash(next))
    await expect.poll(() => seen).toEqual([first, next])
    await expect(ledgerPage).not.toContainText('Create orders index')
    await expect(ledgerPage).not.toContainText('Improved')
  } finally {
    release()
  }
  await expect(ledgerPage).toContainText('Second action')
  await expect(ledgerPage).not.toContainText('Create orders index')
  const leaked: string[] = []
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.searchParams.getAll('database').includes('private')) leaked.push(url.pathname)
  })
  await page.evaluate(value => { location.hash = value }, hash(next, 'private'))
  // An invisible target is now rejected before Ledger mounts or reads.
  const warning = page.getByTestId('database-link-unavailable')
  await expect(warning).toHaveAttribute('role', 'alert')
  await expect(warning).toBeVisible()
  await expect(warning).toContainText('does not identify one visible database')
  await expect(ledgerPage).toHaveCount(0)
  await expect(page.getByText('Second action')).toHaveCount(0)
  expect(leaked).toEqual([])
  expect(seen).toEqual([first, next])
})
