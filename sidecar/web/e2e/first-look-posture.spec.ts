import { expect, test, type Page, type TestInfo } from '@playwright/test'
import { mockAllAPIs, mockAuthMe } from './fixtures'
import { OK_CHECKS, report, routeFirstLook } from './mocks/firstlook'

const section = 'agent_posture'
const ok = { rule: 'AP-01', section, status: 'ok' }
const failed = { rule: 'AP-02', section, status: 'degraded',
  note: 'Could not read active sessions. Check the monitoring role.' }
const limited = { rule: 'AP-06', section, status: 'ok',
  note: 'relations: first 50,000 rows read, later rows not checked' }
const scope = 'primary'
const specs = [
  { id: 'desktop', width: 1366, height: 768, role: 'operator', checks: [failed,
    { ...failed, rule: 'AP-03', note: 'Statement timeout after 5 seconds.' }] },
  { id: 'mobile', width: 390, height: 844, role: 'viewer', checks: [ok, failed, limited] },
]

async function capture(page: Page, info: TestInfo, id: string) {
  const panel = page.getByRole('region', { name: 'First look' })
  await expect(panel).toContainText('primary: 1,240 relations')
  await info.attach('first-look-' + id + '.png', {
    contentType: 'image/png', body: await panel.screenshot({ animations: 'disabled' }),
  })
  const fits = await panel.evaluate(el => el.scrollWidth <= el.clientWidth)
  expect(fits).toBe(true)
  return panel
}

for (const row of specs) {
  test('first look exposes missing agent checks on ' + row.id, async ({ page }, info) => {
    await page.setViewportSize({ width: row.width, height: row.height })
    await mockAllAPIs(page)
    await page.route('**/api/v1/auth/me', route =>
      route.fulfill({ json: { ...mockAuthMe, role: row.role } }))
    const rechecks: string[] = []
    await page.route('**/api/v1/first-look/recheck**', route => {
      const request = route.request()
      rechecks.push(request.method() + ' ' + new URL(request.url()).search)
      return route.fulfill({ json: { ok: true } })
    })
    await routeFirstLook(page, () => {
      const checks = [...OK_CHECKS, ...(rechecks.length ? [ok] : row.checks)]
      return { json: { databases: [{ database: scope, report: report(scope, { checks }) }] } }
    })
    await page.goto('/#/?database=' + scope)
    const panel = await capture(page, info, row.id)
    const posture = panel.getByRole('region', { name: 'Agent posture' })
    await expect(posture).not.toContainText('No agent posture problems found.')
    await expect(posture).toContainText(failed.note)
    await expect(posture).toContainText('database ' + scope)
    expect(rechecks).toEqual([])
    const recheck = panel.getByRole('button', { name: 'Re-check' })
    if (row.role === 'viewer') {
      await expect(posture).toContainText('1 completed check (AP-01)')
      await expect(posture).toContainText(limited.note)
      await expect(posture).toContainText(/operator or admin/i)
      await expect(recheck).toHaveCount(0)
    } else {
      await expect(posture).toContainText(/no checks completed/i)
      await recheck.focus()
      await recheck.press('Enter')
      await expect(posture).toContainText('No agent posture problems found.')
      await expect(posture).not.toContainText(failed.note)
      expect(rechecks).toEqual(['POST ?database=primary'])
    }
  })
}

test('a capped exposure remains actionable on a narrow phone', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 740 })
  await mockAllAPIs(page)
  const check = { rule: 'AP-17', section, status: 'finding', truncated: true,
    note: '2 more not shown' }
  const exposure = { rule: check.rule, section, severity: 'critical', object: 'automation',
    title: 'The agent role owns tables', suggested_sql: 'CREATE ROLE automation_reader;' }
  const checks = [...OK_CHECKS, ok, check]
  const data = report(scope, { checks, items: [exposure] })
  await routeFirstLook(page, () => ({ json: { databases: [{ database: scope, report: data }] } }))
  await page.goto('/#/?database=' + scope)
  const posture = page.getByRole('region', { name: 'Agent posture' })
  await expect(posture).toContainText('1 with findings')
  await expect(posture).toContainText(check.note)
  await expect(posture).toContainText(exposure.title)
  await expect(posture.locator('pre')).toHaveText(exposure.suggested_sql)
  await expect(posture).toContainText('pg_sage never runs it')
  await expect(posture).not.toContainText('No agent posture problems found')
  expect(await posture.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
})
