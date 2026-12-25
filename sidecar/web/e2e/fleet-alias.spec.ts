import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs } from './fixtures'

const before = {
  name: 'all', id: 42, id_text: '42', updated_at: '2026-12-21T11:32:12.345678Z',
  tier: 'full', database_name: '..', host: 'orders.invalid', port: 5432, enabled: true,
  alias_error: 'Choose a different alias.', username: 'dbreader', tags: {},
}
const after = { ...before, name: 'orders', alias_error: undefined, enabled: false,
  updated_at: '2026-12-21T11:39:00.000001Z' }
const sibling = { ...before, id: 77, id_text: '77', name: 'payroll', host: 'payroll.invalid',
  database_name: 'app', alias_error: undefined, trust_level: 'advisory', execution_mode: 'approval' }
const running = { name: 'payroll', id: 77, database_id: 77, tags: [],
  status: { connected: true, health_score: 94, findings_open: 0, findings_critical: 0 } }

async function openFleet(page: Page, conflict: boolean) {
  await mockAllAPIs(page)
  const writes: unknown[] = []
  let current: typeof before | typeof after = before
  await page.route('**/api/v1/databases**', route => {
    const req = route.request()
    const path = new URL(req.url()).pathname
    if (req.method() === 'GET') {
      if (path.endsWith('/managed')) {
        return route.fulfill({ json: { databases: [current, sibling] } })
      }
      return route.fulfill({ json: { databases: [running], total: 1, total_capped: false,
        mode: 'fleet', next_cursor: '', summary: { total_databases: 1, healthy: 1 } } })
    }
    writes.push([req.method(), path, req.postDataJSON()])
    if (conflict) return route.fulfill({ status: 409, json: { error: 'stale' } })
    current = after
    return route.fulfill({ status: 200, json: after })
  })
  await page.goto('/#/manage-databases')
  await expect(page.getByTestId('db-row')).toHaveCount(2)
  return writes
}

async function rename(page: Page) {
  const held = page.getByTestId('db-not-running')
  await expect(held).toContainText('Registration #42 · all')
  await expect(held.getByRole('checkbox')).toHaveCount(0)
  await expect(held.getByRole('link')).toHaveCount(0)
  await expect(held.getByRole('button')).toHaveCount(1)
  await page.getByTestId('db-select-all').check()
  await expect(page.getByTestId('db-bulk-count')).toHaveText('1 selected')
  await expect(page.getByRole('checkbox', { name: 'Select payroll' })).toBeChecked()
  await held.getByRole('button', { name: 'Rename registration' }).click()
  const input = page.getByLabel('New display name')
  const save = page.getByRole('button', { name: 'Rename and keep offline' })
  for (const bad of ['all', '.', '..', 'bad name']) {
    await input.fill(bad)
    await expect(save).toBeDisabled()
  }
  await input.fill('orders')
  await expect(save).toBeEnabled()
  await input.press('Enter')
  return { held, save, input }
}

const onlyRepair = [['PUT', '/api/v1/databases/managed/42', { alias_repair: {
  name: 'orders', previous_name: 'all', updated_at: before.updated_at, keep_offline: true,
} }]]

test('repair only the reserved registration and confirm it stays offline', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  const writes = await openFleet(page, false)
  const { held, input } = await rename(page)
  await expect(input).toHaveCount(0)
  await expect(held).toContainText('orders')
  await expect(held.getByTestId('db-registration')).toHaveText('disabled')
  await expect(page.getByTestId('databases-table')).toContainText('payroll')
  await expect(page.getByTestId('db-row')).toHaveCount(2)
  expect(writes).toEqual(onlyRepair)
})

test('stale repair cannot be resubmitted or mistaken for success', async ({ page }) => {
  const writes = await openFleet(page, true)
  const { save, input } = await rename(page)
  await expect(page.getByText(/Registration changed or name taken/)).toBeVisible()
  await expect(input).toBeDisabled()
  await expect(save).toBeDisabled()
  await page.keyboard.press('Enter')
  expect(writes).toEqual(onlyRepair)
})
