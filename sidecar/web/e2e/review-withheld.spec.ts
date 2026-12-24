import { expect, test } from '@playwright/test'
import { mockAllAPIs } from './fixtures'

// An anonymized synthetic Senior DBA abstention. The candidate references the index.
// Its supporting claim also references coverage, which is absent from the parent.
const claim = {
  text: 'Local observations capture no replica scan statistics and overall statement ' +
    'coverage share is null, leaving off-node or unrecorded read usage uncertain.',
  evidence_ids: ['coverage/window/all', 'index/idx/public.orders_idx'],
  aliases: ['E2', 'E4'],
}
const item = {
  candidate_id: '1f1e86a49bea973adfc8f7b41476d6a07a872b7e81fc6f5c147fbc88e33ce88f',
  kind: 'unused', target: 'public.orders_idx', votes: 0,
  reason: 'kept by 0 of 1 runs. A reviewer requested more evidence.',
  evidence_ids: ['index/idx/public.orders_idx'], claims: [claim],
}
const record = {
  run_id: 61, state: 'concluded', remaining_tokens: 0, remaining_calls: 0,
  report: { analysis: { ranked: [], dropped: [item] } },
}

// Concurrent actions do not apply to a read-only record. The Go suite tests vote isolation.
for (const width of [375, 1280]) {
  test(`a withheld index carries its own citations at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 812 })
    await mockAllAPIs(page)
    const path = '/api/v1/databases/primary/review/runs/61'
    const reads: string[] = []
    const completed: number[] = []
    page.on('response', response => {
      if (new URL(response.url()).pathname === path) completed.push(response.status())
    })
    await page.route('**/api/v1/databases/*/review/**', route => {
      const req = route.request()
      reads.push(req.method() + ' ' + new URL(req.url()).pathname)
      return route.fulfill({ json: record })
    })
    await page.goto('/#/review?db=primary&run=61')
    const run = page.getByTestId('deep-review')
    await expect(run.getByText(item.reason)).toBeVisible()
    // StrictMode can abort the first development fetch at mount.
    expect(completed).toEqual([200])
    expect(new Set(reads)).toEqual(new Set(['GET ' + path]))
    const initial = reads.slice()
    const summary = run.locator('details', { hasText: claim.text }).locator('summary')
    await expect(summary).toBeVisible()
    await expect(run.getByText(claim.text)).toBeHidden()
    await summary.focus()
    await page.keyboard.press('Enter')
    await expect(run.getByText(claim.text)).toBeVisible()
    await expect(run.getByText(/coverage\/window\/all/)).toBeVisible()
    await expect(run.getByRole('button')).toHaveCount(0)
    await expect(run.getByRole('link', { name: /plan|approve/i })).toHaveCount(0)
    const overflow = await page.evaluate(() =>
      document.documentElement.scrollWidth - document.documentElement.clientWidth)
    expect(overflow).toBeLessThanOrEqual(0)
    await summary.click()
    await expect(run.getByText(claim.text)).toBeHidden()
    expect(reads).toEqual(initial)
    expect(completed).toEqual([200])
  })
}
