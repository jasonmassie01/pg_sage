import { expect, test, type Locator, type Page } from '@playwright/test'
import { mockAllAPIs } from './fixtures'

// A bounded fleet with adjacent names that differ only at their right edge.
// Inventory reorder and in-flight search are also covered by the two component tests.
const target = 'orders-fulfillment-agent-worker-europe-west-2-037'
const names = Array.from({ length: 45 }, (_, i) => target.slice(0, -3) + String(i).padStart(3, '0'))
const fleet = names.map(name => ({ name, trust_level: 'advisory', status: {
  connected: true, health_score: 98, findings_critical: 0, findings_warning: 0,
} }))

async function setup(page: Page, width: number) {
  await page.setViewportSize({ width, height: width > 700 ? 768 : 844 })
  await mockAllAPIs(page)
  await page.route(url => url.pathname === '/api/v1/databases', route => {
    const query = new URL(route.request().url()).searchParams.get('q') || ''
    const databases = fleet.filter(db => db.name.includes(query))
    return route.fulfill({ json: { databases, total: databases.length, next_cursor: '',
      summary: { total_databases: fleet.length, healthy: fleet.length, degraded: 0,
        emergency_stopped: false } } })
  })
  await page.goto('/#/changes')
  const picker = page.getByTestId('database-picker')
  await expect(picker).toHaveValue('All databases')
  await page.evaluate(() => document.fonts.ready)
  return picker
}

async function fullyReadable(row: Locator) {
  return row.evaluate(el => {
    const frame = el.parentElement!.getBoundingClientRect()
    const rect = el.getBoundingClientRect()
    return rect.top >= frame.top && rect.top >= 0 && rect.bottom <= frame.bottom &&
      rect.bottom <= window.innerHeight && rect.left >= 0 && rect.right <= window.innerWidth &&
      el.scrollWidth <= el.clientWidth
  })
}

for (const width of [390, 1366]) {
  test('keyboard sees the whole scope before Enter at ' + width, async ({ page }) => {
    const picker = await setup(page, width)
    await picker.focus()
    const hintFits = await picker.evaluate(el => {
      const style = getComputedStyle(el)
      const context = document.createElement('canvas').getContext('2d')!
      context.font = style.font
      const width = context.measureText(el.getAttribute('placeholder') || '').width
      const padding = parseFloat(style.paddingLeft) + parseFloat(style.paddingRight)
      return width + padding <= el.clientWidth
    })
    expect(hintFits).toBe(true)
    const row = page.getByRole('option', { name: target, exact: true })
    await expect(row).toHaveCount(1)
    for (let i = 0; i < 39; i++) await picker.press('ArrowDown')
    await page.screenshot({ path: `scope-${width}.png` })
    await expect(row).toHaveAttribute('aria-selected', 'true')
    expect.soft(await fullyReadable(row)).toBe(true)
    expect(await picker.getAttribute('aria-activedescendant')).toBe(await row.getAttribute('id'))
    await picker.press('Enter')
    await expect(picker).toHaveValue(target)
    await expect(page.getByRole('listbox')).toHaveCount(0)
    expect(await page.evaluate(() => document.documentElement.scrollWidth))
      .toBeLessThanOrEqual(width)
  })

  test('palette announces and exposes the exact choice at ' + width, async ({ page }) => {
    const picker = await setup(page, width)
    await page.keyboard.press('Control+k')
    const query = page.getByTestId('command-palette-input')
    await expect(query).toBeFocused()
    await query.fill('orders-fulfillment')
    const row = page.getByTestId('command-db-' + target)
    await expect(row).toHaveCount(1)
    for (let i = 0; i < 37; i++) await query.press('ArrowDown')
    await page.screenshot({ path: `palette-${width}.png` })
    expect.soft(await fullyReadable(row)).toBe(true)
    expect.soft(await row.getAttribute('aria-current')).toBe('true')
    // A held arrow must never leave the previous row's background highlighted.
    const marker = await row.evaluate(el => {
      const style = getComputedStyle(el)
      return { instant: style.transitionDuration === '0s',
        matchesText: style.borderInlineStartColor === style.color }
    })
    expect(marker).toEqual({ instant: true, matchesText: true })
    await expect.soft(page.getByTestId('command-palette').getByRole('status'))
      .toContainText(target)
    await query.press('Enter')
    await expect(picker).toHaveValue(target)
    await expect(page.getByTestId('command-palette')).toHaveCount(0)
    await page.keyboard.press('Control+k')
    await query.fill('not-a-database')
    await query.press('Escape')
    await expect(picker).toHaveValue(target)
  })
}

test('a tag is distinct from the current all-databases command', async ({ page }) => {
  const picker = await setup(page, 1366)
  await picker.focus()
  await picker.fill('tag:tier=prod')
  await page.getByRole('option', { name: 'All databases tagged tier=prod' }).click()
  await expect(picker).toHaveValue('tag:tier=prod')
  await page.keyboard.press('Control+k')
  const all = page.getByTestId('command-db-all')
  await expect(all).toContainText('Select all databases')
  await expect(all).not.toContainText('current')
  await all.click()
  await expect(picker).toHaveValue('All databases')
  await expect(page).not.toHaveURL(/[?&]tag=/)
})
