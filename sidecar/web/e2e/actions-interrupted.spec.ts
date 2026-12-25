import { expect, test } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { routeActions } from './mocks/actions'

// action_queue rows via buildQueuedActionLedgerMap, with the short messages
// written by the plan engine's stopReceipt. No live approvals or database calls.
const stops = [
  {
    status: 'blocked', label: 'Blocked', finding: '52',
    reason: 'This step did not run. Reconcile the earlier attempt for finding 52, '
      + 'then cancel this plan.',
  },
  {
    status: 'indeterminate', label: 'Outcome unknown', finding: '53',
    reason: 'This step may have run. Reconcile the current attempt, then cancel this plan.',
  },
  {
    status: 'executed_but_unrecorded', label: 'Ran without a record', finding: '54',
    reason: 'This step ran without a recorded result. Reconcile the current attempt, '
      + 'then cancel this plan.',
  },
]

function history() {
  return stops.map(({ status, reason, finding }, i) => ({
    record_kind: 'queued', ledger_key: `queue:${15 + i}`, id: String(15 + i),
    action_type: 'create_index', database_name: 'orders', finding_id: finding,
    status, outcome: status, rollback_reason: reason, action_risk: 'safe',
    verification_status: i ? status : 'not_started', attempt_count: i ? 1 : 0,
    sql_executed: 'CREATE INDEX idx ON t(a)', rollback_sql: 'DROP INDEX idx',
    executed_at: new Date().toISOString(),
  }))
}

for (const width of [390, 1280]) {
  test(`History explains a blocked or unresolved change at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 840 })
    await mockAllAPIs(page)
    const posts = await routeActions(page, { ledger: history })
    await page.goto('/#/actions')
    await page.getByTestId('actions-tab-executed').click()
    const table = page.getByTestId('executed-actions-table')
    for (const [index, stop] of stops.entries()) {
      const label = page.getByText(stop.label, { exact: true })
      const row = table.getByRole('row').filter({ has: label })
      await expect(row).toHaveCount(1)
      await expect(row).not.toContainText(/safe|verified|success|approved/i)
      await row.getByRole('button', { name: 'Expand row' }).click()
      await expect(table.getByText(stop.reason)).toBeVisible()
      await expect(table.getByText(`Change #${15 + index}`)).toBeVisible()
      await expect(table.getByText(`Issue #${stop.finding}`)).toBeVisible()
      await expect(table.getByText(/do not retry/i)).toBeVisible()
      await expect(table.getByTestId('rollback-action-button')).toHaveCount(0)
      await expect(table.getByText(/SQL Executed|Rollback SQL|DROP INDEX/)).toHaveCount(0)
      await row.getByRole('button', { name: 'Collapse row' }).click()
      await expect(table.getByText(stop.reason)).toHaveCount(0)
    }
    expect(posts).toEqual([])
  })
}
