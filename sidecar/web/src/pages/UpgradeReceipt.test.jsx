import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import { verified19 } from './upgradeEvidence.fixture'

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
const clear =
  /no blockers found|found no blockers|nothing found that blocks it|no incompatible settings/i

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

async function readClean(overrides = {}) {
  await read({ ...verified19, settings: clean, ...overrides })
  expect(screen.getByRole('heading', { name: 'What blocks it' }).parentElement)
    .toHaveTextContent('The checks for shop found no blockers.')
  expect(screen.getByRole('listitem')).toHaveTextContent('Rehearse the upgrade on a full copy.')
}

// A navigation button can mention a saved checklist with no persistence receipt.
function statements() {
  return screen.getAllByRole('paragraph').map(node => node.textContent.trim()).join('\n')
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
  await readClean()
  expect(statements()).toMatch(/^Saved as revision 731\.$/m)
  expect(document.body).not.toHaveTextContent(reused)
  expect(document.body).not.toHaveTextContent(/\blatest\b/i)
  expect(document.body).toHaveTextContent(reason)
})

it('R02 identifies a matching revision without claiming another save', async () => {
  await readClean({ stored: false })
  expect(statements()).toMatch(/^Reused revision 731\.$/m)
  expect(statements()).not.toMatch(/\b(?:saved|latest)\b/i)
  expect(document.body).not.toHaveTextContent(/\blatest\b/i)
  expect(document.body).toHaveTextContent(reason)
})

it('R03 keeps the result after a failed save and never renders a receipt', async () => {
  await readClean({ store_error: 'fixture write unavailable' })
  const warning = screen.getByRole('status')
  expect(warning).toHaveTextContent(/could not confirm whether this report was saved/i)
  expect(warning).not.toHaveTextContent(/could not save|saved as|reused/i)
  expect(document.body).not.toHaveTextContent(/731|fixture write unavailable/)
  expect(statements()).not.toMatch(/\brevision\b/i)
})

it('R04 does not invent a receipt for a zero row number', async () => {
  await readClean({ brief_id: 0, stored: false })
  expect(statements()).not.toMatch(/\b(saved|reused|unchanged|matches|revision)\b/i)
})

it('R05 does not round an unrepresentable row number', async () => {
  await readClean({ brief_id: Number.MAX_SAFE_INTEGER + 1 })
  expect(document.body).not.toHaveTextContent(/9007199254/)
  expect(statements()).not.toMatch(/\b(saved|reused|unchanged|matches|revision)\b/i)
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

function quotedNames() {
  const title = 'Settings the target removed or renamed'
  const reason = 'Stored settings can stop pg_upgrade during restore even if its check succeeds. ' +
    'Remove or replace escape_string_warning at the listed sources, then rehearse on a copy.'
  const change = 'removed in PostgreSQL 19. Reset the setting even when its value is on.'
  const routine = { source: 'routine', name: 'escape_string_warning', change }
  const known = { state: 'known', items: [] }
  const rows = [
    { ...routine, object: 'public."Ship  Order"()', setting: 'off' },
    { ...routine, object: 'public."Ship Order"()', setting: 'on' },
  ]

  return {
    requested_database: 'shop', database: 'shop', method: 'pg_upgrade',
    source: { major: 18, version_num: 180002 }, target: { major: 19 }, newest_major: 19,
    settings: { id: 'U6', title, status: 'block', reason, total: 2, rows },
    blockers: {
      state: 'known', summary: '1 blocker',
      reason: 'every check that blocks the upgrade, from this run',
      items: [{ check: 'U6', title, reason, total: 2 }],
    },
    extension_path: known, slot_plan: known, collation_reindex: known, query_time_share: known,
    checklist: [{
      order: 1, step: 'resolve_blockers', title: 'Resolve the blockers', owner: 'operator',
      detail: 'U6 ' + title + ' (2)',
    }],
    brief_id: 0, stored: false, stored_at: '0001-01-01T00:00:00Z',
    store_error: 'store upgrade brief of shop: commit: unexpected EOF',
  }
}

const plan = quotedNames()

// A save can be uncertain even when the server returns a complete plan.
async function showNames(extra = {}) {
  const response = {
    ...plan, ...extra,
  }
  const fetch = vi.fn(async () => Response.json(response))
  vi.stubGlobal('fetch', fetch)
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
  await screen.findByText(/(?:retry|steps)/i)
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(fetch.mock.calls[0][0]).toBe('/api/v1/databases/shop/upgrade-brief?method=pg_upgrade')
}

it('R12 preserves both quoted routine names with their own values', async () => {
  await showNames()
  for (const { object, setting } of plan.settings.rows) {
    const subject = screen.getByText(object, { normalizer: s => s })
    const item = subject.closest('li')
    expect(item).toBeVisible()
    const fields = item.textContent.replace(plan.settings.rows[0].change, '')
    expect(fields.match(/\b(?:on|off)\b/g)).toEqual([setting])
    expect(getComputedStyle(subject).whiteSpace).toMatch(/^(pre-wrap|break-spaces)$/)
  }
})

it('R13 keeps both findings after an uncertain commit', async () => {
  await showNames()
  expect(screen.getByRole('status')).toHaveTextContent(/could not confirm whether/i)
  expect(document.body).not.toHaveTextContent(/unexpected EOF|saved as|reused|could not save/i)
  expect(document.body).toHaveTextContent(plan.settings.reason)
  expect(document.body).toHaveTextContent('U6 ' + plan.settings.title + ' (2)')
})

it('R14 refuses a clean checklist alongside confirmed settings blockers', async () => {
  await showNames({ checklist: [{ ...plan.checklist[0], detail: 'no blockers found' }] })
  expect(screen.getByRole('alert')).toHaveTextContent(/setting/i)
  expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled()
  expect(document.body).not.toHaveTextContent(clear)
})

it('R15 refuses a clean settings summary that omits the known blockers', async () => {
  await showNames({ blockers: { ...plan.blockers, summary: 'no blockers found' } })
  expect(screen.getByRole('alert')).toHaveTextContent(/setting/i)
  expect(document.body).not.toHaveTextContent(clear)
})
