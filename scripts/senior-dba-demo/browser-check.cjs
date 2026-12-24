// Optional repository-only smoke check. Credentials arrive through an anonymous pipe.
'use strict'
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')

async function inspectRecord(page, origin) {
  const link = page.getByRole('link', { name: 'Investigation link', exact: true })
  await link.waitFor()
  const match = /^#\/review\?db=orders&run=([1-9]\d*)$/.exec(await link.getAttribute('href'))
  assert.ok(match)
  const id = match[1]
  const endpoint = origin + '/api/v1/databases/orders/review/runs/' + id
  const [response] = await Promise.all([
    page.waitForResponse(r => r.url() === endpoint && r.request().method() === 'GET'),
    link.click(),
  ])
  assert.equal(response.status(), 200)
  const view = await response.json()
  assert.equal(String(view.run_id_text ?? view.run_id), id)
  assert.equal(view.plan.status, 'proposed')
  assert.equal(view.discovery.pilot.database, 'orders')
  assert.ok(view.why_now.some(row => row.kind === 'pre_upgrade' &&
    row.database === 'orders' && String(row.run_id) === id && row.detail.target_major === 18))
  assert.ok(view.stages.some(row => row.name === 'model' &&
    row.state === 'skipped' && row.output.skip_code === 'disabled'))
  assert.ok(view.stages.some(row => row.name === 'experiment' &&
    row.state === 'skipped' && row.output.skip_code === 'disabled'))
  for (const s of view.stages) {
    assert.equal(s.ref, 'review/' + id + '/' + s.attempt + '/' + s.name)
    assert.ok(s.elapsed_ms >= 0)
  }
  assert.ok(!('latest' in view) && !('grade' in view) && !('viewed_at' in view))
  const record = page.getByTestId('deep-review')
  await record.getByRole('heading', { name: 'Deep Review #' + id + ' \u00b7' }).waitFor()
  await record.getByRole('heading', { name: 'Why this investigation ran' }).waitFor()
  assert.ok((await record.innerText()).includes('PostgreSQL 18'))
  assert.match(await record.innerText(), /experiment · skipped.*clone experiments disabled/)
  assert.doesNotMatch(await record.textContent(), /cleanup unconfirmed|Clone cost unknown/)
  assert.equal(await page.getByTestId('grade-card').count(), 0)
  assert.equal(await record.getByRole('button', { name: 'Cancel investigation' }).count(), 0)
  const latest = page.getByRole('link', { name: 'Latest review', exact: true })
  assert.equal(await latest.getAttribute('href'), '#/review?db=orders')
  await latest.click()
  await link.waitFor()
  assert.equal(await link.getAttribute('href'), match[0])
  const model = view.stages.find(s => s.name === 'model')
  assert.ok(model.reason)
  assert.equal(await page.getByTestId('review-report').getAttribute('data-run'), id)
  assert.equal(await page.getByTestId('model-pass').innerText(),
    'Model pass: skipped: ' + model.reason)
  return { id, href: match[0] }
}

async function inspectPlan(page, origin, email, password) {
  const url = origin + '/#/review?db=orders'
  await page.goto(url)
  await page.getByTestId('login-email').fill(email)
  await page.getByTestId('login-password').fill(password)
  await page.getByTestId('login-submit').click()
  await page.getByTestId('app-loaded').waitFor()
  await page.goto(url)
  const source = await inspectRecord(page, origin)
  const grade = page.getByTestId('grade-card')
  await grade.getByRole('heading', { name: 'Why the latest grade ran' }).waitFor()
  const gradeText = await grade.innerText()
  assert.ok(gradeText.includes('Upgrade readiness'))
  assert.ok(gradeText.includes('PostgreSQL 18'))
  const link = page.getByRole('link', { name: 'View plan #1', exact: true })
  await link.waitFor()
  assert.equal(await link.getAttribute('href'), '#/changes?tab=plans&plan=1&database=orders')
  await page.getByText('Awaiting approval · Not started', { exact: false }).first().waitFor()
  await page.getByText('If measurements show a regression', { exact: false }).first().waitFor()
  await link.click()
  await page.getByTestId('plan-view').waitFor()
  await page.getByRole('button', { name: 'Approve the stage' }).waitFor()
  const back = page.getByRole('link', { name: 'Source investigation #' + source.id, exact: true })
  await back.waitFor()
  assert.equal(await back.getAttribute('href'), source.href)
  const stage = await page.getByTestId('plan-stage-1').innerText()
  assert.ok(stage.includes('Verify for up to 60 minutes.'))
  assert.ok(stage.includes('Attempt guarded removal of the new index on regression.'))
  assert.ok(stage.includes('A regression halts the plan.'))
  assert.ok(stage.includes('Halt for review on an inconclusive result'))
  assert.ok(stage.includes('expiry'))
  for (const id of ['plan-header', 'plan-stage-1']) {
    const text = await page.getByTestId(id).innerText()
    assert.ok(text.includes('query -9223372036854775807'))
  }
}

async function main() {
  const { port, email, password } = JSON.parse(fs.readFileSync(0, 'utf8'))
  assert.ok(Number.isInteger(port) && port > 0 && port <= 65535)
  assert.ok(email === 'reviewer@example.invalid' && /^[0-9a-f]{40}$/.test(password))
  const origin = 'http://127.0.0.1:' + port
  const { chromium } = require(path.resolve(__dirname, '../../e2e/node_modules/@playwright/test'))
  const browser = await chromium.launch({ headless: true })
  try {
    const page = await browser.newPage({ serviceWorkers: 'block' })
    page.setDefaultTimeout(30000)
    await page.route('**/*', route => {
      const req = route.request()
      const target = new URL(req.url())
      if (target.origin !== origin) return route.abort()
      const signIn = req.method() === 'POST' && target.pathname === '/api/v1/auth/login'
      if (!signIn && !['GET', 'HEAD'].includes(req.method())) return route.abort()
      return route.continue()
    })
    await inspectPlan(page, origin, email, password)
  } finally {
    await browser.close()
  }
}

main().catch(error => {
  // Browser diagnostics can contain form data. The launcher reports only the failed step.
  process.exitCode = error instanceof Error && error.name === 'TimeoutError' ? 2 : 1
})
