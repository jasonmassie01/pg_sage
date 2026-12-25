import { test, expect, type Page } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import {
  ADMIN1, ADMIN2, ALPHA_ID, AgentsMock, fixtureReviewKey, installAgentsMock,
} from './mocks/agents'

// Browser contexts share one mock. The real conditional write is tested in agentguard.
const release = '/api/v1/agents/kill/release'
const lift = '/api/v1/agents/' + ALPHA_ID + '/unfreeze'

async function open(page: Page, mock: AgentsMock, user = ADMIN1) {
  await mockAllAPIs(page)
  await installAgentsMock(page, mock, user)
  await page.goto('/#/agents')
  await expect(page.getByTestId('agents-table')).toBeVisible()
}

async function submit(page: Page, id: string, path: string, status: number) {
  const target = page.getByTestId(id)
  await expect(target).toBeEnabled()
  await target.focus()
  const response = page.waitForResponse('**' + path)
  await target.press('Enter')
  const received = await response
  expect(received.status()).toBe(status)
  return received.json()
}

for (const scope of ['fleet', 'database'] as const) {
  test(scope + ' replacement needs fresh review and a new reason', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    const mock = new AgentsMock()
    const target = scope === 'fleet' ? '' : 'orders'
    const id = scope === 'fleet' ? 'fleet' : 'database-orders'
    const reason = page.getByTestId('agents-freeze-reason-' + id)
    const button = 'agents-freeze-release-' + id
    mock.seedFreeze(scope, target, 'first emergency')
    await open(page, mock)
    const row = page.getByTestId('agents-freeze-' + id)
    await expect(row).toContainText('first emergency')
    await reason.fill('first cleared')
    mock.freezes = []
    mock.seedFreeze(scope, target, 'replacement emergency')
    expect(await submit(page, button, release, 409)).toMatchObject({ code: 'review_changed' })
    await expect(page.getByTestId(button)).toHaveCount(0)
    await expect(row).toContainText('review_changed')
    expect(mock.freezes[0].pending).toBeNull()
    await page.getByTestId('agents-freeze-refresh-' + id).press('Enter')
    await expect(row).toContainText('replacement emergency')
    await expect(reason).toHaveValue('')
    await expect(page.getByTestId(button)).toBeDisabled()
    expect(mock.calls('POST', release)).toHaveLength(1)
    await reason.fill('replacement reviewed')
    expect(await submit(page, button, release, 202)).toMatchObject({ pending: true })
    const expected = target ? { scope, database: target } : { scope: 'all' }
    expect(mock.calls('POST', release).map(c => c.body)).toEqual([
      { ...expected, reason: 'first cleared', review_key: fixtureReviewKey(41) },
      { ...expected, reason: 'replacement reviewed', review_key: fixtureReviewKey(42) },
    ])
  })
}

test('a stale drawer cannot become the second approver without seeing the first',
  async ({ page, browser }) => {
    const mock = new AgentsMock()
    mock.kill({ scope: 'all', reason: 'investigate' }, ADMIN1)
    mock.truncated = true
    await open(page, mock, ADMIN2)
    await page.getByTestId('agent-open-alpha').click()
    const evidence = page.getByTestId('agent-unfreeze-evidence')
    await expect(evidence).toContainText(ALPHA_ID)
    await expect(evidence).toContainText('kill: investigate')
    const input = page.getByTestId('agent-unfreeze-reason')
    await input.fill('old decision')
    const first = await browser.newPage()
    try {
      await open(first, mock)
      await first.getByTestId('agent-open-alpha').click()
      await first.getByTestId('agent-unfreeze-reason').fill('initial decision')
      expect(await submit(first, 'agent-unfreeze', lift, 202)).toMatchObject({
        pending: true, request_id: 43, requested_by: ADMIN1.email,
      })
    } finally {
      await first.close()
    }
    expect(await submit(page, 'agent-unfreeze', lift, 409)).toMatchObject({
      code: 'review_changed',
    })
    await expect(page.getByTestId('agent-unfreeze')).toHaveCount(0)
    await expect(page.getByTestId('agent-unfreeze-error')).toContainText('review_changed')
    expect(mock.agents[0].status).toBe('frozen')
    await page.getByTestId('agent-unfreeze-refresh').press('Enter')
    await expect(evidence).toContainText('#43')
    await expect(evidence).toContainText(ADMIN1.email)
    await expect(input).toHaveValue('')
    expect(mock.calls('POST', lift)).toHaveLength(2)
    await input.fill('reviewed first vote')
    expect(await submit(page, 'agent-unfreeze', lift, 202)).toMatchObject({
      applied: true, pending: false, request_id: 43, quorum: 2,
    })
    await expect(page.getByTestId('agent-status-alpha')).toHaveText('active')
    expect(mock.calls('POST', lift).map(c => c.body)).toEqual([
      { reason: 'initial decision', review_key: fixtureReviewKey(101) },
      { reason: 'old decision', review_key: fixtureReviewKey(101) },
      { reason: 'reviewed first vote', review_key: fixtureReviewKey(101, 43) },
    ])
  })
