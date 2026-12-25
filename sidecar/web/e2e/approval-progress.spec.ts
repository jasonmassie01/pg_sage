import { expect, test, type BrowserContext } from '@playwright/test'
import { mockAllAPIs, mockPendingActions } from './fixtures'

test('accepted approval leaves one change number to follow in Changes', async ({
  page, context,
}) => {
  await mockAllAPIs(page)
  const id = 73
  const database = 'primary'
  const posts: string[] = []
  const reads: string[] = []
  await page.route('**/api/v1/changes/**', route => {
    const request = route.request()
    const url = new URL(request.url())
    reads.push(request.method() + ' ' + url.pathname + url.search)
    const progress = reads.length === 1
      ? { status: 'executing', execution_started: true, label: 'Working', run_state: 'running' }
      : { status: 'executed', executed: true, label: 'Done, checking that it helps',
        run_state: 'done', result_state: 'checking', action_log_id: 901 }
    return route.fulfill({ json: { id, queue_id: id, ok: true, database, ...progress } })
  })
  const pending = [{
    ...mockPendingActions.pending[0], id, database_name: database, eligible: true,
    lifecycle_state: 'pending', blocked_reason: '', policy_decision: 'queue_for_approval',
    cooldown_until: null, expires_at: '2099-01-01T00:00:00Z',
  }]
  await page.route(url => url.pathname === '/api/v1/actions/pending', route =>
    route.fulfill({ json: { ...mockPendingActions, pending } }))
  await page.route('**/api/v1/approvals**', route => {
    const req = route.request()
    if (req.method() === 'GET') return route.fulfill({ json: { cards: [{
      queue_id: id, database, card_hash: 'reviewed', status: 'pending', title: 'Analyze orders',
      action_type: 'analyze_table', sql: 'ANALYZE public.orders', targets: ['public.orders'],
      why_approval: [], evidence: [], rationale: { text: 'Stale statistics' },
      predicted_effect: {}, rollback: { class: 'no_rollback_needed' },
      risk: { tier: 'safe', guardrails: [], post_checks: [] }, expires_at: pending[0].expires_at,
    }] } })
    posts.push(req.url())
    return route.fulfill({ status: 202, json: {
      id, queue_id: id, database, status: 'executing', ok: true, execution_started: true,
      label: 'Working',
    } })
  })
  await page.goto('/#/actions')
  await page.getByTestId('actions-tab-pending').click()
  await page.getByTestId('approval-approve').click()
  await expect(page.getByText(/73.*primary.*In progress.*History.*pending/i)).toBeVisible()
  expect(posts).toHaveLength(1)
  expect(posts[0]).toContain('/api/v1/approvals/73/approve?database=primary')
  const notice = page.getByRole('region', { name: 'Approved changes' })
  await expect(notice).toContainText('Working')
  await expect(notice).toContainText('Done, checking that it helps', { timeout: 9000 })
  await expect(notice.getByRole('link')).toHaveAttribute('href',
    '#/changes?action=901&database=primary')
  expect(reads).toEqual(Array(2).fill('GET /api/v1/changes/73?database=primary'))
  await page.close()
  await revisit(context, 'progress', posts)
  await revisit(context, 'executed', posts)
  expect(posts).toHaveLength(1)
})

// Server receipts outlive the document. Open clean tabs with the same
// queue number, first while approved, then with the action log recorded.
async function revisit(context: BrowserContext, phase: 'progress' | 'executed', posts: string[]) {
  const tab = await context.newPage()
  await mockAllAPIs(tab)
  const base = { database_name: 'primary', action_type: 'analyze', queue_id: 73 }
  const row = phase === 'progress'
    ? { ...base, id: '73', ledger_key: 'queue:73', record_kind: 'queued', status: 'approved',
      outcome: 'approved', proposed_sql: 'ANALYZE public.orders',
      proposed_at: new Date().toISOString() }
    : { ...base, id: '901', ledger_key: 'log:901', record_kind: 'executed', outcome: 'success',
      sql_executed: 'ANALYZE public.orders', verification_status: 'verified',
      executed_at: new Date().toISOString() }
  await tab.route(url => url.pathname === '/api/v1/actions/pending', r =>
    r.fulfill({ json: { pending: [], scheduled: [], total: 0 } }))
  await tab.route(url => url.pathname === '/api/v1/actions', r =>
    r.fulfill({ json: { actions: [row], total: 1 } }))
  await tab.route('**/api/v1/approvals**', r => {
    if (r.request().method() === 'POST') posts.push(r.request().url())
    return r.fulfill({ json: { cards: [] } })
  })
  await tab.goto('/#/changes')
  await tab.getByTestId(`actions-tab-${phase}`).click()
  const table = tab.getByTestId('executed-actions-table')
  await expect(table).toContainText(phase === 'progress' ? 'Approved' : 'Updated statistics')
  await expect(table).not.toContainText(phase === 'progress' ? 'Updated statistics' : 'Approved')
  await tab.close()
}
