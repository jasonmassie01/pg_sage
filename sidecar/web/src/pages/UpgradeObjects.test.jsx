import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

afterEach(() => vi.unstubAllGlobals())

const known = { state: 'known', items: [] }
const cluster = {
  status: 'pass', reason: 'All defaults checked.', incomplete: false, defaults_complete: true,
  databases_required: 1, databases_checked_for_routines: 1, total: 0, rows: [],
}
const check = 'pg19_objects'
const title = 'Objects that block PostgreSQL 19'
const pass = {
  id: check, title, status: 'pass', total: 0, rows: [],
  reason: 'No conflicting casts or network keys in this database.',
}
const reason = 'Custom casts between uuid and bytea conflict during restore.'
const item = { check, title, reason, total: 2 }
const casts = {
  ...pass, status: 'block', reason, total: 2, totals: { cast: 2 },
  rows: [{ kind: 'cast', object: 'uuid to bytea' }, { kind: 'cast', object: 'bytea to uuid' }],
}
const base = {
  requested_database: 'shop', newest_major: 19, source: { major: 17 }, target: { major: 19 },
  method: 'pg_upgrade', cluster_settings: cluster,
  extension_path: known, slot_plan: known, collation_reindex: known,
  settings: { status: 'pass' }, blockers: known,
  checklist: [
    { step: 'resolve_blockers', order: 1, title: 'Resolve the blockers',
      owner: 'operator', detail: 'no blockers found' },
    { step: 'rehearsal', order: 5, title: 'Rehearse', owner: 'operator',
      detail: 'Time the rehearsal.' },
  ],
}

async function show(fields, next) {
  const fetch = vi.fn().mockResolvedValueOnce(Response.json({ ...base, ...fields }))
  if (next) fetch.mockResolvedValueOnce(Response.json({ ...base, ...next }))
  vi.stubGlobal('fetch', fetch)
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
  await screen.findByLabelText('Target version')
  return fetch
}

function noClearance() {
  expect(document.body).not.toHaveTextContent(/no blockers|nothing found that blocks/i)
  expect(document.body).not.toHaveTextContent(/pg19_objects|rehearse the upgrade on a full copy/i)
  expect(document.body).toHaveTextContent('Time the rehearsal.')
}

function objects() {
  return screen.getByRole('region', { name: 'PostgreSQL 19 objects' })
}

it('shows actual affected objects once and labels local and shared evidence', async () => {
  const findings = {
    ...casts, total: 6,
    totals: { cast: 2, btree_gist: 1, database: 1, tablespace: 1, encoding: 1 },
    rows: [...casts.rows,
      { kind: 'btree_gist', object: 'public."v6 network"' },
      { kind: 'encoding', object: '99382' },
      { kind: 'database', object: '27182' },
      { kind: 'tablespace', object: '31415' }],
  }
  await show({ pg19_objects: findings, blockers: { ...known, items: [{ ...item, total: 6 }] } })
  const region = objects()
  expect(region).toHaveTextContent(/casts and btree_gist indexes.*shop only/i)
  expect(region).toHaveTextContent(/casts \(2\).*uuid to bytea.*bytea to uuid/i)
  expect(region).toHaveTextContent(/btree_gist.*\(1\).*public\."v6 network"/i)
  expect(region).toHaveTextContent(/MULE_INTERNAL.*\(1\).*database OID 99382/i)
  expect(region).toHaveTextContent(/line breaks.*\(1\).*database OID 27182/i)
  expect(region).toHaveTextContent(/line breaks.*\(1\).*tablespace OID 31415/i)
  expect(within(region).getAllByRole('listitem')).toHaveLength(6)
  expect(document.body.textContent.split(reason)).toHaveLength(2)
  expect(document.body.textContent.split(title)).toHaveLength(2)
  expect(document.body).not.toHaveTextContent(/no local objects|checks incomplete/i)
  noClearance()
})

