import { expect, test } from '@playwright/test'
import { mockAllAPIs } from './fixtures'

test('show the shared throttle and preserve the runtime scope while registration is unknown',
  async ({ page }) => {
    await mockAllAPIs(page)
    const writes: string[] = []
    let restricted = true
    let managedReads = 0
    await page.route('**/api/v1/config/global', route => restricted
      ? route.fulfill({ status: 429, headers: { 'Retry-After': '1' },
        json: { error: 'rate limit exceeded' } })
      : route.fulfill({ json: { read_only: false } }))
    await page.route('**/api/v1/databases**', route => {
      const req = route.request()
      if (req.method() !== 'GET') {
        writes.push(req.method())
        return route.fulfill({ status: 405 })
      }
      if (new URL(req.url()).pathname.endsWith('/managed')) {
        managedReads++
        return route.fulfill({ json: { databases: [
          { id: 3, name: 'care', enabled: true, host: 'fleet.invalid', database_name: 'app' },
        ] } })
      }
      return route.fulfill({ json: {
        mode: 'fleet', total: 1, total_capped: false, next_cursor: '',
        summary: { total_databases: 1, healthy: 1 },
        databases: [{ id: 3, database_id: 3, name: 'care', tags: [],
          emergency_stopped: true, status: { connected: true, health_score: 78 } }],
      } })
    })
    await page.goto('/#/manage-databases')
    const error = page.getByTestId('fleet-load-error')
    await expect(error).toContainText('fleet configuration')
    await expect(error).toContainText('429')
    await expect(error).toContainText('Wait at least 1 second')
    await expect(page.getByTestId('db-edit-button')).toHaveCount(0)
    await expect(page.getByTestId('runtime-inspect')).toHaveAttribute('href',
      '#/database?database=care')
    await expect(page.getByTestId('runtime-stop')).toContainText('stopped by')
    expect(managedReads).toBe(0)
    restricted = false
    await error.getByRole('button', { name: 'Retry inventory' }).click()
    await expect(error).toHaveCount(0)
    await expect(page.getByTestId('db-edit-button')).toHaveCount(1)
    await expect(page.getByTestId('db-row')).toContainText('care')
    expect(managedReads).toBe(1)
    expect(writes).toEqual([])
  })
