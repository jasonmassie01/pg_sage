import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs, mockAuthMe } from './fixtures'

async function openPage(page: Page, width: number, role: string, path: string) {
  await page.setViewportSize({ width, height: width > 700 ? 768 : 844 })
  await mockAllAPIs(page)
  await page.route('**/api/v1/auth/me', route =>
    route.fulfill({ json: { ...mockAuthMe, role } }))
  const writes: string[] = []
  page.on('request', req => {
    if (req.method() !== 'GET' && /approvals|actions|plans|promotions/.test(req.url())) {
      writes.push(req.method())
    }
  })
  await page.goto('/#/' + path)
  await expect(page.getByRole('heading', { level: 1 })).toBeVisible()
  return writes
}

async function reveal(page: Page, width: number, title: string) {
  if (width < 768) {
    await page.getByRole('button', { name: 'Help for ' + title }).click()
    return page.getByRole('dialog', { name: 'Help for ' + title })
  }
  const trigger = page.getByRole('button', { name: 'About this page' })
  if (await trigger.getAttribute('aria-expanded') !== 'true') await trigger.click()
  return page.getByTestId('tab-introduction')
}

for (const width of [390, 1366]) {
  for (const [role, path, title] of [
    ['viewer', 'autonomy', 'Autonomy'], ['operator', 'changes', 'Changes'],
  ]) {
    test(`understand the handoff as ${role} at ${width}`, async ({ page }) => {
      const writes = await openPage(page, width, role, path)
      const guide = await reveal(page, width, title)
      await expect(guide).toBeVisible()
      await page.evaluate(() => document.fonts.ready)
      await guide.screenshot({ path: `help-${role}-${width}.png` })
      const copy = (await guide.innerText()).replace(/\s+/g, ' ')
      if (role === 'viewer') {
        expect.soft(copy).toMatch(/admin(istrator)?.{0,45}promotion/i)
        expect.soft(copy).toMatch(/database.+action type/i)
        expect.soft(copy).toMatch(/share|send|pass|forward/i)
        expect.soft(copy).not.toMatch(/approve waiting|before changing/i)
      } else {
        expect.soft(copy).toMatch(/database.*SQL.*rollback/i)
        expect.soft(copy).toMatch(/approval.{0,50}(ran|execution)/i)
        expect.soft(copy).toMatch(/outcome ledger/i)
      }
      await expect(guide.getByTestId('page-next')).toHaveCount(1)
      if (width < 768) await page.keyboard.press('Escape')
      expect(new URL(page.url()).hash).toContain('#/' + path)
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
        .toBe(true)
      expect(writes).toEqual([])
    })
  }
}

test('shortcuts opens and closes in a short viewport without losing focus', async ({ page }) => {
  await openPage(page, 390, 'operator', 'changes')
  await page.setViewportSize({ width: 360, height: 460 })
  const opener = page.getByTestId('sidebar-open')
  await opener.focus()
  await page.keyboard.press('?')
  const sheet = page.getByTestId('shortcuts-sheet')
  const link = sheet.getByTestId('shortcuts-glossary')
  const close = sheet.getByRole('button', { name: 'Close' })
  await expect(close).toBeFocused()
  await page.keyboard.press('Shift+Tab')
  await expect(link).toBeFocused()
  await expect(link).toBeInViewport()
  await page.keyboard.press('Tab')
  await expect(close).toBeFocused()
  await expect(close).toBeInViewport()
  await page.keyboard.press('Escape')
  await expect(opener).toBeFocused()
  await expect(sheet).toHaveCount(0)
})