it('shows database eligibility with OIDs separate from database name issues', async () => {
  const action = 'On the copy, check which databases allow connections.'
  await show({ pg19_objects: {
    ...casts, reason: action, totals: { database_state: 1, database: 1 },
    rows: [{ kind: 'database_state', object: '4294967295' },
      { kind: 'database', object: '18' }],
  } })
  expect(objects()).toHaveTextContent(/database connection state \(1\).*Database OID 4294967295/i)
  expect(objects()).toHaveTextContent(/line breaks in database names \(1\).*Database OID 18/i)
  expect(document.body).toHaveTextContent(action)
  expect(document.body).not.toHaveTextContent(/database_state|object check.*incomplete/i)
  noClearance()
})

it('keeps partial database eligibility evidence and hides invalid OIDs', async () => {
  const ids = ['81', '0', '4294967296', 'private_name', 87, null]
  await show({ pg19_objects: {
    ...casts, total: ids.length, totals: { database_state: ids.length },
    reason: 'Check database connections on the copy.', incomplete: true, sqlstate: '42P01',
    rows: ids.map(object => ({ kind: 'database_state', object })),
  } })
  expect(objects()).toHaveTextContent(/database connection state \(6\).*Database OID 81/i)
  expect(within(objects()).getAllByRole('listitem')).toHaveLength(1)
  expect(document.body).not.toHaveTextContent(/private_name|4294967296|OID 0|OID 87|database_state/)
  expect(document.body).toHaveTextContent(/object check.*incomplete/i)
  noClearance()
})

it('keeps the full per-kind count but never renders more than 50 samples', async () => {
  const rows = Array.from({ length: 51 }, (_, i) => ({
    kind: 'btree_gist', object: 'public.net_' + (i + 1),
  }))
  await show({ pg19_objects: {
    ...casts, rows, reason: 'Review the affected network indexes.',
    total: 51, totals: { btree_gist: 51 },
  } })
  expect(objects()).toHaveTextContent(/showing 50 of 51/i)
  expect(objects()).toHaveTextContent(/btree_gist.*\(51\)/i)
  expect(within(objects()).getAllByRole('listitem')).toHaveLength(50)
  expect(objects()).toHaveTextContent('public.net_50')
  expect(objects()).not.toHaveTextContent('public.net_51')
  noClearance()
})

it('keeps a confirmed object before missing checks without repeating the key', async () => {
  await show({
    cluster_settings: { ...cluster, status: 'unknown', incomplete: true, databases_required: 3 },
    pg19_objects: { ...casts, incomplete: true, sqlstate: '57014' },
    blockers: { state: 'unknown', unknown_checks: [check, 'cluster_settings'], items: [item] },
    checklist: [{ ...base.checklist[0], detail: 'Unverified checks include pg19_objects.' },
      base.checklist[1]],
  })
  expect(document.body).toHaveTextContent(/casts between uuid and bytea.*1 of 3 databases/i)
  expect(document.body).toHaveTextContent(/object check.*incomplete/i)
  expect(document.body.textContent.split(reason)).toHaveLength(2)
  expect(objects()).toHaveTextContent('bytea to uuid')
  noClearance()
})

it('does not lose a confirmed object if its blocker list has not caught up', async () => {
  await show({ pg19_objects: casts })
  expect(document.body).toHaveTextContent(title)
  expect(document.body).toHaveTextContent(reason)
  expect(objects()).toHaveTextContent('uuid to bytea')
  noClearance()
})

it('keeps the known object and avoids invented gaps alongside complete settings', async () => {
  await show({
    cluster_settings: { ...cluster, status: 'block', total: 1,
      rows: [{ name: 'escape_string_warning', count: 1 }] },
    pg19_objects: casts,
    blockers: { ...known, items: [item, { check: 'cluster_settings', total: 1 }] },
  })
  expect(document.body).toHaveTextContent('escape_string_warning')
  expect(objects()).toHaveTextContent('bytea to uuid')
  expect(document.body).not.toHaveTextContent(/incomplete|could not verify/i)
  noClearance()
})

