import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { ADMIN1, ALPHA_ID, AgentsMock, installAgentsMock } from './mocks/agents'

const role = 'sage_agentb_k2m4q7x9ab'
const at = '2026-12-15T10:18:02.922502Z'
const entry = { id: 152, id_text: '152', at, verdict: 'blocked', reason: 'agent_classification',
  step: 'D5', classes: ['pii'], task_id: 'sync-747', envelope_hash: '31a0' }
const orders = { database: 'orders', roles: [role],
  sessions: [{ pid: 4242, role, state: 'active', query_start: at }],
  statements: [{ query_id: '5812', role, calls: 17, rows: 70, total_exec_ms: 8,
    query: 'SELECT order_id FROM orders WHERE tenant = $1' }],
  queries: [entry],
  attribution: { source: 'pg_stat_statements', complete: true, dropped: false } }
const pageOne = { principal_id: ALPHA_ID, items: [orders],
  from: '2026-12-14T10:20:00Z', to: '2026-12-15T10:20:00Z',
  gaps: [{ database: 'primary', reason: 'unavailable' }] }

async function open(page: Page, damaged = false) {
  const mutations: string[] = []
  const reads: URL[] = []
  await mockAllAPIs(page)
  await installAgentsMock(page, new AgentsMock(), ADMIN1)
  page.on('request', req => {
    const path = new URL(req.url()).pathname
    if (req.method() !== 'GET' && path.startsWith('/api/v1/agents')) mutations.push(path)
  })
  await page.route('**/api/v1/agents/*/activity*', route => {
    reads.push(new URL(route.request().url()))
    const json = damaged && reads.length === 1 ? { ...pageOne, principal_id: 'other' } : pageOne
    return route.fulfill({ json })
  })
  await page.goto('/#/agents')
  await page.getByTestId('agent-open-alpha').click()
  await expect(page.getByTestId('agent-detail-name')).toHaveText('alpha')
  return { mutations, reads }
}

for (const [width, height] of [[390, 844], [1366, 768]]) {
  test('locate the last observed task without opening settings at ' + width, async ({ page }) => {
    await page.setViewportSize({ width, height })
    const { mutations, reads } = await open(page)
    await expect(page.getByTestId('agent-activity-orders')).toContainText('4242')
    await page.evaluate(() => document.fonts.ready)
    const box = await page.getByTestId('agent-activity').boundingBox()
    console.log(JSON.stringify({ width, box }))
    await page.screenshot({ path: `activity-${width}.png` })
    const pulse = page.getByTestId('agent-activity-summary')
    await expect(pulse).toBeInViewport({ ratio: 1 })
    await expect(page.getByTestId('agent-detail-name')).toBeInViewport({ ratio: 1 })
    for (const value of ['orders', 'sync-747', 'blocked', '1 live session', 'primary']) {
      await expect(pulse).toContainText(value, { ignoreCase: true })
    }
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth)
    expect(overflow).toBeLessThanOrEqual(width)
    expect(reads.map(url => url.searchParams.get('partial'))).toEqual(['1'])
    expect(mutations).toEqual([])
  })
}

test('discard another principal’s response, then recover with one keyboard retry', async ({
  page,
}) => {
  const { mutations, reads } = await open(page, true)
  await expect(page.getByTestId('agent-activity-error')).toBeVisible()
  await expect(page.getByTestId('agent-detail')).not.toContainText('sync-747')
  const retry = page.getByRole('button', { name: 'Refresh activity' })
  await retry.focus()
  await page.keyboard.press('Enter')
  await expect(page.getByTestId('agent-activity-summary')).toContainText('sync-747')
  expect(reads).toHaveLength(2)
  expect(mutations).toEqual([])
})

for (const [width, height] of [[390, 844], [1366, 768]]) {
  test('a scoped freeze is understandable before a click at ' + width, async ({ page }) => {
    await page.setViewportSize({ width, height })
    await mockAllAPIs(page)
    await installAgentsMock(page, new AgentsMock(), { ...ADMIN1, role: 'operator' })
    const writes: string[] = []
    page.on('request', req => {
      if (req.url().includes('/agents') && req.method() !== 'GET') writes.push(req.method())
    })
    const failed = { ...entry, id_text: '9223372036854775807', id: Number('9223372036854775807'),
      task_id: 'rollup-441', verdict: 'execute', reason: 'sqlstate_57014' }
    const incomplete = { ...orders, queries: [failed],
      attribution: { complete: false, dropped: true, reason: 'entries_missing' } }
    const json = { ...pageOne, gaps: [{ database: 'primary', reason: 'unbound' }],
      items: [incomplete] }
    await page.route('**/api/v1/agents/*/activity*', route => route.fulfill({ json }))
    await page.goto('/#/agents')
    await page.getByTestId('agent-open-alpha').click()
    const head = page.getByTestId('agent-activity-summary')
    await expect(head).toContainText('rollup-441')
    await expect(head).toContainText(/failed/i)
    await expect(head).toContainText(/incomplete/i)
    await page.evaluate(() => document.fonts.ready)
    await page.screenshot({ path: `freeze-${width}.png` })
    const control = page.getByTestId('agent-freeze-section')
    await expect(head).toBeInViewport({ ratio: 1 })
    await expect(control).toContainText(/end.*session/i)
    await expect(control).toContainText(/logins/i)
    await expect(control).toContainText(/tokens/i)
    await expect(control).toContainText(/report/i)
    await expect(page.getByTestId('agent-freeze')).toBeDisabled()
    await expect(page.getByTestId('agent-freeze')).toBeInViewport({ ratio: 1 })
    await expect(page.getByTestId('agents-kill-open')).toHaveCount(0)
    await page.getByText(/inspect database evidence/i).click()
    const record = page.getByTestId('agent-activity-orders')
    await expect(record).toContainText('9223372036854775807')
    await expect(record).toContainText('sqlstate_57014')
    expect(writes).toEqual([])
  })
}

test('identifies freeze authority before acting', async ({ page }) => {
  const { mutations } = await open(page)
  const control = page.getByTestId('agent-freeze-section')
  await expect(control).toContainText(/operators and admins/i)
  await expect(control).toContainText(/across databases/i)
  await expect(control).toContainText(/cancel.*approvals/i)
  await expect(page.getByLabel('Reason to freeze this agent')).toBeEditable()
  expect(mutations).toEqual([])
})
