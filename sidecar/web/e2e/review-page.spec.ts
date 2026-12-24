// review-page.spec.ts (review-01b): the Review page over a mocked API. The
// grade payload copies the Go golden (e2e/mocks/review.ts). No concurrency
// tests: one person reads one page; the API test races two tabs.

import { expect, test, type Page } from '@playwright/test'
import { mockAllAPIs } from './fixtures'
import { fivePlan, routePlans } from './mocks/plans'
import { reviewGrade, reviewWithModelPass } from './mocks/review'
import { reviewScorecard } from './mocks/scorecard'

const gradePath = '**/api/v1/databases/primary/review/grade'
const viewedPath = '**/api/v1/databases/*/review/runs/*/viewed'

async function routeGrade(page: Page, status: number, body: unknown) {
  await page.route(gradePath, route => route.fulfill({ status, json: body }))
}

async function routeViewed(page: Page, status = 200) {
  const posts: string[] = []
  await page.route(viewedPath, route => {
    // The real server refuses a POST without a JSON Content-Type (415).
    const type = route.request().headers()['content-type'] || 'none'
    const req = route.request()
    posts.push(`${req.method()} ${new URL(req.url()).pathname} ${type}`)
    return route.fulfill({ status, json: status === 200
      ? { run_id: 12, viewed_at: '2026-11-16T10:00:00Z', first: true }
      : { error: 'the read receipt could not be recorded' } })
  })
  return posts
}

test.beforeEach(async ({ page }) => {
  await mockAllAPIs(page)
  await page.route('**/api/v1/databases/primary/review/scorecard**',
    route => route.fulfill({ json: reviewScorecard() }))
})

test('shows the grade, the eight dimensions, the delta and the report', async ({ page }) => {
  await routeGrade(page, 200, reviewGrade())
  const posts = await routeViewed(page)
  await page.goto('/#/review?db=primary')
  await expect(page.getByTestId('grade-card').getByTestId('letter-badge')).toHaveText('B')
  await expect(page.getByTestId('grade-card')).toContainText('Rubric pg_sage-rubric/1')
  await expect(page.getByTestId('dimension-row')).toHaveCount(8)
  await expect(page.getByTestId('delta-check')).toHaveCount(2)
  await expect(page.getByTestId('model-pass')).toContainText('Model pass: skipped')
  await expect(page.getByTestId('report-finding').first()).toBeVisible()
  await expect.poll(() => posts).toEqual(
    ['POST /api/v1/databases/primary/review/runs/12/viewed application/json'])
})

test('links the plan of a review with a model pass', async ({ page }) => {
  const key = '9007199254740993'
  const detail = fivePlan()
  detail.database = 'primary'
  Object.assign(detail.plan, { id: Number(key), id_text: key })
  const decisions = await routePlans(page, detail)
  await routeGrade(page, 200, reviewWithModelPass('primary', key))
  await routeViewed(page)
  await page.goto('/#/review?db=primary')
  await expect(page.getByTestId('model-pass')).toContainText('Model pass: done by')
  await expect(page.getByTestId('report-hypothesis')).toContainText('Advice')
  const link = page.getByRole('link', { name: 'Review the plan' })
  await expect(link).toHaveAttribute('href',
    '#/changes?tab=plans&plan=' + key + '&database=primary')
  await expect(page.locator('[data-testid="review-report"] img')).toHaveCount(0)
  const seen = page.waitForRequest(req => req.method() === 'GET' &&
    req.url().endsWith('/api/v1/plans/' + key + '?database=primary'))
  await Promise.all([seen, link.click()])
  await expect(page.getByTestId('plan-header')).toContainText('primary · Plan #' + key)
  expect(decisions).toEqual([])
})

test('a grade for another database has no report, gate or read receipt', async ({ page }) => {
  await routeGrade(page, 200, reviewWithModelPass('orders'))
  const posts = await routeViewed(page)
  await page.goto('/#/review?db=primary')
  await expect(page.getByRole('alert')).toContainText('different database')
  for (const id of ['grade-card', 'review-delta', 'review-report', 'review-scorecard']) {
    await expect(page.getByTestId(id)).toHaveCount(0)
  }
  await expect(page.getByRole('link', { name: 'Review the plan' })).toHaveCount(0)
  await expect(page.getByRole('link', { name: 'Approve in the Inbox' })).toHaveCount(0)
  expect(posts).toEqual([])
})

