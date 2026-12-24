import { test, expect, type Page } from '@playwright/test'
import { mockAllAPIs, mockDatabases } from './fixtures'

const session = {
  database: 'primary', finding_id: 45, operation: 'terminate', pid: 205,
  sql: 'SELECT pg_terminate_backend(205);', signal_generation: 'review-one',
  role: 'app_writer', app_name: 'shop web', state: 'idle in transaction', waiting: 4,
  relation: 'orders', waiter_pid: 206, backend_start: '2026-12-21T10:00:00Z',
  query_start: '2026-12-21T10:55:00Z',
}
const change = {
  ...session, sql: 'SELECT pg_cancel_backend(205);', operation: 'cancel',
  state: 'active', app_name: 'deploy', signal_generation: 'review-two',
}

async function inventory(page: Page, offer: typeof session, changed = false) {
  await mockAllAPIs(page)
  const home = {
    databases: mockDatabases.databases.map(({ name }) => ({ name, state: 'watching' })),
    state: 'act_now', sentence: 'Check urgent issues on primary.',
  }
  const submitted: unknown[] = []
  await page.route('**/api/v1/databases', route => route.fulfill({ json: {
    ...mockDatabases, home,
  } }))
  await page.route('**/api/v1/home*', route => route.fulfill({ json: {
    ...home, cards: [], total_issues: 0, session_reviews: submitted.length ? [] : [offer],
  } }))
  await page.route('**/api/v1/actions/execute', route => {
    submitted.push(route.request().postDataJSON())
    return changed
      ? route.fulfill({ status: 409, json: { error: 'Session changed. Check again.' } })
      : route.fulfill({ json: { ok: true, database: 'primary', action_log_id: 990 } })
  })
  await page.goto('/#/')
  return submitted
}

for (const [label, offer] of [
  ['End that session', session],
  ['Stop waiting change', change],
] as const) {
  test('confirm one blocked session at phone width · ' + label, async ({ page }) => {
    await page.setViewportSize({ width: 375, height: 750 })
    const writes = await inventory(page, offer)
    const area = page.getByRole('region', { name: 'Sessions holding up work' })
    await expect(area).toContainText('4 sessions are blocked')
    await expect(area).toContainText('Session ' + offer.pid)
    await expect(area).not.toContainText('Session ' + offer.waiter_pid)
    await expect(area).toContainText(offer.role)
    await expect(area).toContainText(offer.app_name)
    const risk = offer.operation === 'terminate' ? /unsaved work/i : /retry the migration/i
    await expect(area.getByText(risk)).toBeInViewport()
    if (offer.operation === 'terminate') await expect(area).toContainText('open transaction')
    await expect(page.getByRole('dialog')).toHaveCount(0)
    const start = area.getByRole('button', { name: label })
    await start.click()
    const box = page.getByRole('dialog')
    await expect(box).toContainText(offer.app_name)
    await expect(box).toContainText(offer.sql)
    await expect(box).toContainText('cannot undo')
    const confirm = box.getByRole('button', { name: label })
    await expect(confirm).toBeDisabled()
    await box.getByRole('button', { name: 'Cancel', exact: true }).click()
    await expect(box).not.toBeVisible()
    await start.click()
    await box.getByRole('textbox', { name: /Type primary to confirm/ }).fill('primary')
    expect(writes).toEqual([])
    await confirm.click()
    await expect(area.getByRole('status')).toContainText('Command sent')
    await expect(start).toHaveCount(0)
    expect(writes).toEqual([{
      database: 'primary', finding_id: 45, sql: offer.sql,
      signal_generation: offer.signal_generation,
    }])
  })
}

test('stale session approval cannot be submitted twice', async ({ page }) => {
  const writes = await inventory(page, session, true)
  const area = page.getByRole('region', { name: 'Sessions holding up work' })
  await area.getByRole('button', { name: 'End that session' }).click()
  const box = page.getByRole('dialog')
  await box.getByRole('textbox').fill('primary')
  await box.getByRole('button', { name: 'End that session' }).click()
  await expect(area.getByRole('alert')).toContainText('Session changed')
  await expect(area.getByRole('button', { name: 'End that session' })).toHaveCount(0)
  expect(writes).toHaveLength(1)
})
