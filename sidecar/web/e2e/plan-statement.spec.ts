import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { fleetInventory } from './mocks/cases'
import { fivePlan, routePlans } from './mocks/plans'

const target = '-9223372036854775807'
const goal = `Reduce mean duration for query ${target} on public.pilot_ops`
const create = 'CREATE INDEX CONCURRENTLY pilot_ops_region ON public.pilot_ops (region)'
const undo = 'DROP INDEX CONCURRENTLY IF EXISTS "public"."pilot_ops_region"'
const expiry = '2099-12-21T05:25:12Z'

async function visit(page: Page) {
  await mockAllAPIs(page)
  const inventory = fleetInventory()
  const [owner] = inventory.databases
  owner.status.trust_level = 'observation'
  Object.assign(owner.status, { collector_last_run: '2026-12-21T04:25:04Z' })
  await page.route(url => url.pathname === '/api/v1/databases',
    route => route.fulfill({ json: inventory }))
  const detail = fivePlan()
  const [first] = detail.plan.steps
  const scope = { objects: ['public.pilot_ops'], queryids: [Number(target)],
    queryids_text: [target] }
  Object.assign(first, { proposed_sql: create, rollback_sql: undo, metric: 'time_per_call',
    action_risk: 'moderate', expected_source: 'none',
    evidence_ids: ['schema/table/public.pilot_ops'],
    target_queryids: scope.queryids, target_queryids_text: scope.queryids_text,
    min_evidence: { min_calls: 30, min_samples: 15 } })
  Object.assign(detail.plan, { goal, scope, origin: 'generator', origin_ref: 'review-pilot:2',
    pack_hash: 'aa'.repeat(32), created_by: 'review-pilot:' + 'cd'.repeat(32),
    evidence_expires_at: expiry, steps: [first], edges: [] })
  detail.coverage = detail.coverage.slice(0, 1)
  const decisions = await routePlans(page, detail)
  await page.goto('/#/changes?tab=plans&plan=7&database=orders')
  await expect(page.getByTestId('plan-stage-sql-1')).toHaveText(create)
  await page.evaluate(() => document.fonts.ready)
  return decisions
}

for (const [width, height] of [[390, 844], [1366, 768]]) {
  test('read the actual index request and risk before deciding at ' + width, async ({ page }) => {
    await page.setViewportSize({ width, height })
    const decisions = await visit(page)
    const head = page.getByTestId('plan-header')
    const sql = page.getByTestId('plan-stage-sql-1')
    console.log('plan', JSON.stringify({ width, sql: await sql.boundingBox() }))
    await page.screenshot({ path: `statement-${width}.png` })
    await expect.soft(sql).toBeInViewport({ ratio: 1 })
    await expect.soft(head).toContainText(/moderate risk/i)
    const proof = page.getByText('No pre-production test recorded', { exact: true })
    await expect.soft(proof).toBeInViewport({ ratio: 1 })
    await expect(head).toContainText('orders · Plan #7')
    await expect(page.getByTestId('monitoring-context')).toBeInViewport()
    const source = page.getByRole('link', { name: 'Source investigation #2' })
    await expect(source).toHaveAttribute('href', '#/review?db=orders&run=2')
    await expect(source).toBeInViewport({ ratio: 1 })
    const window = head.getByText(/approval closes/i)
    await expect(window).toBeInViewport({ ratio: 1 })
    await expect(window).toContainText(/sooner if the issue clears/i)
    await window.press('Enter')
    await expect(head.getByText(/checks the evidence again/i)).toBeVisible()
    await window.press('Enter')
    await expect(head.getByText(/checks the evidence again/i)).toBeHidden()
    await expect(page.getByTestId('plan-stage-rollback-1')).toHaveText(undo)
    const query = page.getByRole('link', { name: target }).first()
    await expect(query).toHaveAttribute('href', new RegExp(target + '.*orders'))
    await head.getByText('Evidence pack', { exact: true }).press('Enter')
    await expect(head.getByText('aa'.repeat(32))).toBeVisible()
    await head.getByText('Receipt digest', { exact: true }).press('Enter')
    await expect(head.getByText('cd'.repeat(32))).toBeVisible()
    const scrollWidth = await page.evaluate(() => document.documentElement.scrollWidth)
    expect(scrollWidth).toBeLessThanOrEqual(width)
    expect(decisions).toEqual([])
  })
}
