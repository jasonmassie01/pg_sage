import { expect, test } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { routeFleet } from './mocks/cases'
import { fivePlan, notPending, planDetail, routePlans, withRuntimes } from './mocks/plans'

// Real simultaneous approval and rejection use the two-account Senior DBA journey.
test.beforeEach(async ({ page }) => {
  await mockAllAPIs(page)
  await routeFleet(page)
})

test('an old approval explains its refusal after another operator rejects', async ({ page }) => {
  const plan = fivePlan()
  let decided = false
  const writes = await routePlans(page, () => decided ? withRuntimes(plan, 'rejected', {}) : plan,
    () => {
      decided = true
      return { status: 409, json: notPending }
    })
  await page.goto('/#/changes?tab=plans&plan=7&database=orders')
  await page.getByRole('button', { name: 'Approve all 5 stages' }).click()
  await expect(page.getByTestId('plan-header')).toContainText('Rejected')
  await expect(page.getByRole('alert').filter({ hasText: /not awaiting approval/ }))
    .toContainText('(409)')
  await expect(page.getByRole('button', { name: /^Approve/ })).toHaveCount(0)
  expect(writes).toHaveLength(1)
  expect(writes[0].url).toMatch(/\/plans\/7\/approve\?database=orders$/)
})

test('a refused stage approval refreshes before the next poll', async ({ page }) => {
  const plan = planDetail()
  let decided = false
  const writes = await routePlans(page, () => decided ? withRuntimes(plan, 'cancelled', {}) : plan,
    () => {
      decided = true
      return { status: 409, json: {
        code: 'step_not_pending', error: 'the step has started or ended',
      } }
    })
  await page.goto('/#/changes?tab=plans&plan=7&database=orders')
  await page.getByRole('button', { name: 'Approve stage 3' }).click()
  await expect(page.getByTestId('plan-header')).toContainText('Cancelled', { timeout: 2500 })
  await expect(page.getByRole('alert').filter({ hasText: /Stage 3/ }))
    .toContainText('the step has started or ended (409)')
  await expect(page.getByRole('button', { name: /^Approve/ })).toHaveCount(0)
  expect(writes).toHaveLength(1)
  expect(writes[0].url).toMatch(/\/plans\/7\/steps\/72\/approve\?database=orders$/)
})
