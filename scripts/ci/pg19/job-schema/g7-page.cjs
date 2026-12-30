'use strict'

// The runner owns the built app, browser setup, fixture, and independent native checks.
const origin = 'http://127.0.0.1:56086'
const url = origin + '/#/advanced/migration-check'
const lint = origin + '/api/v1/migrations/lint'
const cases = ['retained', 'corrected', 'absent']
const timeout = 35000

class ObservationError extends Error {}

function check(ok, reason) {
  if (!ok) throw new ObservationError(reason)
}

function inputs(database, major) {
  check(process.env.GITHUB_ACTIONS === 'true' &&
    process.env.RUNNER_ENVIRONMENT === 'github-hosted', 'expected hosted runner')
  check(typeof database === 'string' && /^[A-Za-z0-9_.-]{1,63}$/.test(database) &&
    !['all', '.', '..'].includes(database), 'invalid fixture alias')
  check(/^1[4-9]$/.test(String(major)), 'expected major 14 through 19')
}

async function openPage(page, database) {
  const options = { waitUntil: 'domcontentloaded', timeout }
  let document = await page.goto(url, options)
  // A page already on the same dashboard can navigate by fragment without loading a document.
  if (document === null && page.url() === url) document = await page.reload(options)
  check(document?.status() === 200 && page.url() === url, 'migration page unavailable')
  const heading = page.getByRole('heading', { name: 'Check a migration', exact: true, level: 2 })
  await heading.waitFor({ state: 'visible', timeout })
  const section = heading.locator('..')
  const select = section.getByRole('combobox', { name: 'Database', exact: true })
  await select.selectOption({ label: database }, { timeout })
  check(await select.inputValue() === database, 'unexpected database selection')
  return section
}

async function review(page, section, database, sql) {
  const editor = section.getByLabel(/^Paste the SQL of your migration/)
  await editor.fill(sql, { timeout })
  await section.locator('ol').waitFor({ state: 'detached', timeout })
  const button = section.getByRole('button', { name: 'Check it', exact: true })
  const [response] = await Promise.all([
    page.waitForResponse(r => r.url() === lint && r.request().method() === 'POST', { timeout }),
    button.click({ timeout }),
  ])
  const req = response.request()
  const body = req.postDataJSON()
  check(req.frame() === page.mainFrame() && !response.fromServiceWorker(), 'unexpected source')
  check(body.database === database && body.sql === sql && Object.keys(body).length === 2,
    'wrong migration request')
  check(response.status() === 200, 'lint HTTP ' + response.status())
  return response.json()
}

function statement(report, database, major, sql) {
  check(report.requested_database === database && report.static === false, 'wrong review target')
  check(Number.isInteger(report.pg_version) && Math.floor(report.pg_version / 10000) === +major,
    'unexpected PostgreSQL version')
  check(Array.isArray(report.statements) && report.statements.length === 1, 'wrong result count')
  const [row] = report.statements
  check(row.index === 1 && row.statement === sql, 'unexpected reviewed statement')
  const verdicts = ['safe', 'review', 'risky']
  check(verdicts.includes(report.verdict) && verdicts.includes(row.verdict), 'missing verdict')
  check(['known', 'unrecognized'].includes(row.status), 'unknown reader status')
  check(Array.isArray(row.hazards), 'missing hazards')
  return row
}

async function readCard(section, database, sql) {
  const message = 'This was checked against ' + database + ', nothing was run.'
  const confirmed = section.getByText(message, { exact: true })
  await confirmed.waitFor({ state: 'visible', timeout })
  check(await confirmed.getAttribute('role') === 'status', 'missing confirmation')
  check(await section.getByRole('alert').count() === 0, 'page reported an error')
  const card = section.locator('ol > li')
  check(await card.count() === 1, 'unexpected visible statement count')
  const heading = card.getByRole('heading', { level: 3 })
  check(await heading.isVisible(), 'missing verdict heading')
  const label = await heading.locator('span').innerText()
  check(['Safe', 'Needs a look', 'Risky'].includes(label), 'unrecognized displayed verdict')
  const text = await card.innerText()
  await card.locator('details > summary').click({ timeout })
  const statementText = card.locator('details > pre')
  await statementText.waitFor({ state: 'visible', timeout })
  check(await statementText.innerText() === sql, 'stale statement on page')
  return { label, text, confirmation: message }
}

async function measure(page, section, database, major, name) {
  const sql = 'ALTER TABLE public.g7_' + name + ' VALIDATE CONSTRAINT nn'
  const report = await review(page, section, database, sql)
  const row = statement(report, database, major, sql)
  const display = await readCard(section, database, sql)
  check(page.url() === url, 'migration page changed')
  return {
    case: name, database, sql, pg_version: report.pg_version, static: report.static,
    verdict: report.verdict, statement_verdict: row.verdict, status: row.status,
    lock_timeout_missing: row.lock_timeout_missing, hazards: row.hazards,
    annotations: row.annotations || [], note: row.note || '', notes: report.notes || [],
    ...display,
  }
}

// Measure all three labels even when they disagree with the native SQL outcomes.
async function observe(page, database, major) {
  inputs(database, major)
  let step = 'opening migration page'
  let errors = 0
  let posts = 0
  const countError = () => { errors++ }
  const countPost = request => {
    if (request.url() === lint && request.method() === 'POST') posts++
  }
  const remote = target => /^https?:$/.test(target.protocol) && target.origin !== origin
  const block = route => route.abort('blockedbyclient')
  await page.route(remote, block)
  page.on('request', countPost)
  page.on('pageerror', countError)
  try {
    const section = await openPage(page, database)
    const rows = []
    for (const name of cases) {
      step = name
      const row = await measure(page, section, database, major, name)
      check(posts === rows.length + 1 && errors === 0, 'unexpected requests or page errors')
      rows.push(row)
      console.log('G7_PAGE ' + JSON.stringify(row))
    }
    console.log('G7_PAGE_DONE ' + rows.length)
    return rows
  } catch (err) {
    const reason = err instanceof ObservationError ? err.message : 'browser or response error'
    throw new ObservationError(step + ' - ' + reason)
  } finally {
    page.off('request', countPost)
    page.off('pageerror', countError)
    await page.unroute(remote, block)
  }
}

module.exports = { observe }
