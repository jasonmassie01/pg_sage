import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { routeFleet } from './mocks/cases'
import { planDetail, routePlans, withRuntimes } from './mocks/plans'

async function openBranch(page: Page) {
  await mockAllAPIs(page)
  await routeFleet(page)
  const detail = planDetail()
  const [first, manual] = detail.plan.steps
  Object.assign(first, { on_regressed: 'halt_ask', deadline_minutes: 30 })
  Object.assign(manual, { kind: 'operator', operator_command: 'Set max_connections to 180',
    action_type: '', action_risk: undefined, proposed_sql: '', rollback_sql: '',
    expected_source: 'none', metric: 'readback', expected_direction: 'none',
    target_queryids: [], operator_revert: 'Reset max_connections to 100', checkpoint: true,
    setting: 'max_connections', landing: { setting: 'max_connections', value: '180' },
    on_regressed: 'halt_ask' })
  Object.assign(detail.coverage[2], { needs_own_approval: true, reason: 'requires review' })
  detail.plan.edges = [{ from: 1, to: 3 }, { from: 2, to: 3 }]
  const decisions = await routePlans(page, detail)
  await page.goto('/#/changes?tab=plans&plan=7&database=orders')
  await expect(page.getByTestId('plan-stage-1')).toContainText('CREATE INDEX')
  await page.evaluate(() => document.fonts.ready)
  return decisions
}

for (const width of [390, 1366]) {
  test('understand a separate approval and two prerequisites at ' + width, async ({ page }) => {
    await page.setViewportSize({ width, height: width > 700 ? 768 : 844 })
    const decisions = await openBranch(page)
    const first = page.getByTestId('plan-stage-1')
    await first.evaluate(el => el.scrollIntoView({ block: 'start' }))
    await page.screenshot({ path: `gate-${width}.png` })
    await expect.soft(first).not.toContainText(/automatic|also reverts|regression reverts/i)
    await expect.soft(first).toContainText('Halt for review on regression')
    await expect.soft(first).toContainText('Stage 3 needs separate approval.')
    await expect.soft(first).toContainText('also needs stage 2 (operator)')
    await expect.soft(first).toContainText('Pending work in stage 3 cannot run')
    const second = page.getByTestId('plan-stage-2')
    await expect(second).toContainText('Do not run this command')
    await expect(second).toContainText('Stage 3 needs separate approval.')
    await expect(page.getByTestId('plan-stage-3')).toContainText('Requires stages 1, 2 to be kept.')
    const fullWidth = await page.evaluate(() => document.documentElement.scrollWidth)
    expect(fullWidth).toBeLessThanOrEqual(width)
    expect(decisions).toEqual([])
  })
}

for (const width of [390, 1366]) {
  test('report skipped stages before an operator retries at ' + width, async ({ page }) => {
    await page.setViewportSize({ width, height: width > 700 ? 768 : 844 })
    await mockAllAPIs(page)
    await routeFleet(page)
    const detail = withRuntimes(planDetail(), 'completed', {
      1: { state: 'kept', verdict: 'no_change' },
      2: { state: 'skipped', state_reason: 'resumed after a failed attempt',
        attempt: 1, resumed_at: '2026-11-17T10:14:43Z' },
      3: { state: 'skipped', state_reason: 'predecessor_skipped' },
    })
    const decisions = await routePlans(page, detail)
    await page.goto('/#/changes?tab=plans&plan=7&database=orders')
    const header = page.getByTestId('plan-header')
    await expect(header).toContainText('orders · Plan #7')
    await page.evaluate(() => document.fonts.ready)
    await page.screenshot({ path: `finished-${width}.png` })
    const result = header.getByTestId('plan-results')
    await expect(result).toContainText('Kept with no change · stage 1')
    await expect(result).toContainText('Skipped · stages 2, 3')
    await expect(result).toContainText('Resumed past · stage 2')
    await expect(result).toContainText('Stage 2 record · resumed after a failed attempt')
    const first = page.getByTestId('plan-stage-1')
    await expect(first).toContainText('Recorded result · No change')
    await expect(first).toContainText('Size unavailable')
    await expect(page.getByTestId('plan-stage-2')).toContainText('No result recorded')
    await expect(page.getByTestId('plan-stages')).not.toContainText('not measured yet')
    await expect(result).toContainText(/check.*database.*before retrying/i)
    await expect(result).toBeInViewport({ ratio: 1 })
    await expect(page.getByRole('button', { name: /approve stage|resume plan/i })).toHaveCount(0)
    expect(decisions).toEqual([])
  })
}
