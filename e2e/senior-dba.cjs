// End-user checks for senior-dba.py's private two-session fixture. Never target a running site.
'use strict'
const { chromium, expect } = require('@playwright/test')
const { randomBytes } = require('node:crypto')
const fs = require('node:fs')
const path = require('node:path')
const assert = require('node:assert/strict')

const fixture = JSON.parse(fs.readFileSync(0, 'utf8'))
assert.equal(fixture.email, 'reviewer@example.invalid')
assert.match(fixture.password, /^[0-9a-f]{40}$/)
assert.ok(Number.isInteger(fixture.port) && fixture.port > 1024 && fixture.port < 65536)
const origin = 'http://127.0.0.1:' + fixture.port
const latest = '#/review?db=orders'
const currentPath = url => url.replace('#/review?', '#/advanced/checkup?')
const review = '/api/v1/databases/orders/review/'
const target = '#/changes?tab=plans&plan=1&database=orders'
const planLink = '#/changes?tab=plans&plan=1&database=orders'
const reason = 'Wait for the batch job before adding another index'
const writes = []
const problems = []
let sequence = 0
let requests = 0
assert.ok(['journey', 'first', 'approval', 'stale', 'role'].includes(fixture.case))

async function check(name, fn) {
  const id = String(++sequence).padStart(2, '0')
  try {
    await fn()
    console.log('CHECK-' + id, '[PASS]', name)
  } catch (err) {
    // Never print a Playwright exception, which can include entered credentials.
    const at = err.stack?.match(/senior-dba\.cjs:(\d+)/)?.[1] || '?'
    console.log('CHECK-' + id, '[FAIL]', name, err.name, 'line', at)
    process.exitCode = 1
  }
}

async function tab(browser, width = 1440) {
  const page = await browser.newPage({
    viewport: { width, height: width < 600 ? 844 : 950 }, serviceWorkers: 'block',
  })
  page.setDefaultTimeout(12000)
  page.on('pageerror', err => problems.push(err.name))
  page.on('response', response => {
    if (response.status() === 429) problems.push('rate limited')
  })
  await page.route('**/*', route => {
    const request = route.request()
    const u = new URL(request.url())
    if (u.origin !== origin) {
      problems.push('unexpected origin')
      return route.abort()
    }
    if (u.pathname.startsWith('/api/')) requests++
    if (['GET', 'HEAD'].includes(request.method())) return route.continue()
    const allowed = ['/api/v1/auth/login', '/api/v1/auth/logout', '/api/v1/users',
      '/api/v1/plans/1/reject']
    const changing = fixture.case === 'role' && request.method() === 'PUT'
    if (changing && /^\/api\/v1\/users\/[1-9]\d*\/role$/.test(u.pathname) &&
        request.postDataJSON().role === 'viewer') {
      writes.push(u.pathname)
      return route.continue()
    }
    if (['approval', 'stale', 'role'].includes(fixture.case) && u.href === approvalURL) {
      allowed.push('/api/v1/plans/1/approve')
    }
    const read = /^\/api\/v1\/databases\/orders\/review\/runs\/[1-9]\d*\/viewed$/
    if (request.method() !== 'POST' || (!allowed.includes(u.pathname) && !read.test(u.pathname))) {
      problems.push('unexpected write')
      return route.abort()
    }
    writes.push(u.pathname)
    return route.continue()
  })
  return page
}

async function signIn(page, href, account = fixture) {
  await page.goto(origin + '/' + href)
  await page.getByLabel('Email', { exact: true }).fill(account.email)
  await page.keyboard.press('Tab')
  await expect(page.getByTestId('login-password')).toBeFocused()
  await page.keyboard.type(account.password)
  await page.keyboard.press('Enter')
  await page.getByTestId('app-loaded').waitFor()
}

async function capture(page, label) {
  if (!fixture.dir) return
  await page.screenshot({ path: path.join(fixture.dir, label + '.png'), animations: 'disabled' })
}

function byLink(page, name) {
  return page.getByRole('link', { name, exact: true })
}

async function layout(page, selector, label) {
  const container = page.getByTestId(selector)
  await container.waitFor()
  await capture(page, label)
  const delta = await container.evaluate(root => {
    const clipped = el => Math.max(0, el.scrollWidth - el.clientWidth)
    return Math.max(clipped(document.documentElement), clipped(root),
      root.getBoundingClientRect().right - innerWidth)
  })
  console.log('layout', label, 'overflow px', delta)
  assert.ok(delta <= 1)
}

