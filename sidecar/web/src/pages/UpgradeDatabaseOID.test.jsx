import { afterEach, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

afterEach(() => vi.unstubAllGlobals())

const known = { state: 'known', items: [] }
const base = {
  requested_database: 'shop', source: { major: 17 }, target: { major: 19 }, newest_major: 19,
  method: 'pg_upgrade', provider: 'self-managed',
  cluster_settings: {
    status: 'pass', reason: 'All defaults checked.', incomplete: false, defaults_complete: true,
    databases_required: 1, databases_checked_for_routines: 1, total: 0, rows: [],
  },
  settings: { status: 'pass' }, blockers: known,
  extension_path: known, slot_plan: known, collation_reindex: known,
  checklist: [
    { step: 'resolve_blockers', order: 1, title: 'Resolve the blockers',
      owner: 'operator', detail: 'No blockers found.' },
    { step: 'rehearsal', order: 5, title: 'Rehearse',
      owner: 'operator', detail: 'Time the copy.' },
  ],
}
const check = 'pg19_objects'
const title = 'Objects that block PostgreSQL 19'
const old = {
  id: check, title, status: 'pass', rows: [], total: 0, database_state_checked: true,
  reason: 'No conflicting casts or network keys in this database.',
}
const current = { ...old, database_oid_checked: true }
const row = { kind: 'database_oid', oid: '5', object: '"original_database"' }
const action = 'Have an operator review source database "original_database" because its OID 5 ' +
  'conflicts with postgres on the PostgreSQL 19 target, then rehearse pg_upgrade on a fresh copy.'
const failure = 'Could not check for a conflict with the target postgres database at OID 5.'
const conflict = {
  ...current, status: 'block', rows: [row], total: 1, totals: { database_oid: 1 },
  reason: action + ' Check casts and network keys in each database.',
}
const cast = { kind: 'cast', object: 'uuid to bytea' }
const casts = {
  ...old, status: 'block', reason: 'Check custom casts.', rows: [cast], total: 1,
  totals: { cast: 1 },
}
const retry = { name: /run a new check/i }

async function show(pg19_objects, fields = {}, next) {
  const request = vi.fn().mockResolvedValueOnce(Response.json({ ...base, pg19_objects, ...fields }))
  if (next) request.mockImplementationOnce(next)
  vi.stubGlobal('fetch', request)
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }, { name: 'copy' }]} />)
  await screen.findByLabelText('Target version')
  return request
}

function objects() {
  return screen.getByRole('region', { name: 'PostgreSQL 19 objects' })
}

function noClearance() {
  expect(document.body).not.toHaveTextContent(/no blockers|nothing found that blocks/i)
  expect(document.body).not.toHaveTextContent(/rehearse the upgrade on a full copy/i)
  expect(document.body).not.toHaveTextContent(/database_oid|pg19_objects|57014/i)
  expect(document.body).toHaveTextContent('Time the copy.')
}

it('shows the confirmed source identity and gives the operator each instruction once', async () => {
  const item = { check, title, reason: conflict.reason, total: 1 }
  await show(conflict, {
    blockers: { ...known, items: [item] },
    checklist: [{ ...base.checklist[0], detail: action }, base.checklist[1]],
  })
  expect(objects()).toHaveTextContent(/database OID conflict \(1\)/i)
  const entry = within(objects()).getByRole('listitem')
  expect(entry).toHaveTextContent(row.object)
  expect(entry).toHaveTextContent(/OID 5\b/)
  expect(document.body.textContent.split(action)).toHaveLength(2)
  expect(document.body.textContent.match(/in each (source )?database\b/gi)).toHaveLength(1)
  expect(document.body).not.toHaveTextContent(/incomplete|verify the objects/i)
  expect(screen.queryByRole('button', retry)).toBeNull()
  noClearance()
})

it('preserves quoted source names and other groups when an independent read fails', async () => {
  const object = '"old\\nname\\"\\\\\\x01\\u2028"'
  const gap = 'Could not check tablespace conflicts.'
  await show({
    ...conflict, total: 3, incomplete: true, sqlstate: '57014',
    rows: [cast, { ...row, object }, { kind: 'database_state', object: '17' }],
    totals: { database_oid: 1, database_state: 1, cast: 1 },
    reason: action.replace(row.object, object) + ' ' + gap,
  }, { blockers: { state: 'unknown', unknown_checks: [check], items: [] } })
  const region = objects()
  expect(region).toHaveTextContent(object)
  expect(region).toHaveTextContent(/database connection state \(1\).*Database OID 17/i)
  expect(region).toHaveTextContent(/casts \(1\).*uuid to bytea/i)
  expect(within(region).getAllByRole('listitem')).toHaveLength(3)
  expect(document.body.textContent.split(gap)).toHaveLength(2)
  expect(document.body).toHaveTextContent(/object check is incomplete/i)
  expect(screen.queryByRole('button', retry)).toBeNull()
  noClearance()
})

it.each([
  { oid: 5 }, { oid: '05' }, { oid: '6' }, { oid: undefined },
  { object: null }, { object: 'unquoted' }, { object: '""' }, { object: '"postgres"' },
  { object: '"two\nlines"' }, { object: '"bad"quote"' },
])('keeps valid counts and unrelated evidence beside a bad sample %j', async fields => {
  await show({
    ...conflict, rows: [{ ...row, ...fields }, cast], reason: 'Verify these conflicts.',
    total: 2, totals: { database_oid: 1, cast: 1 },
  })
  expect(objects()).toHaveTextContent(/database OID conflict \(1\)/i)
  expect(within(objects()).getByRole('listitem')).toHaveTextContent(cast.object)
  expect(document.body).toHaveTextContent(/object check is incomplete/i)
  noClearance()
})

