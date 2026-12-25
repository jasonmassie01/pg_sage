// Chromium can start a native <a download> outside page.route. Exercise the transfer
// on loopback. The signed repository sample supplies real archive bytes only. Workload
// contents and signature validation belong to internal/api/workload_pack_export_test.go.
// Each test owns a separate ephemeral listener with no shared mutable state.
import { test, expect, type Download, type Page } from '@playwright/test'
import { once } from 'node:events'
import { readFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { buffer } from 'node:stream/consumers'
import { gunzipSync } from 'node:zlib'
import { mockAllAPIs } from './fixtures'
import { packSHA, routePacks } from './mocks/workloadPacks'

const archive = readFileSync(new URL(
  '../../../docs/outcomes-sample/outcomes.tar.gz', import.meta.url))
const short = packSHA.slice(0, 12)
const filename = `pg_sage-workload-primary-${short}.tar.gz`
const endpoint = `/api/v1/databases/primary/workload-packs/${packSHA}/export`

async function readExport(download: Download) {
  const failure = await download.failure()
  if (failure) throw new Error(`Export transfer failed: ${failure}`)
  const bytes = await buffer(await download.createReadStream())
  if (!bytes.equals(archive)) throw new Error('Export bytes differ from the fixture')
  return bytes
}

async function clickExport(page: Page, baseURL: string, origin: string) {
  const source = new URL(baseURL)
  expect(['localhost', '127.0.0.1', '[::1]']).toContain(source.hostname)
  // Serve the original UI under the same origin as the real download. Only static
  // assets reach Vite. API requests either use the fixtures or the loopback listener.
  await page.route(origin + '/**', async route => {
    const url = new URL(route.request().url())
    if (url.pathname.startsWith('/api/')) return route.abort()
    url.host = source.host
    const response = await route.fetch({ url: url.href, maxRedirects: 0 })
    return route.fulfill({ response })
  })
  await mockAllAPIs(page)
  await routePacks(page, 'primary', true)
  await page.route(origin + endpoint, route => route.continue())
  await page.goto(origin + '/#/database')
  await page.getByRole('combobox', { name: 'Database scope' }).selectOption('primary')
  const link = page.getByTestId(`pack-export-${short}`)
  await expect(link).toHaveAttribute('href', endpoint)
  const pending = page.waitForEvent('download')
  await link.click()
  return pending
}

for (const status of [200, 503]) {
  test(`evidence export HTTP ${status} checks bytes even with a valid filename`,
    async ({ page, baseURL }) => {
      if (!baseURL) throw new Error('The dashboard fixture needs a local baseURL')
      const requests: string[] = []
      const server = createServer((req, res) => {
        if (req.url !== endpoint) return res.writeHead(404).end()
        requests.push(`${req.method} ${req.url}`)
        res.writeHead(status, {
          'Content-Type': status === 200 ? 'application/gzip' : 'text/plain',
          'Content-Disposition': `attachment; filename="${filename}"`,
        })
        res.end(status === 200 ? archive : 'Export unavailable')
      })
      server.listen(0, '127.0.0.1')
      try {
        await once(server, 'listening')
        const address = server.address()
        if (!address || typeof address === 'string') throw new Error('Missing TCP address')
        const download = await clickExport(page, baseURL, `http://127.0.0.1:${address.port}`)
        expect(download.suggestedFilename()).toBe(filename)
        if (status === 200) {
          const bytes = await readExport(download)
          expect(bytes.equals(archive)).toBe(true)
          expect(gunzipSync(bytes).includes('manifest.sig')).toBe(true)
        } else {
          await expect(readExport(download)).rejects
            .toThrow(/Export (transfer failed|bytes differ)/)
        }
        expect(requests).toEqual([`GET ${endpoint}`])
      } finally {
        server.close()
        server.closeAllConnections()
      }
    })
}
