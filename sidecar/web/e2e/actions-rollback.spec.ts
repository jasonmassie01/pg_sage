// actions-rollback.spec.ts (dashboard-14): the "Retry rollback" row of the
// Actions ledger (executor-07 CHECK-31) in the real bundle with real
// clicks. A withheld (rollback_skipped) or failed rollback offers Retry,
// shows why it did not run, and posts only after Confirm with today's body.
// Payloads: e2e/mocks/actions.ts.
// No concurrency tests: each test drives one page and one dialog.

import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { executedRow, rollbackBody, rollbackReason, routeActions } from './mocks/actions'

test.beforeEach(async ({ page }) => {
  await mockAllAPIs(page)
})

async function openExecutedRow(page: Page) {
  await page.goto('/#/actions')
  await page.getByTestId('actions-tab-executed').click()
  const table = page.getByTestId('executed-actions-table')
  await expect(table).toBeVisible()
  await table.getByRole('button', { name: 'Expand row' }).first().click()
  return table
}

test('Undo names the installed index target before a history row is opened', async ({ page }) => {
  const row = executedRow({
    run_state: 'done', result_state: 'checking', outcome: 'success', label: 'Done',
    result_text: 'Checking the effect.', index_target: '"public"."order_items"',
    sql_executed: 'CREATE INDEX CONCURRENTLY idx_s ON public.order_items(order_id)',
    rollback_preview_sql: 'DROP INDEX CONCURRENTLY public.idx_s', rollback_reason: '',
    rollback_risk: 'moderate', undo_available: true,
  })
  const posts = await routeActions(page, { ledger: () => [row] })
  await page.goto('/#/changes')
  await page.getByTestId('actions-tab-executed').click()
  const table = page.getByTestId('executed-actions-table')
  const action = table.getByRole('row').filter({ hasText: 'order_items' })
  await expect(action.getByRole('button', { name: 'Expand row' })).toBeVisible()
  const undo = action.getByRole('button', { name: /^Undo:.*order_items.*orders/ })
  await expect(undo).toHaveText('Undo')
  await undo.click()
  const dialog = page.getByRole('dialog', { name: 'Roll back action 9' })
  await expect(dialog.getByTestId('confirm-dialog-sql'))
    .toContainText('DROP INDEX CONCURRENTLY public.idx_s')
  await expect(dialog.getByTestId('confirm-dialog-confirm')).toBeDisabled()
  expect(posts).toEqual([])
  await dialog.getByTestId('confirm-dialog-reason').fill(rollbackReason)
  await dialog.getByTestId('confirm-dialog-confirm').click()
  await expect(dialog).toBeHidden()
  expect(posts).toEqual([{ url: '/api/v1/actions/9/rollback?database=orders', body: rollbackBody }])
})

test('executor-07 CHECK-31: a rollback_skipped row offers Retry rollback with its reason',
  async ({ page }) => {
    const posts = await routeActions(page, { ledger: () => [executedRow()] })
    const table = await openExecutedRow(page)
    await expect(table.getByText('Rollback Reason')).toBeVisible()
    await expect(table.getByText('emergency stop active; automatic rollback withheld'))
      .toBeVisible()
    const button = page.getByTestId('rollback-action-button')
    await expect(button).toHaveText('Retry rollback')

    await button.click()
    const dialog = page.getByRole('dialog', { name: 'Roll back action 9' })
    await expect(dialog).toBeVisible()
    await expect(dialog.getByTestId('confirm-dialog-sql'))
      .toContainText('DROP INDEX CONCURRENTLY IF EXISTS idx_s')
    await expect(dialog.getByTestId('confirm-dialog-database')).toHaveText('Database: orders')
    expect(posts, 'nothing is sent before Confirm').toEqual([])
    // ux-01b: Confirm waits for the operator's reason.
    await expect(dialog.getByTestId('confirm-dialog-confirm')).toBeDisabled()
    await dialog.getByTestId('confirm-dialog-reason').fill(rollbackReason)

    await dialog.getByTestId('confirm-dialog-confirm').click()
    await expect(dialog).toBeHidden()
    expect(posts).toEqual([
      { url: '/api/v1/actions/9/rollback?database=orders', body: rollbackBody },
    ])
  })

