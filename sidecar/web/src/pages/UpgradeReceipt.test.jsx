import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

const known = { state: 'known', items: [] }
const reason = 'No incompatible settings found for this database or its global roles.'
const clean = {
  id: 'U6', title: 'Settings', status: 'pass', reason, total: 0, rows: null,
}
const receipt = { brief_id: 731, stored_at: '2026-12-01T18:23:40Z', stored: true }
const row = {
  name: 'io_workers', source: 'configuration file', object: 'server', setting: '',
  change: 'Review io_min_workers and io_max_workers on the target.',
}
const saved = /\bsaved\b.{0,22}\b731\b/i
const reused = /\b(?:reused|unchanged|matches)\b.{0,22}\b731\b/i
const clear = /no blockers found|nothing found that blocks it|no incompatible settings/i

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

// Transport only. Older responses may have neither U6 nor a persistence receipt.
// UpgradeChoiceRefresh handles simultaneous requests and late replies.
async function read(overrides = {}) {
  const body = {
    requested_database: 'shop', database: 'shop', method: 'pg_upgrade',
    source: { major: 18, version_num: 180007 }, newest_major: 19, target: { major: 19 },
    blockers: known, extension_path: known, slot_plan: known, collation_reindex: known,
    query_time_share: known, settings: clean, ...receipt, ...overrides,
    checklist: [{
      order: 1, step: 'resolve_blockers', title: 'Resolve the blockers',
      owner: 'operator', detail: 'no blockers found',
    }],
  }
  const fetch = vi.fn(async () => Response.json(body))
  vi.stubGlobal('fetch', fetch)
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
  await screen.findByText(/(?:retry|steps)/i)
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(fetch.mock.calls[0][0]).toBe('/api/v1/databases/shop/upgrade-brief?method=pg_upgrade')
}

async function inconsistent(settings, blockers = known) {
  await read({ settings, blockers })
  expect(screen.getByRole('alert')).toHaveTextContent(/setting/i)
  expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled()
  expect(document.body).not.toHaveTextContent(clear)
  expect(document.body).not.toHaveTextContent(saved)
  expect(document.body).not.toHaveTextContent(reused)
}

it('R01 identifies the saved revision without promising it is the latest', async () => {
  await read()
  expect(document.body).toHaveTextContent(saved)
  expect(document.body).not.toHaveTextContent(reused)
  expect(document.body).not.toHaveTextContent(/\blatest\b/i)
  expect(document.body).toHaveTextContent(reason)
})

it('R02 identifies a matching revision without claiming another save', async () => {
  await read({ stored: false })
  expect(document.body).toHaveTextContent(reused)
  expect(document.body).not.toHaveTextContent(/\b(?:saved|latest)\b/i)
  expect(document.body).toHaveTextContent(reason)
})

it('R03 keeps the result after a failed save and never renders a receipt', async () => {
  await read({ store_error: 'fixture write unavailable' })
  const warning = screen.getByRole('status')
  expect(warning).toHaveTextContent(/could not confirm whether this report was saved/i)
  expect(warning).not.toHaveTextContent(/could not save|saved as|reused/i)
  expect(document.body).not.toHaveTextContent(/731|fixture write unavailable/)
  expect(document.body).toHaveTextContent(/no blockers found/i)
})

it('R04 does not invent a receipt for a zero row number', async () => {
  await read({ brief_id: 0, stored: false })
  expect(document.body).not.toHaveTextContent(/\b(saved|reused|unchanged|matches)\b/i)
  expect(document.body).toHaveTextContent(/no blockers found/i)
})

it('R05 does not round an unrepresentable row number', async () => {
  await read({ brief_id: Number.MAX_SAFE_INTEGER + 1 })
  expect(document.body).not.toHaveTextContent(/9007199254|\bsaved\b/i)
  expect(document.body).toHaveTextContent(/no blockers found/i)
})

it('R06 refuses an incomplete settings pass', async () => {
  await inconsistent({ ...clean, incomplete: true })
})

it('R07 refuses a pass with evidence of risk', async () => {
  await inconsistent({ ...clean, total: 1, rows: [row] })
})

it('R08 refuses an unknown check alongside an all-clear summary', async () => {
  await inconsistent({ ...clean, status: 'unknown', reason: 'Cannot read settings.' })
})

it('R09 refuses a positive check that lost its rows', async () => {
  await inconsistent({ ...clean, status: 'warn', reason: 'Review settings.', total: 1 })
})

it('R10 refuses a setting row that lost its source', async () => {
  await inconsistent({
    ...clean, status: 'warn', reason: 'Review settings.', total: 1, rows: [{ ...row, source: '' }],
  })
})

it('R11 refuses a clean check alongside a conflicting settings blocker', async () => {
  const item = { check: 'U6', title: 'Settings', reason: 'Restore failed.', total: 1 }
  await inconsistent(clean, { ...known, items: [item] })
})
