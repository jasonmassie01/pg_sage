import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { fleetInventory } from './mocks/cases'
import { fivePlan, PLAN_HASH, routePlans } from './mocks/plans'

const alias = 'Triage.cafe-2'
const key = '9223372036854775399'

test('a quarantined registration cannot open a decision by alias', async ({ page }) => {
  await mockAllAPIs(page)
  const inventory = fleetInventory()
  const invalid = 'Triage + café #2'
  inventory.databases[1].name = invalid
  await page.route(url => url.pathname === '/api/v1/databases',
    route => route.fulfill({ json: inventory }))
  const calls: string[] = []
  page.on('request', req => {
    if (new URL(req.url()).pathname.startsWith('/api/v1/plans')) calls.push(req.url())
  })
  const query = new URLSearchParams({ tab: 'plans', plan: key, database: invalid })
  await page.goto('/#/changes?' + query)
  await expect(page.getByTestId('database-link-unavailable')).toBeVisible()
  await expect(page.getByTestId('plan-approval')).toHaveCount(0)
  expect(calls).toEqual([])
})

async function review(page: Page, session = false) {
  await mockAllAPIs(page)
  const inventory = fleetInventory()
  inventory.databases[1].name = alias
  await page.route(url => url.pathname === '/api/v1/databases',
    route => route.fulfill({ json: inventory }))
  const plan = fivePlan()
  plan.database = alias
  const [maintenance, manual, last] = plan.plan.steps
  Object.assign(maintenance, { action_type: 'analyze_table', action_risk: 'safe',
    proposed_sql: 'ANALYZE public.orders', rollback_sql: '',
    expected_source: 'none', on_regressed: 'halt_ask' })
  Object.assign(manual, { kind: 'operator', operator_command: 'Raise max_connections to 150',
    action_type: '', action_risk: undefined, proposed_sql: '', rollback_sql: '',
    expected_source: 'none', metric: 'readback', expected_direction: 'none',
    target_queryids: [], operator_revert: 'Reset max_connections to 100', checkpoint: true,
    setting: 'max_connections', landing: { setting: 'max_connections', value: '150' },
    on_regressed: 'halt_ask' })
  const statement = session ? 'SELECT pg_terminate_backend(4258)'
    : 'ALTER TABLE public.orders SET (fillfactor = 90)'
  Object.assign(last, { action_type: session ? 'terminate_backend' : 'alter_table',
    action_risk: 'high', proposed_sql: statement, rollback_sql: '',
    expected_source: 'none', on_regressed: 'halt_ask' })
  if (session) Object.assign(last, {
    action_issue: 'A plan cannot identify the original session and query. ' +
      'Inspect the current blocker in incident response and rebuild the plan without signals.',
  })
  Object.assign(plan.plan, { steps: [maintenance, manual, last],
    id: Number(key), id_text: key, edges: plan.plan.edges.slice(0, 2),
    goal: 'Recover order lookups before checkout resumes' })
  plan.coverage = plan.coverage.slice(0, 3)
  Object.assign(plan.coverage[2], { needs_own_approval: true, reason: 'requires a forward fix' })
  const decisions = await routePlans(page, plan)
  const query = new URLSearchParams({ tab: 'plans', plan: key, database: alias })
  await page.goto('/#/changes?' + query)
  await expect(page.getByTestId('plan-stage-3')).toContainText(statement)
  await page.evaluate(() => document.fonts.ready)
  return decisions
}

for (const width of [390, 1366]) {
  test('see the operator and separate approval on a mixed plan at ' + width, async ({ page }) => {
    await page.setViewportSize({ width, height: width > 700 ? 768 : 844 })
    const decisions = await review(page)
    const head = page.getByTestId('plan-header')
    await page.screenshot({ path: `mixed-${width}.png` })
    await expect.soft(head).toContainText(alias + ' · Plan #' + key)
    await expect.soft(head).toContainText(/high risk/i)
    await expect.soft(head).toContainText(/operator task/i)
    await expect.soft(head).toContainText(/stage 3 always needs its own approval/i)
    const second = page.getByTestId('plan-stage-2')
    await expect(second).toContainText('Do not run this command')
    await expect(second).toContainText('Reset max_connections to 100')
    await expect(second).not.toContainText(/Low risk|You run this/)
    const third = page.getByTestId('plan-stage-3')
    await expect(third).toContainText('High risk')
    const box = page.getByTestId('plan-approval')
    await box.evaluate(el => el.scrollIntoView({ block: 'end' }))
    await page.screenshot({ path: `authority-${width}.png` })
    await expect.soft(box).not.toContainText(/Approve all 3 stages/i)
    await expect.soft(box).toContainText(/stage 3 always needs its own approval/i)
    await expect.soft(box).toContainText(/operator tasks|operator must/i)
    await expect.soft(box.getByLabel('Approve up to stage')).toHaveCount(0)
    await expect.soft(box).toContainText('Stage 1 · Update query-planning statistics')
    await expect.soft(box).toContainText(alias + ' · Plan #' + key)
    await expect.soft(box).toContainText('ANALYZE public.orders')
    await expect.soft(box).toContainText(/no rollback.*recorded/i)
    await expect.soft(box).toContainText(/approval.*can start|can start.*approval/i)
    await expect(box.getByRole('button', { name: 'Approve step by step' })).toBeEnabled()
    expect(decisions).toEqual([])
    const scrollWidth = await page.evaluate(() => document.documentElement.scrollWidth)
    expect(scrollWidth).toBeLessThanOrEqual(width)
    const sent = page.waitForRequest(req => req.method() === 'POST' &&
      new URL(req.url()).pathname.endsWith('/approve'))
    await box.getByRole('button', { name: 'Approve eligible stages' }).click()
    expect((await sent).headers()['x-pg-sage-reviewed-steps']).toBe('none')
    await expect.poll(() => decisions.length).toBe(1)
    const url = new URL(decisions[0].url)
    expect(url.pathname).toBe('/api/v1/plans/' + key + '/approve')
    expect(url.searchParams.get('database')).toBe(alias)
    expect(decisions[0].body).toEqual({ plan_hash: PLAN_HASH, mode: 'up_to', up_to: 1 })
  })
}

test('a stored signal cannot approve even a prefix', async ({ page }) => {
  const decisions = await review(page, true)
  await expect(page.getByRole('alert')).toContainText(/stage 3.*session.*query.*incident/i)
  await expect(page.getByTestId('plan-approval-actions')).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Reject plan' })).toBeVisible()
  expect(decisions).toEqual([])
})
