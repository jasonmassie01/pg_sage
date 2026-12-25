import { expect, test } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { routeFleet } from './mocks/cases'
import { planDetail, routePlans, withRuntimes } from './mocks/plans'

for (const width of [390, 1366]) {
  test(`follow an uncertain stage to the right Ledger without a decision at ${width}px`,
    async ({ page }) => {
      await page.setViewportSize({ width, height: 800 })
      await mockAllAPIs(page)
      await routeFleet(page)
      const detail = withRuntimes(planDetail(), 'halted', {
        1: { state: 'halted', queue_id: 29,
          state_reason: 'interrupted_unknown: connection lost after COMMIT' },
      })
      const writes = await routePlans(page, detail)
      await page.goto('/#/changes?tab=plans&plan=7&database=orders')
      const panel = page.getByTestId('plan-halted')
      await expect(panel).toContainText('connection lost after COMMIT')
      await expect(panel).toContainText('Queue #29')
      await expect(panel).toContainText('Do not retry')
      await expect(panel).toContainText(/database owner/)
      await expect(page.getByRole('button', { name: 'Resume plan' })).toHaveCount(0)
      const ledger = panel.getByRole('link', { name: /Ledger for orders/ })
      await ledger.focus()
      await expect(ledger).toBeFocused()
      expect(await panel.evaluate(node => node.scrollWidth - node.clientWidth)).toBeLessThanOrEqual(1)
      const scoped = page.waitForRequest(req => {
        const { pathname, searchParams } = new URL(req.url())
        return pathname === '/api/v1/outcomes' && searchParams.get('database') === 'orders'
      })
      await page.keyboard.press('Enter')
      expect((await scoped).method()).toBe('GET')
      await expect(page.getByTestId('ledger-page')).toBeVisible()
      await expect(page).toHaveURL(/#\/ledger\?database=orders$/)
      await expect(page.locator('header h1')).toHaveText('Outcome ledger')
      expect(writes).toEqual([])
    })
}