test('the previous grade cannot compare a different database', async ({ page }) => {
  const body = reviewGrade()
  body.previous.database = 'replica'
  await routeGrade(page, 200, body)
  await routeViewed(page)
  await page.goto('/#/review?db=primary')
  await expect(page.getByTestId('grade-card')).toBeVisible()
  await expect(page.getByTestId('review-delta')).toHaveCount(0)
  await expect(page.getByRole('alert')).toContainText('previous grade')
})

test('a report for another run cannot supply a plan or model advice', async ({ page }) => {
  const body = reviewWithModelPass()
  body.report.run_id = body.previous.id
  await routeGrade(page, 200, body)
  await routeViewed(page)
  await page.goto('/#/review?db=primary')
  await expect(page.getByTestId('grade-card')).toBeVisible()
  await expect(page.getByTestId('review-report')).toHaveCount(0)
  await expect(page.getByRole('link', { name: 'Review the plan' })).toHaveCount(0)
  await expect(page.getByRole('alert')).toContainText('report')
})

for (const id of ['p-77', Number('9007199254740993')]) {
  test('never opens a malformed or rounded report plan ' + id, async ({ page }) => {
    await routeGrade(page, 200, reviewWithModelPass('primary', id))
    await routeViewed(page)
    await page.goto('/#/review?db=primary')
    await expect(page.getByTestId('model-pass')).toContainText('Model pass: done by')
    await expect(page.getByRole('link', { name: 'Review the plan' })).toHaveCount(0)
    await expect(page.getByRole('alert')).toContainText('identifier is invalid')
  })
}

test('a 500 shows the error with Retry and no grade', async ({ page }) => {
  await routeGrade(page, 500, { error: 'the review grade of primary could not be read' })
  await page.goto('/#/review?db=primary')
  await expect(page.getByRole('alert'))
    .toContainText('the review grade of primary could not be read')
  await expect(page.getByRole('button', { name: 'Retry' })).toBeVisible()
  await expect(page.getByTestId('grade-card')).toHaveCount(0)
})

test('a failed read receipt never blocks the page', async ({ page }) => {
  await routeGrade(page, 200, reviewGrade())
  const posts = await routeViewed(page, 500)
  await page.goto('/#/review?db=primary')
  await expect(page.getByTestId('grade-card')).toBeVisible()
  await expect.poll(() => posts.length, { timeout: 5000 }).toBe(2)
  await expect(page.getByTestId('dimension-row')).toHaveCount(8)
})

test('the eight dimensions fit 375 px with no horizontal scroll', async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 812 })
  await routeGrade(page, 200, reviewGrade())
  await routeViewed(page)
  await page.goto('/#/review?db=primary')
  await expect(page.getByTestId('dimension-row')).toHaveCount(8)
  const overflow = await page.evaluate(() =>
    document.documentElement.scrollWidth - document.documentElement.clientWidth)
  expect(overflow).toBeLessThanOrEqual(0)
})

test('a bigint receipt and report agree with the displayed run', async ({ page }) => {
  const key = '9007199254740993'
  const body = reviewGrade()
  body.latest.id = Number(key)
  Object.assign(body.report, { run_id: Number(key), run_id_text: key })
  await routeGrade(page, 200, { ...body, latest_id_text: key })
  const paths: string[] = []
  await page.route(viewedPath, route => {
    const request = route.request()
    paths.push(request.method() + ' ' + new URL(request.url()).pathname)
    return route.fulfill({ json: { run_id: Number(key), run_id_text: key,
      viewed_at: '2026-11-16T10:00:00Z', first: true } })
  })
  await page.goto('/#/review?db=primary')
  await expect(page.getByTestId('grade-card')).toContainText('#' + key)
  await expect(page.getByTestId('review-report')).toHaveAttribute('data-run', key)
  await expect.poll(() => paths).toEqual(['POST /api/v1/databases/primary/review/runs/' +
    key + '/viewed'])
})

