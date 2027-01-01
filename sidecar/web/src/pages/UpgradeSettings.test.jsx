import { afterEach, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

afterEach(() => vi.unstubAllGlobals())

const known = { state: 'known', items: [] }
const pass = {
  id: 'U6', status: 'pass', total: 0, rows: [], reason: 'No incompatible settings found.',
}
const routine = {
  object: 'public.parse_input()', name: 'escape_string_warning', source: 'routine', setting: 'on',
  change: 'Review the routine default.',
}
const mixed = { ...pass, total: 1, rows: [routine] }
const base = {
  requested_database: 'shop', newest_major: 19, source: { major: 17 }, target: { major: 19 },
  method: 'pg_upgrade', provider: 'self-managed',
  cluster_settings: {
    status: 'pass', reason: 'All defaults checked.', incomplete: false, defaults_complete: true,
    databases_required: 1, databases_checked_for_routines: 1, total: 0, rows: [],
  },
  pg19_objects: {
    id: 'pg19_objects', title: 'Objects that block PostgreSQL 19', status: 'pass',
    database_state_checked: true, database_oid_checked: true,
    total: 0, rows: [], reason: 'No conflicting casts.',
  },
  extension_path: known, slot_plan: known, collation_reindex: known, blockers: known,
  checklist: [
    { step: 'resolve_blockers', order: 1, title: 'Resolve the blockers',
      owner: 'operator', detail: 'No blockers found.' },
    { step: 'rehearsal', order: 5, title: 'Rehearse', owner: 'operator', detail: 'Time the copy.' },
  ],
}
const retry = { name: /run a new check/i }
const endpoint = '/api/v1/databases/shop/upgrade-brief?method=pg_upgrade'

async function show(settings, other = {}, next) {
  const request = vi.fn().mockResolvedValueOnce(Response.json({ ...base, settings, ...other }))
  if (next) request.mockImplementationOnce(next)
  vi.stubGlobal('fetch', request)
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
  await screen.findByLabelText('Target version')
  return request
}

function requireReview() {
  expect(document.body).not.toHaveTextContent(/no (confirmed )?blockers|nothing found that blocks/i)
  expect(document.body).not.toHaveTextContent(/rehearse the upgrade on a full copy/i)
  expect(document.body).not.toHaveTextContent(/no (local|specific) objects|no incompatible/i)
  expect(document.body).toHaveTextContent(/incomplete settings check|settings.*incomplete/i)
  expect(document.body).toHaveTextContent('Time the copy.')
  expect(screen.getByRole('button', retry)).toBeEnabled()
}

it('keeps a routine named in a saved pass without inventing a restore blocker', async () => {
  const request = await show(mixed)
  const row = screen.getByText('escape_string_warning = on').closest('li')
  expect(row).toHaveTextContent(/routine.*public\.parse_input\(\)/)
  expect(row).toHaveTextContent(routine.change)
  expect(document.body).not.toHaveTextContent(/blocks restore|database connection states/i)
  requireReview()
  expect(request).toHaveBeenCalledTimes(1)
})

it.each([
  ['missing section', undefined],
  ['empty section', null],
  ['missing counts in a structured check', { id: 'U6', status: 'pass' }],
  ['missing total', { ...pass, total: undefined }],
  ['missing rows', { ...pass, rows: undefined }],
  ['unnamed positive total', { ...pass, total: 1 }],
  ['negative total', { ...pass, total: -1 }],
  ['string total', { ...pass, total: '0' }],
  ['wrong check', { ...pass, id: 'U5' }],
  ['invalid rows', { ...pass, rows: 'none' }],
  ['invalid sample', { ...pass, rows: [null] }],
  ['partial read', { ...pass, incomplete: true }],
  ['cancelled read', { ...pass, sqlstate: '57014' }],
  ['warning missing its evidence', { ...pass, status: 'warn', total: 1 }],
])('requires another check for a saved report with %s', async (_, settings) => {
  await show(settings)
  requireReview()
  expect(document.body).not.toHaveTextContent(/57014|undefined|null|NaN|\bU6\b/)
})

it.each([
  ['a zero count', { ...mixed, total: 0 }],
  ['no status', { ...mixed, status: undefined }],
  ['a broken sample', { ...mixed, rows: [null, { name: {} }, routine] }],
  ['a warning with fewer rows than reported', { ...mixed, status: 'warn', total: 2 }],
])('preserves usable evidence beside %s', async (_, settings) => {
  await show(settings)
  expect(document.body).toHaveTextContent(routine.object)
  expect(document.body).toHaveTextContent(routine.name)
  expect(document.body).not.toHaveTextContent(/\[object Object\]|showing 1 of 0/i)
  requireReview()
})

it('retains a historical blocker without trusting the contradictory settings pass', async () => {
  const reason = 'Reset the stored setting before restoring this database.'
  const items = [{ check: 'U6', title: 'Stored settings', reason, total: 1 }]
  await show(pass, { blockers: { ...known, items } })
  expect(document.body.textContent.split(reason)).toHaveLength(2)
  requireReview()
})

it('keeps both gaps and one retry when the object check is also old', async () => {
  await show(pass, { pg19_objects: undefined, blockers: { ...known, unknown_checks: ['U6'] } })
  expect(document.body).toHaveTextContent(/database connection states/i)
  expect(document.body).not.toHaveTextContent(/\bU6\b/)
  requireReview()
})

it('also suppresses stale checklist advice outside the PG19 physical path', async () => {
  const source = { major: 14 }
  const request = await show(pass, { source }, async () => Response.json({
    ...base, source, target: { major: 18 }, settings: mixed,
  }))
  fireEvent.change(screen.getByLabelText('Target version'), { target: { value: '18' } })
  expect(await screen.findByLabelText('Target version')).toHaveValue('18')
  expect(request.mock.calls.map(([url]) => url)).toEqual([endpoint, endpoint + '&target_major=18'])
  expect(document.body).toHaveTextContent(routine.object)
  expect(document.body).not.toHaveTextContent(/database connection states/i)
  requireReview()
})

it('keeps a documented startup warning distinct from a failed read', async () => {
  const rows = [{ name: 'io_workers', source: 'configuration file', setting: '3' }]
  await show({ id: 'U6', status: 'warn', reason: 'Review startup options.', rows, total: 1 })
  expect(document.body).toHaveTextContent(/io_workers = 3.*startup risk/i)
  expect(document.body).toHaveTextContent(/no blockers.*review the settings/i)
  expect(screen.queryByRole('button', retry)).toBeNull()
})

it('rechecks once and clears the mixed result only after new evidence arrives', async () => {
  let finish
  const pending = new Promise(resolve => { finish = resolve })
  const request = await show(mixed, {}, () => pending)
  const run = screen.getByRole('button', retry)
  fireEvent.click(run)
  expect(run).toBeDisabled()
  fireEvent.click(run)
  expect(request).toHaveBeenCalledTimes(2)
  expect(request.mock.calls.map(([url]) => url)).toEqual([endpoint, endpoint])
  expect(document.body).not.toHaveTextContent(/no blockers|rehearse the upgrade/i)
  await act(async () => finish(Response.json({ ...base, settings: pass })))
  expect(screen.queryByRole('button', retry)).toBeNull()
  expect(document.body).toHaveTextContent(/checks for shop found no blockers/i)
  expect(document.body).toHaveTextContent(/rehearse the upgrade on a full copy/i)
  expect(document.body).not.toHaveTextContent(/incomplete|parse_input|escape_string_warning/i)
})
