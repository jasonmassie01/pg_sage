import { afterEach, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

afterEach(() => vi.unstubAllGlobals())

const known = { state: 'known', items: [] }
const endpoint = '/api/v1/databases/shop/upgrade-brief?method='
const pass = {
  status: 'pass', incomplete: false, reason: 'No incompatible defaults.',
  databases_required: 1, databases_checked_for_routines: 1,
  defaults_complete: true, total: 0, rows: [],
}
const gap = {
  ...pass, databases_required: 3, status: 'unknown', incomplete: true,
  reason: 'Check the remaining databases.',
}
const blocked = {
  ...gap, status: 'block', total: 3,
  rows: [
    { name: 'standard_conforming_strings', count: 1 },
    { name: 'escape_string_warning', count: 2 },
  ],
  reason: 'Incompatible database defaults.',
}
const item = { check: 'cluster_settings', title: 'Server settings', reason: blocked.reason }
const partial = {
  state: 'unknown', unknown_checks: ['cluster_settings'], items: [],
  reason: 'Some checks were incomplete.',
}
const base = {
  requested_database: 'shop', source: { major: 18 }, target: { major: 19 }, newest_major: 19,
  extension_path: known, slot_plan: known, collation_reindex: known,
  settings: { id: 'U6', status: 'pass', total: 0, rows: [] },
  blockers: { ...known, summary: 'no blockers found' },
  checklist: [
    { step: 'resolve_blockers', order: 1, title: 'Resolve the blockers',
      owner: 'operator', detail: 'no blockers found' },
    { step: 'rehearsal', order: 5, title: 'Rehearse', owner: 'operator',
      detail: 'Measure downtime on a copy.' },
  ],
}

async function show(fields, next) {
  const fetch = vi.fn().mockResolvedValueOnce(Response.json({ ...base, ...fields }))
  if (next) fetch.mockImplementation(next)
  vi.stubGlobal('fetch', fetch)
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }, { name: 'clone' }]} />)
  expect(await screen.findByLabelText('Target version')).toHaveValue('19')
  return fetch
}

function noClearance() {
  expect(document.body).not.toHaveTextContent(/nothing found that blocks|no confirmed blockers/i)
  expect(document.body).not.toHaveTextContent(/no blockers|upgrade is safe|cluster_settings/i)
  expect(document.body).toHaveTextContent('Measure downtime on a copy.')
}

function scope() {
  return screen.getByRole('region', { name: 'Settings across the server' })
}