test('a rounded grade has no report, decision or receipt', async ({ page }) => {
  const body = reviewGrade()
  body.latest.id = 2 ** 53
  await routeGrade(page, 200, body)
  const paths = await routeViewed(page)
  await page.goto('/#/review?db=primary')
  await expect(page.getByRole('alert')).toContainText('Refresh the grade')
  await expect(page.getByTestId('grade-card')).toHaveCount(0)
  await expect(page.getByTestId('review-report')).toHaveCount(0)
  await expect(page.getByTestId('review-scorecard')).toHaveCount(0)
  expect(paths).toEqual([])
})

function watchReviewWrites(page: Page) {
  const writes: string[] = []
  page.on('request', request => {
    const path = new URL(request.url()).pathname
    if (request.method() !== 'GET' && /\/(review|plans|approvals)\//.test(path)) {
      writes.push(request.method() + ' ' + path)
    }
  })
  return writes
}

test('a pinned investigation is read-only until Latest review opens', async ({ page }) => {
  const key = '9223372036854775807'
  const record = '/api/v1/databases/primary/review/runs/' + key
  const writes = watchReviewWrites(page)
  const reads: string[] = []
  await page.route('**' + record, route => {
    const req = route.request()
    reads.push(req.method() + ' ' + new URL(req.url()).pathname)
    return route.fulfill({ json: { run_id: Number(key), run_id_text: key,
      state: 'waiting_operator', objective: 'observe_debt' } })
  })
  await routeGrade(page, 200, reviewGrade())
  await routeViewed(page)
  await page.goto('/#/review?database=primary&run=' + key)
  await expect(page.getByRole('heading', { name: new RegExp(key) })).toBeVisible()
  await expect(page.getByRole('button', { name: /cancel|resume|approve/i })).toHaveCount(0)
  await expect(page.getByTestId('grade-card')).toHaveCount(0)
  expect(reads).toEqual(['GET ' + record])
  expect(writes).toEqual([])
  await page.getByRole('link', { name: 'Latest review' }).click()
  await expect(page.getByTestId('grade-card')).toContainText('#12')
  await expect.poll(() => writes).toEqual(['POST /api/v1/databases/primary/review/runs/12/viewed'])
})

test('a late grade cannot mark a different database viewed after switching', async ({ page }) => {
  const writes = watchReviewWrites(page)
  const pending = Promise.withResolvers<void>()
  const complete = Promise.withResolvers<void>()
  const first = page.waitForRequest(req => req.url().endsWith('/primary/review/grade'))
  await page.route(gradePath, async route => {
    await pending.promise
    await route.fulfill({ json: reviewGrade() })
    complete.resolve()
  })
  const grade = reviewGrade('replica')
  grade.latest.id = grade.report.run_id = 33
  await page.route('**/api/v1/databases/replica/review/grade',
    route => route.fulfill({ json: grade }))
  await page.route('**/api/v1/databases/replica/review/scorecard**',
    route => route.fulfill({ json: reviewScorecard('granted', 'replica') }))
  await page.route(viewedPath, route => route.fulfill({ json: {
    run_id: 33, viewed_at: '2026-11-16T10:00:00Z', first: true,
  } }))
  await page.goto('/#/review?db=primary')
  await first
  await page.evaluate(() => { window.location.hash = '#/review?database=replica' })
  await expect(page.getByTestId('grade-card')).toContainText('#33')
  await expect(page).toHaveURL(/#\/advanced\/checkup\?database=replica&section=report$/)
  await expect(page.getByTestId('review-report')).toBeVisible()
  pending.resolve()
  await complete.promise
  await expect(page.getByTestId('gate-verdict')).toContainText('Granted by an admin')
  await expect(page.getByTestId('grade-card')).toContainText('#33')
  await expect(page.getByTestId('review-report')).toHaveAttribute('data-run', '33')
  await expect.poll(() => writes).toEqual(['POST /api/v1/databases/replica/review/runs/33/viewed'])
})