it('keeps a usable local sample when a shared identifier is malformed', async () => {
  await show({ pg19_objects: {
    ...casts, rows: [...casts.rows, { kind: 'database', object: 'bad\nname' }, null],
    total: 4, totals: { cast: 2, database: 2 },
  } })
  expect(objects()).toHaveTextContent('uuid to bytea')
  expect(objects()).not.toHaveTextContent(/bad|NaN|undefined|null/)
  expect(document.body).toHaveTextContent(/verify|incomplete/i)
  noClearance()
})

it('still shows a kind with no named sample in a truncated list', async () => {
  const rows = Array.from({ length: 50 }, (_, i) => ({
    kind: 'btree_gist', object: 'public.geo_' + i,
  }))
  await show({ pg19_objects: {
    ...casts, rows, total: 51, totals: { btree_gist: 50, encoding: 1 },
  } })
  expect(objects()).toHaveTextContent(/showing 50 of 51/i)
  expect(objects()).toHaveTextContent(/MULE_INTERNAL.*\(1\)/i)
  noClearance()
})

it('keeps an object check that appears only in historical unknown checks', async () => {
  await show({ blockers: { state: 'unknown', items: [], unknown_checks: [check] } })
  expect(document.body).toHaveTextContent(/object check.*incomplete/i)
  noClearance()
})

it('explains which read failed without turning a missing read into a blocker', async () => {
  const gap = 'Could not check tablespace conflicts.'
  await show({
    pg19_objects: { ...pass, status: 'unknown', incomplete: true, reason: gap },
    blockers: { state: 'unknown', items: [], unknown_checks: [check] },
  })
  expect(document.body.textContent.split(gap)).toHaveLength(2)
  expect(document.body).not.toHaveTextContent(title)
  noClearance()
})

it('uses the surviving blocker reason when the detailed check lost its explanation', async () => {
  await show({ pg19_objects: { ...casts, reason: '' }, blockers: { ...known, items: [item] } })
  expect(document.body.textContent.split(reason)).toHaveLength(2)
  expect(objects()).toHaveTextContent('uuid to bytea')
  expect(document.body).toHaveTextContent(/object check.*incomplete/i)
  noClearance()
})

it('never repeats an earlier pass as the reason for an unknown result', async () => {
  await show({ pg19_objects: { ...pass, status: 'unknown', incomplete: true } })
  expect(document.body).not.toHaveTextContent(pass.reason)
  expect(document.body).toHaveTextContent(/object check.*incomplete/i)
  noClearance()
})

it('preserves a historical blocker when its matching object section is missing', async () => {
  await show({ blockers: { ...known, items: [item] } })
  expect(document.body.textContent.split(reason)).toHaveLength(2)
  expect(document.body).toHaveTextContent(/object check.*incomplete/i)
  noClearance()
})

it('retains the aggregate blocker even if a contradictory check claims success', async () => {
  await show({ pg19_objects: pass, blockers: { ...known, items: [item] } })
  expect(document.body).toHaveTextContent(reason)
  expect(document.body).not.toHaveTextContent(pass.reason)
  expect(document.body).toHaveTextContent(/object check.*incomplete/i)
  noClearance()
})

it('keeps the reported count from a blocker without inventing a complete sample', async () => {
  await show({ blockers: { ...known, items: [item] } })
  expect(objects()).toHaveTextContent(/2 reported objects/i)
  expect(within(objects()).queryAllByRole('listitem')).toHaveLength(0)
  expect(document.body).toHaveTextContent(/object check.*incomplete/i)
  noClearance()
})

it('keeps the full reported total when the per-kind breakdown is missing', async () => {
  const rows = Array.from({ length: 50 }, (_, i) => ({
    kind: 'btree_gist', object: 'public.geo_' + i,
  }))
  await show({ pg19_objects: { ...casts, total: 51, totals: undefined, rows } })
  expect(objects()).toHaveTextContent(/showing 50 of 51 reported objects/i)
  expect(within(objects()).getAllByRole('listitem')).toHaveLength(50)
  expect(document.body).toHaveTextContent(/object check.*incomplete/i)
  noClearance()
})