it('retains an identified conflict without trusting a contradictory saved pass', async () => {
  await show({ ...current, rows: [row] })
  expect(within(objects()).getByRole('listitem')).toHaveTextContent(row.object)
  expect(document.body).toHaveTextContent(/object check is incomplete/i)
  expect(document.body).not.toHaveTextContent(current.reason)
  noClearance()
})

it.each([
  [14, undefined], [15, false], [16, 'true'], [17, null], [18, 1],
])('qualifies a PG%i state-only pass until the OID read is confirmed', async (major, flag) => {
  const request = await show({ ...old, database_oid_checked: flag }, { source: { major } })
  expect(document.body).toHaveTextContent(/earlier checks for shop found no blockers/i)
  expect(document.body).not.toHaveTextContent(/database connection states|the checks for shop/i)
  expect(document.body).not.toHaveTextContent(/rehearse the upgrade on a full copy/i)
  expect(document.body.textContent.match(/OID 5\b/gi)).toHaveLength(1)
  expect(screen.getByRole('button', retry)).toBeEnabled()
  expect(request).toHaveBeenCalledTimes(1)
})

it('offers one retry across legacy state, OID and settings gaps', async () => {
  await show(undefined, { settings: undefined })
  expect(document.body).toHaveTextContent(/settings check is incomplete/i)
  expect(document.body).toHaveTextContent(/database connection states/i)
  expect(document.body).toHaveTextContent(/OID 5\b/i)
  expect(screen.getByRole('button', retry)).toBeEnabled()
  noClearance()
})

it('keeps an older confirmed hazard and asks only for the missing OID evidence', async () => {
  await show(casts)
  expect(document.body).toHaveTextContent(casts.reason)
  expect(objects()).toHaveTextContent(cast.object)
  expect(document.body).toHaveTextContent(/OID 5\b/i)
  expect(document.body).not.toHaveTextContent(/database connection states/i)
  expect(screen.getByRole('button', retry)).toBeEnabled()
  noClearance()
})

it('shows an OID read failure once alongside an independent blocker', async () => {
  await show({
    ...casts, reason: casts.reason + ' ' + failure, incomplete: true, sqlstate: '57014',
  })
  expect(objects()).toHaveTextContent(cast.object)
  expect(document.body.textContent.split(failure)).toHaveLength(2)
  expect(document.body.textContent.match(/OID 5\b/gi)).toHaveLength(1)
  expect(screen.getByRole('button', retry)).toBeEnabled()
  noClearance()
})

it('keeps a failed read distinct from a collision in the absence of any findings', async () => {
  await show({ ...old, status: 'unknown', reason: failure, incomplete: true, sqlstate: '57014' })
  expect(document.body.textContent.split(failure)).toHaveLength(2)
  expect(document.body.textContent.match(/OID 5\b/gi)).toHaveLength(1)
  expect(document.body).not.toHaveTextContent(title)
  expect(screen.getByRole('button', retry)).toBeEnabled()
  noClearance()
})

it('rejects a saved pass paired with the actual OID failure sentence', async () => {
  await show({ ...current, reason: failure })
  expect(document.body.textContent.split(failure)).toHaveLength(2)
  expect(document.body).toHaveTextContent(/object check is incomplete/i)
  expect(document.body).not.toHaveTextContent(title)
  noClearance()
})

it('waits for a single fresh OID read before restoring the rehearsal step', async () => {
  let finish
  const pending = new Promise(resolve => { finish = resolve })
  const request = await show(old, {}, () => pending)
  const button = screen.getByRole('button', retry)
  fireEvent.click(button)
  expect(button).toBeDisabled()
  fireEvent.click(button)
  expect(request).toHaveBeenCalledTimes(2)
  const url = '/api/v1/databases/shop/upgrade-brief?method=pg_upgrade'
  expect(request.mock.calls.map(([path]) => path)).toEqual([url, url])
  expect(document.body).not.toHaveTextContent(/rehearse the upgrade on a full copy/i)
  await act(async () => finish(Response.json({ ...base, pg19_objects: current })))
  expect(screen.queryByRole('button', retry)).toBeNull()
  expect(document.body).not.toHaveTextContent(/earlier checks|OID 5|incomplete/i)
  expect(document.body).toHaveTextContent(/the checks for shop found no blockers/i)
  expect(document.body).toHaveTextContent(/rehearse the upgrade on a full copy/i)
})

it('drops the historical OID gap on an earlier target despite stale fields', async () => {
  const request = await show(old, {}, async () => Response.json({
    ...base, target: { major: 18 }, pg19_objects: conflict,
  }))
  expect(document.body).toHaveTextContent(/OID 5\b/i)
  fireEvent.change(screen.getByLabelText('Target version'), { target: { value: '18' } })
  expect(await screen.findByLabelText('Target version')).toHaveValue('18')
  expect(request.mock.calls[1][0]).toContain('target_major=18')
  expect(screen.queryByRole('button', retry)).toBeNull()
  expect(document.body).not.toHaveTextContent(/OID 5|original_database|earlier checks/i)
  expect(document.body).toHaveTextContent('Nothing found that blocks it.')
})
