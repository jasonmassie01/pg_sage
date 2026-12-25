import { expect, test } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { routeFleet } from './mocks/cases'
import { planDetail, PLAN_HASH, routePlans, withRuntimes } from './mocks/plans'

test('a second halt can have the same hash and needs its own review', async ({ page }) => {
  await mockAllAPIs(page)
  await routeFleet(page)
  const first = withRuntimes(planDetail(), 'halted', {
    1: { state: 'failed', state_reason: 'lock deadline on the first index' },
  })
  const second = withRuntimes(planDetail(), 'halted', {
    1: { state: 'skipped', resumed_at: '2026-11-16T10:01:30.122881Z' },
    2: { state: 'failed', state_reason: 'second index timed out' },
  })
  first.plan.edges = second.plan.edges = []
  first.plan.updated_at = '2026-11-16T10:01:30.122880Z'
  second.plan.updated_at = '2026-11-16T10:01:30.122882Z'
  let current = first
  const requests: string[] = []
  page.on('request', req => {
    if (req.method() === 'POST' && new URL(req.url()).pathname.endsWith('/resume')) {
      requests.push(req.headers()['x-pg-sage-reviewed-plan'])
    }
  })
  const decisions = await routePlans(page, () => current, () => {
    current = second
    return { status: 409, json: { error: 'Re-read this plan', code: 'content_changed' } }
  })
  await page.goto('/#/changes?tab=plans&plan=7&database=orders')
  const heading = page.getByTestId('plan-halted')
  await expect(heading).toContainText('lock deadline on the first index')
  const resume = page.getByRole('button', { name: 'Resume plan' })
  await resume.click()
  await expect(heading).toContainText('Halted at stage 2')
  expect(requests).toEqual([PLAN_HASH + '@' + first.plan.updated_at])
  expect(decisions).toHaveLength(1)
  expect(decisions[0].body).toEqual({ plan_hash: PLAN_HASH })
  await expect(page.getByRole('alert')).toContainText(/changed.*review/i)
  await expect(resume).toBeEnabled()
  await resume.click()
  await expect.poll(() => requests.length).toBe(2)
  expect(requests[1]).toBe(PLAN_HASH + '@' + second.plan.updated_at)
  expect(decisions).toHaveLength(2)
})