test('Retry moves the row from rollback_skipped to Rolled Back', async ({ page }) => {
  let outcome = 'rollback_skipped'
  const posts = await routeActions(page, {
    ledger: () => [executedRow({ outcome,
      rollback_reason: outcome === 'rolled_back' ? rollbackReason
        : 'emergency stop active; automatic rollback withheld' })],
    rollback: () => {
      outcome = 'rolled_back'
      return { status: 200, json: {
        ok: true, database: 'orders', action_id: '9', status: 'rolled_back',
      } }
    },
  })
  const table = await openExecutedRow(page)
  await expect(table.getByRole('row').nth(1)).toContainText('rollback_skipped')
  await page.getByTestId('rollback-action-button').click()
  await page.getByTestId('confirm-dialog-reason').fill(rollbackReason)
  await page.getByTestId('confirm-dialog-confirm').click()

  await expect(page.getByText('Action 9 rolled back')).toBeVisible()
  await expect(table.getByRole('row').nth(1)).toContainText('Rolled Back')
  await expect(table.getByRole('row').nth(1)).not.toContainText('rollback_skipped')
  // A rolled-back row can no longer be rolled back: the retry is gone.
  const expander = table.getByTestId('row-expander').first()
  if (await expander.getAttribute('aria-expanded') !== 'true') await expander.click()
  await expect(expander).toHaveAttribute('aria-expanded', 'true')
  await expect(table.getByText(rollbackReason)).toBeVisible()
  await expect(page.getByTestId('rollback-action-button')).toHaveCount(0)
  expect(posts).toHaveLength(1)
})

test('a rollback_failed row offers Retry rollback too', async ({ page }) => {
  await routeActions(page, {
    ledger: () => [executedRow({ outcome: 'rollback_failed',
      rollback_reason: 'DROP INDEX failed: lock timeout' })],
  })
  const table = await openExecutedRow(page)
  await expect(table.getByText('DROP INDEX failed: lock timeout')).toBeVisible()
  await expect(page.getByTestId('rollback-action-button')).toHaveText('Retry rollback')
})

test('an abandoned revert offers no retry', async ({ page }) => {
  await routeActions(page, {
    ledger: () => [executedRow({
      rollback_reason: 'revert refused: the index is no longer owned by pg_sage' })],
  })
  const table = await openExecutedRow(page)
  await expect(table.getByText(/revert refused: the index is no longer owned/)).toBeVisible()
  await expect(page.getByTestId('rollback-action-button')).toHaveCount(0)
})

test('an executed row with no stored rollback SQL shows a disabled button and why',
  async ({ page }) => {
    const posts = await routeActions(page, {
      ledger: () => [executedRow({ outcome: 'success', rollback_sql: '',
        rollback_reason: '' })],
    })
    await openExecutedRow(page)
    const button = page.getByTestId('rollback-action-button')
    await expect(button).toBeDisabled()
    await expect(button).toHaveText('Roll Back Action')
    await expect(page.getByTestId('rollback-unavailable-reason'))
      .toHaveText('No rollback SQL was stored for this action, so pg_sage cannot roll it back.')
    expect(posts).toEqual([])
  })

test('a changed execution cannot be retried from the stale dialog', async ({ page }) => {
  let header = ''
  const posts = await routeActions(page, {
    ledger: () => [executedRow()],
    rollback: req => {
      header = req.headers()['if-match']
      return { status: 412, json: { error: 'Execution changed. Refresh and review again.' } }
    },
  })
  await openExecutedRow(page)
  await page.getByTestId('rollback-action-button').click()
  await page.getByTestId('confirm-dialog-reason').fill(rollbackReason)
  const confirm = page.getByTestId('confirm-dialog-confirm')
  await confirm.click()
  await expect(page.getByTestId('confirm-dialog-error')).toContainText('Execution changed')
  await expect(confirm).toBeDisabled()
  await page.getByTestId('confirm-dialog-reason').press('Enter')
  await expect(page.getByTestId('confirm-dialog-cancel')).toBeEnabled()
  await page.getByTestId('confirm-dialog-cancel').click()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  expect(header).toBe('"' + 'f'.repeat(64) + '"')
  expect(posts).toEqual([{ url: '/api/v1/actions/9/rollback?database=orders', body: rollbackBody }])
})

test('an unreviewed history row cannot be reversed', async ({ page }) => {
  const posts = await routeActions(page, {
    ledger: () => [executedRow({ rollback_review: undefined })],
  })
  await openExecutedRow(page)
  await expect(page.getByTestId('rollback-action-button')).toBeDisabled()
  await expect(page.getByTestId('rollback-unavailable-reason')).toContainText('Refresh')
  expect(posts).toEqual([])
})
