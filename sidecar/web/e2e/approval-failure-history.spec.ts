import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs, mockPendingActions } from './fixtures'

// One client follows one refusal. Concurrent ownership is covered by the Go API suite.
const identity = { id: 73, queue_id: 73, database: 'primary' }
const expires = '2099-01-01T00:00:00Z'
const sql = 'ANALYZE public.orders'

async function acceptedApproval(page: Page, posts: string[]) {
  const pending = {
    ...mockPendingActions.pending[0], id: 73, database_name: 'primary', eligible: true,
    lifecycle_state: 'pending', blocked_reason: '', policy_decision: 'queue_for_approval',
    cooldown_until: null, expires_at: expires,
  }
  await page.route(url => url.pathname === '/api/v1/actions/pending', route =>
    route.fulfill({ json: { ...mockPendingActions, pending: posts.length ? [] : [pending] } }))
  await page.route('**/api/v1/approvals**', route => {
    const req = route.request()
    if (req.method() === 'GET') return route.fulfill({ json: { cards: posts.length ? [] : [{
      ...identity, card_hash: 'reviewed', status: 'pending', title: 'Analyze orders',
      action_type: 'analyze_table', sql, targets: ['public.orders'],
      why_approval: [], evidence: [], rationale: { text: 'Stale statistics' },
      predicted_effect: {}, rollback: { class: 'no_rollback_needed' },
      risk: { tier: 'safe', guardrails: [], post_checks: [] }, expires_at: expires,
    }] } })
    posts.push(new URL(req.url()).pathname)
    return route.fulfill({ status: 202, json: {
      ...identity, status: 'executing', ok: true, execution_started: true, label: 'Working',
    } })
  })
}

for (const logged of [true, false]) {
  test(`failed approval opens its history without repeating work, logged=${logged}`, async ({
    page,
  }) => {
    await mockAllAPIs(page)
    const posts: string[] = []
    await acceptedApproval(page, posts)
    await page.route('**/api/v1/changes/**', route => route.fulfill({ json: {
      ...identity, ok: false, executed: false, status: 'failed', run_state: 'failed',
      action_log_id: logged ? 901 : null, failure: { code: 'no_access', detail: 'private detail' },
      error: 'private detail',
    } }))
    const row = {
      id: logged ? '901' : '73', record_kind: logged ? 'executed' : 'queued',
      ledger_key: logged ? 'log:901' : 'queue:73', database_name: 'primary', queue_id: 73,
      action_type: 'analyze', status: 'failed', outcome: 'failed', verification_status: 'failed',
      proposed_at: new Date().toISOString(), proposed_sql: sql,
    }
    await page.route(url => url.pathname === '/api/v1/actions', route =>
      route.fulfill({ json: { actions: logged ? [] : [row], total: logged ? 0 : 1 } }))
    await page.route(url => url.pathname === '/api/v1/actions/901', route =>
      route.fulfill({ json: { ...row, executed_at: new Date().toISOString(), sql_executed: sql } }))
    await page.goto('/#/changes')
    await page.getByTestId('actions-tab-pending').click()
    await page.getByTestId('approval-approve').click()
    const notice = page.getByRole('region', { name: 'Approved changes' })
    await expect(notice.getByRole('alert')).toContainText('PostgreSQL denied permission')
    await expect(notice).not.toContainText('private detail')
    await notice.getByRole('link').click()
    const key = logged ? 'action=901' : 'tab=executed'
    await expect(page).toHaveURL(new RegExp('#/changes[?]' + key + '&database=primary$'))
    const table = page.getByTestId('executed-actions-table')
    await expect(table).toContainText(/failed/i)
    await expect(table).toContainText('Analyze')
    await expect(table).toContainText('primary')
    const detail = logged ? 'Execution unconfirmed' : 'Proposed: Update query-planning statistics'
    await expect(table).toContainText(detail)
    await expect(table).not.toContainText('Updated statistics')
    expect(posts).toEqual(['/api/v1/approvals/73/approve'])
  })
}