it('leads with confirmed defaults and counts before missing routine checks', async () => {
  await show({
    source: { major: 14 }, method: 'pg_upgrade', cluster_settings: blocked,
    blockers: { ...partial, items: [item] },
  })
  const server = scope()
  expect(server).toHaveTextContent(/3 .*defaults.*block this upgrade/i)
  expect(server).toHaveTextContent(/standard_conforming_strings\s*×\s*1/)
  expect(server).toHaveTextContent(/escape_string_warning\s*×\s*2/)
  expect(server).toHaveTextContent(/block this upgrade.*routine settings checked in 1 of 3/i)
  expect(server).toHaveTextContent(/check the other 2/i)
  const local = screen.getByRole('heading', { name: 'What blocks it' })
  expect(server.compareDocumentPosition(local) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  expect(document.body.textContent.match(/standard_conforming_strings/g)).toHaveLength(1)
  noClearance()
})

it('keeps a confirmed setting even if inventory and default reads failed later', async () => {
  await show({
    cluster_settings: {
      ...blocked, databases_required: null, total: 1, defaults_complete: false,
      rows: [{ name: 'escape_string_warning', count: 1, database: 'other_db', value: 'raw' }],
    },
  })
  expect(scope()).toHaveTextContent(/default.*blocks this upgrade/i)
  expect(scope()).toHaveTextContent('escape_string_warning')
  expect(scope()).toHaveTextContent(/could not count the databases/i)
  expect(scope()).toHaveTextContent(/check .*defaults/i)
  expect(document.body).not.toHaveTextContent(/of 0|of null|other_db|raw/)
  noClearance()
})

it('treats an unexamined database as a gap without inventing a blocker', async () => {
  await show({ cluster_settings: gap, blockers: partial })
  expect(scope()).toHaveTextContent(/routine settings checked in 1 of 3 databases/i)
  expect(scope()).toHaveTextContent(/check the other 2/i)
  expect(scope()).not.toHaveTextContent(/block|fix/i)
  noClearance()
})

it.each([undefined, 'unknown', 'pass', 'unexpected'])(
  'keeps valid counts for review without claiming a block for status %s', async status => {
    await show({ cluster_settings: { ...blocked, status } })
    expect(scope()).toHaveTextContent(/verify .*defaults/i)
    expect(scope()).toHaveTextContent(/standard_conforming_strings\s*×\s*1/)
    expect(scope()).toHaveTextContent(/escape_string_warning\s*×\s*2/)
    expect(scope()).not.toHaveTextContent(/block|fix/i)
    if (status === 'unknown') expect(scope()).toHaveTextContent('1 of 3 databases')
    expect(document.body).not.toHaveTextContent('Fix the incompatible defaults')
    noClearance()
  })

it('withholds clearance when a reported pass also carries a read error', async () => {
  await show({ cluster_settings: { ...pass, sqlstate: '57014' } })
  noClearance()
  expect(scope()).toHaveTextContent(/could not verify/i)
  expect(document.body).not.toHaveTextContent(/57014|rehearse .*full copy/i)
})

it.each([
  ['a missing payload', undefined],
  ['a conflicting total', { ...blocked, total: 1 }],
  ['an invalid group', { ...blocked, rows: [{ name: 'escape_string_warning', count: '3' }] }],
])('keeps a historical blocker count-neutral with %s', async (_, cluster_settings) => {
  await show({ cluster_settings, blockers: { ...known, items: [{ ...item, total: 3 }] } })
  expect(scope()).toHaveTextContent(/upgrade.*blocked.*defaults/i)
  expect(scope()).not.toHaveTextContent(/a default |\d+ incompatible|escape_string_warning/i)
  expect(document.body).toHaveTextContent('Fix the incompatible defaults')
  noClearance()
})

it('counts a failed local routine read as zero, even with a full default scan', async () => {
  await show({ cluster_settings: {
    ...gap, databases_required: 1, databases_checked_for_routines: 0,
  } })
  expect(scope()).toHaveTextContent(/routine settings checked in 0 of 1 database\./i)
  expect(scope()).toHaveTextContent(/check .*routine/i)
  noClearance()
})

it('qualifies a fully observed pass and preserves the rehearsal step', async () => {
  await show({ cluster_settings: pass })
  expect(scope()).toHaveTextContent(/routine settings checked in 1 of 1 database\./i)
  expect(document.body).toHaveTextContent(/checks for shop found no blockers/i)
  expect(document.body).toHaveTextContent(/rehearse .*full copy/i)
  expect(document.body).toHaveTextContent('Measure downtime on a copy.')
  expect(document.body).not.toHaveTextContent(/no blockers found|nothing found that blocks/i)
})

it('never lets a complete cluster check overrule a local blocker', async () => {
  const reason = 'Reset this routine default.'
  await show({
    cluster_settings: pass,
    settings: { id: 'U6', status: 'block', reason, total: 1, rows: [
      { source: 'routine', name: 'escape_string_warning', object: 'public.parse_input()' },
    ] },
    blockers: { ...known, items: [{ check: 'U6', title: 'Stored settings', reason }] },
  })
  expect(scope()).toHaveTextContent(/1 of 1 database/)
  expect(document.body).toHaveTextContent('public.parse_input()')
  expect(document.body).toHaveTextContent(reason)
  noClearance()
})

it.each([
  ['older report', undefined],
  ['missing section', null],
  ['wrong type', 'pass'],
  ['empty section', {}],
  ['unknown status', { ...pass, status: 'ok' }],
  ['no inventory', { ...pass, databases_required: null }],
  ['zero databases', { ...pass, databases_required: 0 }],
  ['fractional count', { ...pass, databases_required: 1.5 }],
  ['missing routine count', { ...pass, databases_checked_for_routines: undefined }],
  ['string count', { ...pass, databases_checked_for_routines: '1' }],
  ['unobserved routines', { ...pass, databases_required: 2 }],
  ['impossible count', { ...pass, databases_required: 2, databases_checked_for_routines: 2 }],
  ['missing completeness', { ...pass, incomplete: undefined }],
  ['partial result', { ...pass, incomplete: true }],
  ['unverified defaults', { ...pass, defaults_complete: false }],
  ['wrong flag type', { ...pass, defaults_complete: 'true' }],
  ['missing total', { ...pass, total: undefined }],
  ['nonzero total', { ...pass, total: 1 }],
  ['missing evidence', { ...pass, rows: undefined }],
  ['invalid evidence', { ...pass, rows: [null] }],
  ['contradictory evidence', { ...pass, rows: blocked.rows }],
  ['missing reason', { ...pass, reason: '' }],
])('withholds both clean messages for %s', async (_, cluster_settings) => {
  await show({ cluster_settings })
  noClearance()
  expect(scope()).toHaveTextContent(/check|verify/i)
  expect(scope()).not.toHaveTextContent(/NaN|undefined|null|1 of 0|2 of 2/)
})

it('rejects an inconsistent pass when a confirmed item survives in the brief', async () => {
  await show({ cluster_settings: pass, blockers: { ...known, items: [item] } })
  expect(scope()).toHaveTextContent(/block/i)
  noClearance()
})

it('does not repeat stale prose when cluster evidence is missing', async () => {
  await show({
    checklist: [{ ...base.checklist[0], detail: 'Upgrade is safe.' }, base.checklist[1]],
    settings: { status: 'warn', reason: 'Review startup.', rows: [] },
  })
  expect(document.body).toHaveTextContent('Review startup.')
  noClearance()
})

it('handles a missing cluster assessment without printing an internal key', async () => {
  await show({ blockers: partial })
  expect(scope()).toHaveTextContent(/verify|check/i)
  noClearance()
})

it('leads with a local restore blocker before the missing routine checks', async () => {
  const reason = 'Reset this routine default.'
  await show({
    cluster_settings: gap,
    settings: { status: 'block', reason, total: 1, rows: [
      { source: 'routine', name: 'escape_string_warning', object: 'public.parse_input()' },
    ] },
    blockers: { ...partial, items: [{ check: 'U6', title: 'Stored settings', reason }] },
  })
  expect(document.body).toHaveTextContent(/Reset this routine default.*1 of 3 databases/)
  expect(document.body.textContent.split(reason)).toHaveLength(2)
  expect(document.body).toHaveTextContent('public.parse_input()')
  noClearance()
})

it('ignores a stale blocker summary on an incomplete saved plan', async () => {
  await show({
    cluster_settings: { ...gap, databases_required: 2 },
    blockers: { ...partial,
      reason: 'No blockers found. Unverified checks include cluster_settings.' },
  })
  expect(scope()).toHaveTextContent(/1 of 2 databases.*check the other database/i)
  expect(document.body).toHaveTextContent(/incomplete/i)
  noClearance()
})

it('does not turn a destination comparison into source coverage', async () => {
  const fetch = await show({ cluster_settings: pass }, async () => Response.json({
    ...base, method: 'pg_upgrade', target_database: 'clone', cluster_settings: gap,
  }))
  fireEvent.change(screen.getByRole('combobox', { name: /compare extensions/i }),
    { target: { value: 'clone' } })
  await screen.findByLabelText('Target version')
  expect(fetch.mock.calls[1][0]).toBe(endpoint + 'pg_upgrade&target_database=clone')
  expect(scope()).toHaveTextContent(/1 of 3 databases/)
  noClearance()
})

it('drops the prior scope while a different major loads', async () => {
  let finish
  const pending = new Promise(resolve => { finish = resolve })
  const fetch = await show({ source: { major: 17 }, cluster_settings: blocked }, () => pending)
  expect(scope()).toHaveTextContent(/block this upgrade/i)
  fireEvent.change(screen.getByLabelText('Target version'), { target: { value: '18' } })
  expect(fetch.mock.calls[1][0]).toBe(endpoint + 'pg_upgrade&target_major=18')
  expect(document.body).not.toHaveTextContent('escape_string_warning')
  await act(async () => finish(Response.json({
    ...base, method: 'pg_upgrade', source: { major: 17 }, target: { major: 18 },
  })))
  expect(await screen.findByLabelText('Target version')).toHaveValue('18')
  expect(document.body).toHaveTextContent('Nothing found that blocks it.')
  expect(document.body).not.toHaveTextContent(/settings across the server/i)
})

it.each(['logical', 'blue_green'])('keeps %s outside this pg_upgrade check', async method => {
  const fetch = await show({}, async () => Response.json({ ...base, method }))
  expect(scope()).toBeVisible()
  const picker = screen.getByRole('combobox', { name: 'Upgrade method' })
  fireEvent.change(picker, { target: { value: method } })
  expect(await screen.findByLabelText('Target version')).toHaveValue('19')
  expect(picker).toHaveValue(method)
  expect(fetch.mock.calls.map(([url]) => url)).toEqual([endpoint + 'pg_upgrade', endpoint + method])
  expect(document.body).toHaveTextContent('Nothing found that blocks it.')
  expect(document.body).not.toHaveTextContent(/settings across the server/i)
})