async function triage(admin) {
  await signIn(admin, '#/')
  await check('Inbox to Fleet to the orders grade using keyboard navigation', async () => {
    await admin.getByTestId('nav-inbox').waitFor()
    await capture(admin, 'inbox')
    const advanced = admin.getByTestId('sidebar-desktop').getByRole('button', { name: 'Advanced' })
    if (await advanced.getAttribute('aria-expanded') === 'false') await advanced.click()
    await admin.getByTestId('nav-databases').click()
    const inspect = byLink(admin, 'Inspect database')
    await inspect.waitFor()
    await capture(admin, 'fleet')
    const databasePath = '#/database?database=orders'
    await expect(inspect).toHaveAttribute('href', databasePath)
    await inspect.press('Enter')
    await expect(admin).toHaveURL(origin + '/' + databasePath)
    const chip = admin.getByTestId('grade-chip')
    const grade = chip.getByText(/^Grade: ([ABCDF]|Unknown)$/)
    await expect(grade).toBeVisible()
    const value = (await grade.innerText()).slice('Grade: '.length)
    await expect(byLink(admin, 'Grade ' + value + ', open review for orders'))
      .toHaveAttribute('data-testid', 'grade-chip')
    await expect(chip).toHaveText(/^Grade: (?:[ABCDF]|Unknown)\s*Open\s+Review$/u,
      { useInnerText: true })
    await expect(chip).toHaveAttribute('href', latest)
    await chip.press('Enter')
    await admin.getByTestId('grade-card').waitFor()
    await expect(admin).toHaveURL(origin + '/' + currentPath(latest))
  })
  await admin.goto(origin + '/' + latest)
  await admin.getByTestId('deep-review').waitFor()
  await check('Read the latest review and identify the pending decision', async () => {
    const grade = admin.getByTestId('grade-card')
    await expect(grade).toContainText('PostgreSQL 18')
    await expect(admin.getByTestId('deep-review')).toContainText('Awaiting approval · Not started')
    await layout(admin, 'deep-review', 'review')
  })
  const link = byLink(admin, 'Investigation link')
  const href = await link.getAttribute('href')
  assert.match(href, /^#\/review\?db=orders&run=[1-9]\d*$/)
  return href
}

async function investigate(admin, href) {
  const id = href.split('run=')[1]
  await check('Investigation stays pinned across refresh and browser Back', async () => {
    await byLink(admin, 'Investigation link').press('Enter')
    await expect(admin).toHaveURL(origin + '/' + currentPath(href))
    await admin.reload()
    await expect(admin.getByTestId('deep-review')).toContainText('Deep Review #' + id)
    await expect(admin.getByTestId('grade-card')).toHaveCount(0)
    await expect(byLink(admin, 'Latest review')).toHaveAttribute('href', latest)
    await capture(admin, 'record')
    await expect(byLink(admin, 'View plan #1')).toHaveAttribute('href', planLink)
    await byLink(admin, 'View plan #1').press('Enter')
    await expect(admin).toHaveURL(origin + '/' + target)
    await admin.getByTestId('plan-stage-1').waitFor()
    await admin.goBack()
    await expect(admin).toHaveURL(origin + '/' + currentPath(href))
    await expect(admin.getByTestId('deep-review')).toContainText('PostgreSQL 18')
  })
  await check('Plan retains exact 64-bit query ID, recovery and original run', async () => {
    await admin.goto(origin + '/' + target)
    const stage = admin.getByTestId('plan-stage-1')
    for (const key of ['plan-header', 'plan-stage-1']) {
      await expect(admin.getByTestId(key)).toContainText('query -9223372036854775807')
    }
    await expect(stage).toContainText('A regression halts the plan.')
    await expect(stage).toContainText('Verify for up to 60 minutes.')
    await expect(byLink(admin, 'Source investigation #' + id)).toHaveAttribute('href', href)
    await layout(admin, 'plan-view', 'plan')
  })
}

async function ambiguous(admin, href) {
  const bad = [
    ['repeated run', href + '&run=2'],
    ['duplicate database', href + '&db=another'],
    ['conflicting aliases', href.replace('db=orders', 'db=another&database=orders')],
    ['repeated database alias', href.replace('db=orders', 'database=orders&database=another')],
    ['zero run', latest + '&run=0'],
    ['missing database', '#/review?run=' + href.split('run=')[1]],
  ]
  for (const [label, url] of bad) {
    await check('Invalid handoff fails closed: ' + label, async () => {
      await admin.goto(origin + '/' + latest)
      await admin.getByTestId('grade-card').waitFor()
      const requests = []
      const log = req => {
        if (req.url().includes(review + 'runs/')) requests.push(req.method())
      }
      admin.on('request', log)
      try {
        await admin.goto(origin + '/' + url)
        await expect(admin.getByText(/invalid investigation link/i)).toBeVisible({ timeout: 2500 })
        await expect(admin.getByTestId('deep-review')).toHaveCount(0)
        await expect(admin.getByTestId('grade-card')).toHaveCount(0)
        assert.equal(requests.filter(x => x === 'GET').length, 0)
      } finally {
        admin.off('request', log)
      }
    })
  }
}

async function invite(admin, role = 'viewer') {
  const nonce = randomBytes(6).toString('hex')
  const viewer = { email: 'shift-' + nonce + '@example.invalid',
    password: randomBytes(24).toString('hex') }
  await admin.goto(origin + '/#/users')
  await admin.getByTestId('add-user-email').fill(viewer.email)
  await admin.getByTestId('add-user-password').fill(viewer.password)
  await admin.getByTestId('add-user-role').selectOption(role)
  await admin.getByTestId('add-user-submit').click()
  await admin.getByText(viewer.email, { exact: true }).first().waitFor()
  return viewer
}

const decisions = page => page.getByRole('button', { name: /^(Approve|Reject|Cancel plan|Resume)/ })
const receipts = () => writes.filter(x => x.endsWith('/viewed')).length

async function handoff(admin, viewer, href) {
  const before = receipts()
  const account = await invite(admin)
  await signIn(viewer, href, account)
  await check('Viewer opens the exact historical record without marking the latest as read',
    async () => {
      await expect(viewer.getByTestId('deep-review')).toContainText('PostgreSQL 18')
      await expect(viewer).toHaveURL(origin + '/' + currentPath(href))
      await expect(viewer.getByTestId('grade-card')).toHaveCount(0)
      assert.equal(receipts(), before)
    })
  await check('Mobile record fits at 390px', () => layout(viewer, 'deep-review', 'mobile-record'))
  await check('Viewer can inspect the plan but cannot decide', async () => {
    await byLink(viewer, 'View plan #1').click()
    await expect(viewer.getByTestId('plan-approval')).toContainText('you can review it')
    await expect(decisions(viewer)).toHaveCount(0)
    await expect(viewer.getByLabel('Decision reason')).toHaveCount(0)
  })
  await check('Mobile plan fits at 390px', () => layout(viewer, 'plan-view', 'mobile-plan'))
  await check('Pending plan offers no rejection with an empty or whitespace reason', async () => {
    await admin.goto(origin + '/' + target)
    const reject = admin.getByRole('button', { name: 'Reject plan' })
    await expect(reject).toBeDisabled()
    await admin.getByLabel('Decision reason').fill('   ')
    await expect(reject).toBeDisabled()
    await expect(admin.getByRole('button', { name: 'Approve the stage' })).toBeEnabled()
    assert.equal(writes.filter(x => x.includes('/plans/')).length, 0)
  })
}

async function reject(admin, viewer, href) {
  await check('A rejection is submitted once and stays closed after refresh', async () => {
    await admin.goto(origin + '/' + target)
    await admin.getByLabel('Decision reason').fill(reason)
    const result = admin.waitForResponse(r => r.url().includes('/plans/1/reject'))
    await admin.getByRole('button', { name: 'Reject plan' }).click()
    const response = await result
    assert.equal(response.ok(), true)
    assert.equal(new URL(response.url()).searchParams.get('database'), 'orders')
    await expect(admin.getByTestId('plan-header')).toContainText('Rejected')
    await admin.reload()
    await expect(admin.getByTestId('plan-header')).toContainText('Rejected')
    await expect(decisions(admin)).toHaveCount(0)
    assert.equal(writes.filter(x => x.endsWith('/reject')).length, 1)
  })
  await check('Already-open viewer sees the rejection on the next poll', async () => {
    await expect(viewer.getByTestId('plan-header')).toContainText('Rejected', { timeout: 15000 })
    await expect(decisions(viewer)).toHaveCount(0)
    await capture(viewer, 'mobile-closed')
  })
  await check('The second shift can recover the operator reason from the original evidence',
    async () => {
      await viewer.goto(origin + '/' + href)
      await expect(viewer.getByTestId('deep-review')).toContainText(reason)
      await expect(viewer.getByTestId('deep-review')).not.toContainText('Awaiting approval')
      await expect(viewer.getByTestId('deep-review')).not.toContainText('Rejected · Not started')
      await viewer.getByText(reason, { exact: true }).scrollIntoViewIfNeeded()
      await capture(viewer, 'mobile-handoff')
    })
}

async function firstVisit(admin, href) {
  await check('Open evidence and pending plan at the default API limit', async () => {
    await byLink(admin, 'Investigation link').press('Enter')
    await expect(admin).toHaveURL(origin + '/' + currentPath(href))
    await expect(byLink(admin, 'View plan #1')).toHaveAttribute('href', planLink)
    await byLink(admin, 'View plan #1').press('Enter')
    await expect(admin).toHaveURL(origin + '/' + target)
    await expect(admin.getByTestId('plan-header')).toContainText('Awaiting approval')
    await expect(admin.getByTestId('plan-stage-1')).toContainText('query -9223372036854775807')
    await expect.poll(receipts).toBe(1)
    assert.equal(writes.filter(x => x.includes('/plans/')).length, 0)
    await capture(admin, 'first-plan')
  })
}

async function journey(admin, browser, href) {
  await investigate(admin, href)
  await ambiguous(admin, href)
  await check('Returning to the latest grade creates one read receipt per reviewer', async () => {
    await admin.goto(origin + '/' + latest)
    await admin.reload()
    await admin.getByTestId('grade-card').waitFor()
    await expect.poll(receipts).toBe(1)
  })
  const viewer = await tab(browser, 390)
  await handoff(admin, viewer, href)
  await reject(admin, viewer, href)
}

const approvalURL = origin + '/api/v1/plans/1/approve?database=orders'
const approveButton = page => page.getByRole('button', { name: 'Approve the stage' })

async function openPending(page) {
  await page.goto(origin + '/' + target)
  await expect(page.getByTestId('plan-header')).toContainText('Awaiting approval')
  await expect(approveButton(page)).toBeEnabled()
  await expect(page.getByText(/Database changes are disabled in Observation mode/).first())
    .toBeVisible()
}

async function decision(page, state) {
  await expect(page.getByTestId('plan-header')).toContainText(state, { timeout: 15000 })
  await expect(approveButton(page)).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Reject plan' })).toHaveCount(0)
  assert.equal(writes.filter(x => x.endsWith('/approve')).length, 1)
  assert.equal(receipts(), 1)
}

async function approve(admin) {
  await openPending(admin)
  // The application does not consume a successful POST body. Read it before
  // forwarding the same server response, without issuing a second approval.
  let accepted
  await admin.route(approvalURL, async route => {
    assert.equal(route.request().method(), 'POST')
    const response = await route.fetch({ maxRedirects: 0, timeout: 10000 })
    if (response.ok()) accepted = await response.json()
    writes.push(new URL(approvalURL).pathname)
    requests++
    await route.fulfill({ response })
  }, { times: 1 })
  const result = admin.waitForResponse(approvalURL)
  await approveButton(admin).click()
  const response = await result
  assert.equal(response.status(), 200)
  const posted = response.request().postDataJSON()
  assert.equal(posted.mode, 'all')
  assert.match(posted.plan_hash, /^[a-f0-9]{64}$/)
  assert.ok(accepted.approval.id > 0)
  assert.equal(accepted.ok, true)
  assert.equal(accepted.database, 'orders')
  assert.equal(accepted.plan_id, 1)
  assert.equal(accepted.status, 'approved')
  assert.equal(accepted.approval.plan_hash, posted.plan_hash)
  assert.equal(accepted.approval.mode, 'all')
  assert.equal(accepted.approval.via, 'ui')
  await decision(admin, 'Approved')
  const loaded = admin.waitForResponse(origin + '/api/v1/plans/1?database=orders')
  await admin.reload()
  const saved = (await (await loaded).json()).approvals
  assert.equal(saved.length, 1)
  assert.equal(saved[0].id, accepted.approval.id)
  assert.equal(saved[0].plan_hash, posted.plan_hash)
  await decision(admin, 'Approved')
  await admin.getByTestId('plan-header').scrollIntoViewIfNeeded()
  await expect(admin.getByTestId('plan-stage-status-1')).toContainText('Not started')
  await expect(admin.getByTestId('plan-stage-1')).toContainText('not measured yet')
  await expect(admin.getByRole('button', { name: 'Cancel plan' })).toBeEnabled()
  await capture(admin, 'approved')
}

// Only delay the in-flight POST. The database and both HTTP replies are real.
async function staleApproval(admin, browser) {
  const other = await tab(browser)
  const account = await invite(admin, 'admin')
  await signIn(other, target, account)
  await expect(approveButton(other)).toBeEnabled()
  await openPending(admin)
  await admin.getByLabel('Decision reason').fill(reason)
  let release
  const pause = new Promise(resolve => { release = resolve })
  await other.route(approvalURL, async route => {
    await pause
    await route.fallback()
  })
  const sent = other.waitForRequest(approvalURL)
  const reply = other.waitForResponse(approvalURL)
  try {
    await approveButton(other).click()
    const request = await sent
    assert.equal(request.postDataJSON().mode, 'all')
    assert.match(request.postDataJSON().plan_hash, /^[a-f0-9]{64}$/)
    await expect(approveButton(other)).toBeDisabled()
    await admin.getByRole('button', { name: 'Reject plan' }).click()
    await expect(admin.getByTestId('plan-header')).toContainText('Rejected')
  } finally {
    release()
  }
  const result = await reply
  assert.equal(result.status(), 409)
  assert.equal((await result.json()).code, 'not_pending')
  await expect(other.getByRole('alert').filter({ hasText: 'not awaiting approval' }))
    .toContainText('(409)')
  await decision(other, 'Rejected')
  await other.reload()
  await decision(other, 'Rejected')
  assert.equal(writes.filter(x => x.endsWith('/reject')).length, 1)
  await capture(other, 'late-approval')
}

async function roleChange(admin, browser) {
  const user = await invite(admin, 'admin')
  const other = await tab(browser)
  await signIn(other, target, user)
  await expect(approveButton(other)).toBeEnabled()
  const row = admin.getByRole('row').filter({ hasText: user.email })
  const role = row.getByTestId('user-role-select')
  await expect(role).toHaveValue('admin')
  const save = row.getByRole('button', { name: 'Save role for ' + user.email, exact: true })
  await expect(save).toBeDisabled()
  await role.selectOption('viewer')
  await expect(save).toBeEnabled()
  assert.equal(writes.filter(x => x.endsWith('/role')).length, 0)
  const response = admin.waitForResponse(r =>
    r.request().method() === 'PUT' && r.url().endsWith('/role'))
  await save.click()
  assert.equal((await response).status(), 200)
  await expect(role).toHaveValue('viewer')
  await expect(save).toBeDisabled()
  const submitted = other.waitForResponse(approvalURL)
  await approveButton(other).click()
  assert.equal((await submitted).status(), 403)
  await expect(other.getByTestId('plan-approval')).toContainText('(403)')
  await other.reload()
  await expect(other.getByTestId('plan-approval')).toContainText('you can review it')
  await expect(other.getByTestId('plan-header')).toContainText('Awaiting approval')
  await expect(decisions(other)).toHaveCount(0)
  assert.equal(writes.filter(x => x.endsWith('/role')).length, 1)
  assert.equal(writes.filter(x => x.endsWith('/approve')).length, 1)
  assert.equal(receipts(), 1)
}

async function main() {
  const browser = await chromium.launch({ headless: true })
  try {
    const admin = await tab(browser)
    const href = await triage(admin)
    if (fixture.case === 'first') await firstVisit(admin, href)
    else if (fixture.case === 'approval') {
      await check('Approval on the current plan survives reload', () => approve(admin))
    } else if (fixture.case === 'role') {
      await check('Role changes apply to open plans', () => roleChange(admin, browser))
    } else if (fixture.case === 'stale') {
      await check('Late approval cannot undo rejection', () => staleApproval(admin, browser))
    } else await journey(admin, browser, href)
    console.log('API requests', requests)
    await check('No exceptions, external requests, throttling or unexpected writes', async () => {
      assert.deepEqual(problems, [])
    })
  } finally {
    await browser.close()
  }
}

main().catch(err => {
  const line = err.stack?.match(/senior-dba\.cjs:(\d+)/)?.[1]
  console.log('Fixture stopped', err.name, 'line', line || '?')
  process.exitCode = 1
})