it('rejects a read failure paired with an otherwise clean saved result', async () => {
  const failure = 'Could not check cast conflicts.'
  await show({ pg19_objects: { ...pass, reason: failure } })
  expect(document.body.textContent.split(failure)).toHaveLength(2)
  expect(document.body).toHaveTextContent(/object check.*incomplete/i)
  expect(document.body).not.toHaveTextContent(title)
  noClearance()
})

it('does not turn a malformed historical total into an object count', async () => {
  await show({ blockers: { ...known, items: [{ ...item, total: '2' }] } })
  expect(objects()).not.toHaveTextContent(/reported objects/i)
  expect(document.body).toHaveTextContent(/object check.*incomplete/i)
  noClearance()
})

it.each([
  ['null check', null],
  ['wrong identifier', { ...pass, id: 'U6' }],
  ['nonempty rows', { ...pass, rows: casts.rows }],
  ['positive total', { ...pass, total: 2 }],
  ['positive kind counts', { ...pass, totals: { database: 1 } }],
  ['wrong kind count', { ...pass, totals: { cast: '0' } }],
  ['missing total', { ...pass, total: undefined }],
  ['negative total', { ...pass, total: -1 }],
  ['no sample array', { ...pass, rows: undefined }],
  ['timeout', { ...pass, sqlstate: '57014' }],
  ['partial read', { ...pass, incomplete: true }],
  ['unrecognized status', { ...pass, status: 'ok' }],
  ['unknown result', { ...pass, status: 'unknown', reason: 'Could not read casts.' }],
])('withholds clearance for a %s', async (_, pg19_objects) => {
  await show({ pg19_objects })
  expect(document.body).toHaveTextContent(/object check.*incomplete/i)
  expect(document.body).not.toHaveTextContent(pass.reason)
  noClearance()
})

it('shows the scope of a clean object check and keeps its local summary', async () => {
  await show({ pg19_objects: pass })
  expect(document.body).toHaveTextContent(/casts and btree_gist indexes.*shop only/i)
  expect(document.body).toHaveTextContent(/checks for shop found no blockers/i)
  expect(document.body).not.toHaveTextContent(/object check.*incomplete/i)
})

it('keeps a clean older brief when the optional check is absent', async () => {
  await show({})
  expect(document.body).toHaveTextContent(/checks for shop found no blockers/i)
  expect(document.body).not.toHaveTextContent(/object check|PostgreSQL 19 objects/i)
})

it('removes the sample on an earlier target even if a stale field survives', async () => {
  await show({ pg19_objects: casts }, { target: { major: 18 }, pg19_objects: casts })
  expect(objects()).toHaveTextContent('bytea to uuid')
  fireEvent.change(screen.getByLabelText('Target version'), { target: { value: '18' } })
  expect(await screen.findByLabelText('Target version')).toHaveValue('18')
  expect(document.body).not.toHaveTextContent('bytea to uuid')
  expect(document.body).toHaveTextContent('Nothing found that blocks it.')
})

it.each(['logical', 'blue_green'])('ignores a stray object payload for %s', async method => {
  const fetch = await show({ pg19_objects: casts }, { method, pg19_objects: casts })
  expect(objects()).toHaveTextContent('uuid to bytea')
  const picker = screen.getByRole('combobox', { name: 'Upgrade method' })
  fireEvent.change(picker, { target: { value: method } })
  expect(await screen.findByLabelText('Target version')).toHaveValue('19')
  expect(picker).toHaveValue(method)
  const endpoint = '/api/v1/databases/shop/upgrade-brief?method='
  expect(fetch.mock.calls.map(([url]) => url)).toEqual([endpoint + 'pg_upgrade', endpoint + method])
  expect(document.body).not.toHaveTextContent('uuid to bytea')
  expect(document.body).toHaveTextContent('Nothing found that blocks it.')
})

// Concurrent work uses the existing request hook. UpgradeCluster.test.jsx holds a request
// open across a target change. This file verifies the rendered evidence after that change.
