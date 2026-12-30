import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import { verified19 } from './upgradeEvidence.fixture'

const known = { state: 'known', total: 0, items: [] }
const endpoint = '/api/v1/databases/shop/upgrade-brief?method=pg_upgrade'
const rehearsal = /rehearse the upgrade on a full copy/i
const clearance = /no (confirmed )?blockers|nothing found that blocks|upgrade is safe/i
const steps = [
  ['resolve_blockers', 'Resolve the blockers', 'no blockers found'],
  ['extension_path', 'Prepare extensions', 'No extensions beyond plpgsql.'],
  ['reindex_plan', 'Review sorting changes', 'No indexes to reindex.'],
  ['slot_plan', 'Review replication', 'No logical slots or subscriptions.'],
  ['rehearsal', 'Try the upgrade on a copy first',
    'Upgrade a copy and compare pg_column_compression on stored values.'],
  ['cutover', 'Cut over', 'Run pg_upgrade to PostgreSQL 19 in a window.'],
  ['post_upgrade', 'After the upgrade', 'Check statistics after the upgrade.'],
].map(([step, title, detail], i) => ({
  step, title, detail, order: i + 1, owner: [2, 6].includes(i) ? 'pg_sage' : 'operator',
}))
const brief = {
  ...verified19,
  requested_database: 'shop', database: 'storefront', method: 'pg_upgrade',
  source: { major: 18, version_num: 180007 }, target: { major: 19 }, newest_major: 19,
  extension_path: known, slot_plan: known, collation_reindex: known,
  blockers: { ...known, summary: 'no blockers found' }, checklist: steps.slice(0, 1),
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

async function show(data, compare = false) {
  const request = vi.fn()
  if (compare) request.mockResolvedValueOnce(Response.json(brief))
  request.mockResolvedValueOnce(Response.json(data))
  vi.stubGlobal('fetch', request)
  await act(async () => {
    render(<UpgradePage database="shop" databases={[{ name: 'shop' }, { name: 'peer19' }]} />)
  })
  if (compare) {
    const peer = screen.getByLabelText(/compare extensions/i)
    await act(async () => { fireEvent.change(peer, { target: { value: 'peer19' } }) })
  }
  const urls = compare ? [endpoint, endpoint + '&target_database=peer19'] : [endpoint]
  expect(request.mock.calls.map(([url]) => url)).toEqual(urls)
  // Both rejection and a rendered, unresolved report are safe. Loading is not a verdict.
  expect(screen.queryByRole('alert') || screen.queryByLabelText('Target version')).toBeTruthy()
}

function expectClear() {
  expect(document.body).toHaveTextContent(/checks for shop found no blockers/i)
  expect(document.body).toHaveTextContent(rehearsal)
}

function expectWithheld() {
  expect(document.body).not.toHaveTextContent(clearance)
  expect(document.body).not.toHaveTextContent(rehearsal)
}

function warning(titled, source, object) {
  const row = {
    name: 'escape_string_warning', setting: 'on', source, object,
    change: 'removed in PostgreSQL 19. Reset the setting even when its value is on.',
  }
  const settings = {
    id: 'U6', status: 'warn', total: 1, rows: [row], reason: 'Review settings before copying.',
    ...(titled ? { title: 'Settings to check on PostgreSQL 19' } : {}),
  }
  return { ...brief, settings, checklist: titled ? brief.checklist : steps }
}

for (const [label, titled] of [['titled one-step', true], ['untitled seven-step', false]]) {
  it(`allows a startup warning in a ${label} live brief`, async () => {
    await show(warning(titled, 'command line', 'server'))
    expectClear()
  })

  it(`withholds clearance when a ${label} U6 warning hides a stored default`, async () => {
    await show(warning(titled, 'database', 'storefront'))
    expectWithheld()
  })
}

function comparison(items) {
  return {
    ...brief, target_database: 'peer19', extension_path: { state: 'known', total: 1, items },
  }
}

it('clears a complete U2 comparison with one compatible extension', async () => {
  await show(comparison([{
    extension: 'hstore', installed_version: '1.8', target_versions: ['1.8'],
    path: 'Member lists 1.8.', blocker: false,
  }]), true)
  expect(document.body).toHaveTextContent('hstore')
  expectClear()
})

it('withholds clearance when a known U2 comparison omits its only extension', async () => {
  await show(comparison([]), true)
  expectWithheld()
})
