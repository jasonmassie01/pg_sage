import { afterEach, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

afterEach(() => vi.unstubAllGlobals())

const known = { state: 'known', items: [] }
const pass = {
  id: 'pg19_objects', title: 'Objects that block PostgreSQL 19', status: 'pass',
  reason: 'No conflicting casts or network keys in this database.', rows: [], total: 0,
}
const current = { ...pass, database_state_checked: true, database_oid_checked: true }
const base = {
  requested_database: 'shop', newest_major: 19, source: { major: 17 }, target: { major: 19 },
  method: 'pg_upgrade', provider: 'self-managed',
  cluster_settings: {
    status: 'pass', reason: 'All defaults checked.', incomplete: false, defaults_complete: true,
    databases_required: 1, databases_checked_for_routines: 1, total: 0, rows: [],
  },
  extension_path: known, slot_plan: known, collation_reindex: known,
  settings: { status: 'pass' }, blockers: known,
  checklist: [
    { step: 'resolve_blockers', order: 1, title: 'Resolve the blockers',
      owner: 'operator', detail: 'no blockers found' },
    { step: 'rehearsal', order: 5, title: 'Rehearse',
      owner: 'operator', detail: 'Measure downtime.' },
  ],
}
const button = { name: /run a new check/i }
const endpoint = '/api/v1/databases/shop/upgrade-brief?method='

async function show(fields, next) {
  const request = vi.fn().mockResolvedValueOnce(Response.json({ ...base, ...fields }))
  if (next) request.mockImplementationOnce(next)
  vi.stubGlobal('fetch', request)
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
  await screen.findByLabelText('Target version')
  return request
}

it.each([
  [14, undefined], [15, pass], [16, { ...pass, database_state_checked: false }],
  [17, { ...pass, database_state_checked: 'true' }],
  [18, { ...pass, database_state_checked: null, reason:
    'No conflicts in database connection states in shared catalogs.' }],
])('qualifies the old PG%i pass until database states are checked', async (major, pg19_objects) => {
  const request = await show({ source: { major }, pg19_objects })
  expect(screen.getByRole('button', button)).toBeEnabled()
  expect(document.body).toHaveTextContent(/database connection states/i)
  expect(document.body).toHaveTextContent(/earlier checks for shop found no blockers/i)
  expect(document.body).not.toHaveTextContent(/the checks for shop found no blockers/i)
  expect(document.body).not.toHaveTextContent(/rehearse the upgrade on a full copy/i)
  expect(document.body).toHaveTextContent('Measure downtime.')
  expect(request).toHaveBeenCalledTimes(1)
})

it('rechecks the same database once and restores the current rehearsal step', async () => {
  let finish
  const pending = new Promise(resolve => { finish = resolve })
  const request = await show({}, () => pending)
  const run = screen.getByRole('button', button)
  fireEvent.click(run)
  expect(run).toBeDisabled()
  fireEvent.click(run)
  expect(request).toHaveBeenCalledTimes(2)
  const url = endpoint + 'pg_upgrade'
  expect(request.mock.calls.map(([path]) => path)).toEqual([url, url])
  await act(async () => finish(Response.json({ ...base, pg19_objects: current })))
  expect(screen.queryByRole('button', button)).toBeNull()
  expect(document.body).toHaveTextContent(/the checks for shop found no blockers/i)
  expect(document.body).toHaveTextContent(/rehearse the upgrade on a full copy/i)
  expect(document.body).not.toHaveTextContent(/earlier checks|incomplete/i)
})

it('keeps the warning when a repeated read still lacks evidence', async () => {
  const request = await show({ pg19_objects: pass }, async () => Response.json(base))
  fireEvent.click(screen.getByRole('button', button))
  await waitFor(() => expect(screen.getByRole('button', button)).toBeEnabled())
  expect(request).toHaveBeenCalledTimes(2)
  expect(document.body).not.toHaveTextContent(/rehearse the upgrade on a full copy/i)
  expect(document.body).toHaveTextContent(/database connection states/i)
})

it('exposes a failed retry without resurrecting the historical clearance', async () => {
  await show({}, async () => { throw new Error('Connection interrupted') })
  fireEvent.click(screen.getByRole('button', button))
  expect(await screen.findByRole('alert')).toHaveTextContent('Connection interrupted')
  expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled()
  expect(document.body).not.toHaveTextContent(/no blockers|rehearse the upgrade/i)
})

it('does not let a coverage flag overrule a failed read', async () => {
  const reason = 'Could not check database connection state.'
  await show({ pg19_objects: { ...current, reason } })
  expect(document.body).toHaveTextContent(reason)
  expect(document.body).not.toHaveTextContent(/no blockers|rehearse the upgrade/i)
})

it('retains a known blocker from a report without the new field', async () => {
  const reason = 'Custom casts conflict during restore.'
  await show({ pg19_objects: {
    ...pass, status: 'block', reason, rows: [{ kind: 'cast', object: 'uuid to bytea' }],
    total: 1, totals: { cast: 1 },
  } })
  expect(document.body).toHaveTextContent(reason)
  expect(document.body).toHaveTextContent('uuid to bytea')
  expect(document.body).not.toHaveTextContent(/no blockers|rehearse the upgrade/i)
})

it.each([
  { method: 'logical' }, { method: 'blue_green' }, { target: { major: 18 } },
  { source: { major: 13 } },
])('avoids a database-state warning outside the physical PG19 path %j', async fields => {
  if (fields.method || fields.target) {
    const request = await show({}, async () => Response.json({ ...base, ...fields }))
    expect(screen.getByRole('button', button)).toBeEnabled()
    const name = fields.method ? 'Upgrade method' : 'Target version'
    const value = fields.method ?? String(fields.target.major)
    fireEvent.change(screen.getByRole('combobox', { name }), { target: { value } })
    expect(await screen.findByLabelText('Target version')).toHaveValue(fields.method ? '19' : '18')
    const choice = fields.method ?? 'pg_upgrade&target_major=18'
    const expected = [endpoint + 'pg_upgrade', endpoint + choice]
    expect(request.mock.calls.map(([url]) => url)).toEqual(expected)
  } else {
    await show(fields)
  }
  expect(screen.queryByRole('button', button)).toBeNull()
  expect(document.body).not.toHaveTextContent(/database connection states|earlier checks/i)
})

const change = 'Copying max_locks_per_transaction unchanged can halve shared lock capacity.'
const file = { name: 'max_locks_per_transaction', source: 'configuration file', change }
const option = { ...file, source: 'command line', setting: '80' }

function expectLockSources() {
  expect(document.body.textContent.split(change)).toHaveLength(2)
  expect(document.body.textContent.split('Check shared lock capacity')).toHaveLength(2)
  expect(document.body).toHaveTextContent(/max_locks_per_transaction.*configuration file/)
  expect(document.body).toHaveTextContent(/max_locks_per_transaction = 80.*command line/)
}

it('keeps both lock sources and a single copy of their shared warning', async () => {
  await show({ pg19_objects: current,
    settings: { status: 'warn', rows: [file, option], total: 2, reason: change } })
  expectLockSources()
  expect(document.body).not.toHaveTextContent(/startup risk|blocks restore/i)
  expect(screen.queryByRole('button', button)).toBeNull()
})

it('keeps the missing read after a lock warning in a longer summary', async () => {
  const gap = 'Could not check routine defaults.'
  await show({ pg19_objects: current, settings: {
    status: 'warn', incomplete: true, rows: [option, file], total: 2, reason: change + ' ' + gap,
  } })
  expectLockSources()
  expect(document.body.textContent.split(gap)).toHaveLength(2)
  expect(document.body).not.toHaveTextContent(/no blockers|rehearse the upgrade/i)
})

it('keeps all sources and independent advice when the same warning appears in U6', async () => {
  const reason = 'Stored settings can stop restore. ' + change
  const other = { name: 'escape_string_warning', source: 'routine', object: 'public.f()',
    change: 'Reset this routine default.' }
  await show({
    pg19_objects: current,
    blockers: { ...known, items: [{ check: 'U6', title: 'Settings', reason }] },
    settings: { status: 'block', rows: [option, other, file], total: 3, reason },
  })
  expectLockSources()
  expect(document.body.textContent.split('Stored settings can stop restore.')).toHaveLength(2)
  expect(document.body).toHaveTextContent(/public\.f\(\).*Blocks restore.*Reset this routine/)
  expect(document.body).not.toHaveTextContent(/no blockers|rehearse the upgrade/i)
})
