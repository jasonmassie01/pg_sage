// Build the local UX study from the reviewed prototype with the real card catalogue.
// Run from sidecar/web with node scripts/comprehension.mjs after Playwright setup.
import { chromium } from '@playwright/test'
import { readFile, writeFile, mkdir } from 'node:fs/promises'
import { resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

const repo = fileURLToPath(new URL('../../../', import.meta.url))
const source = resolve(repo, 'scripts/comprehension/src')
const out = resolve(repo, 'docs/research/participant')
const read = name => readFile(resolve(source, name), 'utf8')
const combine = async paths => (await Promise.all(paths.map(read))).join('\n')

async function prototype() {
  const examples = JSON.parse(await read('extra-copy.json'))
  const live = JSON.parse(await readFile(resolve(repo, 'sidecar/internal/card/copy.json'), 'utf8'))
  const cards = Object.fromEntries([...examples, ...live].map(row =>
    [row.issue, { ...row.card, checking: row.checking || '', known: row.known || '' }]))
  const css = await combine(['base.css', 'pages.css'])
  const js = await combine(['data.js', 'words.js', 'store.js', 'home.js', 'ui.js',
    'pages.js', 'setup.js', 'more.js', 'app.js'])
  const head = '<meta http-equiv="Content-Security-Policy" content="connect-src \'none\'; ' +
    'form-action \'none\'; object-src \'none\'; base-uri \'none\'">'
  const data = JSON.stringify(cards).replaceAll('</', '<\\/')
  const code = "'use strict';\n(function(){\nconst CATALOGUE = " + data + ';\n' + js + '\n})();'
  return (await read('shell.html')).replace('<head>', '<head>' + head)
    .replace('/*CSS*/', () => css + '\n.proto {display:none!important}')
    .replace('/*JS*/', () => code)
}

const scenes = [
  ['A', 'home?state=clear'], ['B', 'home?state=plan'], ['C', 'home?state=outage'],
  ['D', 'home?state=unreachable'], ['E', 'home?state=plan'],
  ['F', 'permission?state=plan'], ['G', 'setup/3?state=first-hour'],
]

async function picture(browser, id, route, phone) {
  const viewport = phone ? { width: 390, height: 844 } : { width: 1440, height: 1000 }
  const page = await browser.newPage({ viewport, timezoneId: 'America/Chicago' })
  const failures = []
  page.on('pageerror', e => failures.push(e.message))
  await page.route(/^https?:/, route => route.abort())
  await page.goto(pathToFileURL(resolve(out, 'H.html')).href + '#' + route)
  await page.locator('main h1').waitFor({ timeout: 5000 })
  if (await page.locator('.proto').isVisible()) throw new Error('A state label is visible')
  if (id === 'E') {
    await page.locator("[id^='card-orders-delete-'].main").first().click()
    if (await page.locator('dialog[open]').count()) await page.locator('#dialog-yes').click()
    await page.getByText('Undo removes the index again.', { exact: false }).first()
      .waitFor({ timeout: 8000 })
  }
  if (id === 'G') await page.locator('#backup-host').waitFor({ timeout: 5000 })
  if (failures.length) throw new Error(id + ' failed to render. ' + failures.join(' '))
  await page.evaluate(() => globalThis.scrollTo(0, 0))
  const name = id + (phone ? '-phone' : '') + '.png'
  await page.screenshot({ path: resolve(out, name), fullPage: true, animations: 'disabled' })
  await page.close()
}

async function buildPacket() {
  await mkdir(out, { recursive: true })
  await writeFile(resolve(out, 'H.html'), await prototype())
  const shell = await read('participant.html')
  const browser = await chromium.launch()
  try {
    for (const [id, route] of scenes) {
      await picture(browser, id, route, false)
      await picture(browser, id, route, true)
      const limit = id === 'G' ? 0 : id === 'F' ? 30 : 10
      const page = shell.replaceAll('ID_TOKEN', id).replaceAll('TIME_LIMIT', String(limit))
      await writeFile(resolve(out, id + '.html'), page)
    }
  } finally {
    await browser.close()
  }
}

await buildPacket()
