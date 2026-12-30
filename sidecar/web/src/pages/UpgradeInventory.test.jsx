import { afterEach, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { renderRoute } from '../routeRender'

afterEach(() => vi.unstubAllGlobals())

const known = { state: 'known', items: [] }
const clean = {
  requested_database: 'shop', source: { major: 17 }, newest_major: 19, target: { major: 19 },
  method: 'pg_upgrade', provider: 'self-managed',
  cluster_settings: {
    status: 'pass', reason: 'All defaults checked.', incomplete: false, defaults_complete: true,
    databases_required: 1, databases_checked_for_routines: 1, total: 0, rows: [],
  },
  settings: { status: 'pass' }, blockers: known,
  extension_path: known, slot_plan: known, collation_reindex: known,
  pg19_objects: {
    id: 'pg19_objects', title: 'Objects that block PostgreSQL 19',
    database_state_checked: true, database_oid_checked: true, reason: 'No conflicting casts.',
    status: 'pass', total: 0, rows: [],
  },
  checklist: [{ step: 'resolve_blockers', order: 1, title: 'Resolve the blockers',
    owner: 'operator', detail: 'No blockers found.' }],
}
const conflict = {
  ...clean, target_database: 'copy',
  settings: { status: 'unknown', incomplete: true, reason: 'Check routine defaults.' },
  pg19_objects: {
    ...clean.pg19_objects, status: 'block', total: 1, totals: { database_oid: 1 },
    rows: [{ kind: 'database_oid', oid: '5', object: '"original_database"' }],
    reason: 'Review source database "original_database" at OID 5 before upgrading.',
  },
}
const fleet = [{ name: 'shop' }, { name: 'copy' }, { name: 'other' }]
const unavailable = { inventoryError: 'Fleet read failed' }
const compare = { name: /compare extensions/i }
const retry = { name: 'Retry' }
const fleetButton = { name: /(?:refresh|retry).*(?:inventory|database list)/i }
const standalone = { name: /without (?:a )?comparison/i }
const source = '/api/v1/databases/shop/upgrade-brief?method=pg_upgrade'
const other = '/api/v1/databases/other/upgrade-brief?method=pg_upgrade'
const pinned = source + '&target_major=19'
const compared = pinned + '&target_database=copy'

function routed(fields) {
  const route = '/advanced/upgrade'
  return renderRoute(route, {
    route, database: 'shop', databaseInventory: fleet, ...fields,
  }).node
}

async function openComparison() {
  const request = vi.fn()
    .mockResolvedValueOnce(Response.json(clean))
    .mockResolvedValueOnce(Response.json({ ...clean, target: { major: 18 } }))
    .mockResolvedValueOnce(Response.json(clean))
    .mockResolvedValueOnce(Response.json(conflict))
    .mockRejectedValueOnce(new Error('Brief interrupted'))
  vi.stubGlobal('fetch', request)
  const refetchFleet = vi.fn()
  const { rerender } = render(routed({ refetchFleet }))
  const version = await screen.findByLabelText('Target version', {}, { timeout: 4000 })
  expect(version).toHaveValue('19')
  fireEvent.change(version, { target: { value: '18' } })
  const earlier = await screen.findByLabelText('Target version')
  expect(earlier).toHaveValue('18')
  fireEvent.change(earlier, { target: { value: '19' } })
  expect(await screen.findByLabelText('Target version')).toHaveValue('19')
  fireEvent.change(await screen.findByRole('combobox', compare), { target: { value: 'copy' } })
  fireEvent.click(await screen.findByRole('button', { name: 'Run a new check' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('Brief interrupted')
  expect(request.mock.calls.map(([url]) => url)).toEqual([
    source, source + '&target_major=18', pinned, compared, compared,
  ])
  return { request, refetchFleet, update: fields => rerender(routed({ refetchFleet, ...fields })) }
}

function expectRetained() {
  expect(screen.getByLabelText('Target version')).toHaveValue('19')
  expect(screen.getByRole('combobox', compare)).toHaveValue('copy')
  expect(document.body).toHaveTextContent(conflict.pg19_objects.reason)
  expect(document.body).toHaveTextContent('Brief interrupted')
  expect(document.body).not.toHaveTextContent(/no blockers|rehearse the upgrade/i)
  expect(screen.getByRole('button', retry)).toBeInTheDocument()
}

function expectRemoved() {
  expect(document.body).not.toHaveTextContent(/original_database|brief interrupted/i)
  expect(document.body).toHaveTextContent(/copy.*(?:removed|no longer|unavailable)/i)
  expect(screen.queryByRole('button', retry)).toBeNull()
  expect(screen.getByRole('button', standalone)).toBeEnabled()
}

it.each([
  ['another choice', [fleet[0], fleet[2]]],
  ['only the source', [fleet[0]]],
])('retires a removed comparison with %s left and preserves the chosen major',
  async (_, databaseInventory) => {
    const { request, update } = await openComparison()
    request.mockResolvedValueOnce(Response.json(clean))
    update({ databaseInventory })
    expectRemoved()
    expect(request).toHaveBeenCalledTimes(5)
    fireEvent.click(screen.getByRole('button', standalone))
    expect(await screen.findByLabelText('Target version')).toHaveValue('19')
    expect(request).toHaveBeenCalledTimes(6)
    expect(request.mock.calls[5][0]).toBe(pinned)
    if (databaseInventory.length > 1) {
      expect(screen.getByRole('combobox', compare)).toHaveValue('')
    } else {
      expect(screen.queryByRole('combobox', compare)).toBeNull()
    }
    expect(document.body).not.toHaveTextContent(/original_database|brief interrupted/i)
  })

it('drops a late response after removal even if the alias later returns', async () => {
  const { request, update } = await openComparison()
  let finish
  request.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
  fireEvent.click(screen.getByRole('button', retry))
  const signal = request.mock.calls[5][1].signal
  update({ databaseInventory: [fleet[0]] })
  expect(signal.aborted).toBe(true)
  expectRemoved()
  update({ databaseInventory: fleet })
  await act(async () => finish(Response.json(conflict)))
  expectRemoved()
  expect(request).toHaveBeenCalledTimes(6)
})

it.each([
  ['retained', fleet], ['missing', undefined], ['empty', []],
])('keeps the exact prior report on an inventory error with %s rows',
  async (_, databaseInventory) => {
    const { request, refetchFleet, update } = await openComparison()
    update({ ...unavailable, databaseInventory })
    expectRetained()
    expect(screen.getByRole('combobox', compare)).toBeDisabled()
    expect(screen.getByLabelText('Target version')).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Reset choices' })).toBeDisabled()
    expect(document.body).toHaveTextContent(/(?:database list|inventory).*(?:stale|unavailable)/i)
    fireEvent.click(screen.getByRole('button', fleetButton))
    expect(refetchFleet).toHaveBeenCalledTimes(1)
    expect(request).toHaveBeenCalledTimes(5)
    update({ databaseInventory: [fleet[1], fleet[0]] })
    expectRetained()
    expect(screen.getByRole('combobox', compare)).toBeEnabled()
    expect(screen.queryByRole('button', fleetButton)).toBeNull()
    request.mockResolvedValueOnce(Response.json({ ...clean, target_database: 'copy' }))
    fireEvent.click(screen.getByRole('button', retry))
    await screen.findByText(/the checks for shop found no blockers/i)
    expect(request.mock.calls[5][0]).toBe(compared)
    expect(document.body).not.toHaveTextContent(/original_database|brief interrupted/i)
  })

it('invalidates an unavailable comparison only when a successful refresh confirms removal',
  async () => {
    const { request, update } = await openComparison()
    update({ ...unavailable, databaseInventory: [fleet[0]] })
    expectRetained()
    update({ databaseInventory: [fleet[0]] })
    expectRemoved()
    expect(request).toHaveBeenCalledTimes(5)
  })

it('labels the previous comparison and closes it when the source disappears', async () => {
  const { request, update } = await openComparison()
  expect(screen.getByRole('alert')).toHaveTextContent(/compar\w* .*copy/i)
  update({ databaseInventory: [] })
  expect(screen.queryByRole('button', retry)).toBeNull()
  expect(screen.queryByLabelText('Target version')).toBeNull()
  expect(document.body).not.toHaveTextContent(/original_database|brief interrupted/i)
  expect(request).toHaveBeenCalledTimes(5)
})

it('waits for the first valid inventory before opening a selected source', async () => {
  const request = vi.fn().mockResolvedValueOnce(Response.json(clean))
  vi.stubGlobal('fetch', request)
  const refetchFleet = vi.fn()
  const { rerender } = render(routed({ ...unavailable, refetchFleet }))
  fireEvent.click(await screen.findByRole('button', fleetButton))
  expect(refetchFleet).toHaveBeenCalledTimes(1)
  expect(request).not.toHaveBeenCalled()
  rerender(routed({ refetchFleet }))
  expect(await screen.findByLabelText('Target version')).toHaveValue('19')
  expect(request).toHaveBeenCalledTimes(1)
  expect(request.mock.calls[0][0]).toBe(source)
})

it('cannot open another source on the strength of stale inventory', async () => {
  const { request, update } = await openComparison()
  update({ ...unavailable, database: 'other' })
  expect(document.body).not.toHaveTextContent(/original_database|brief interrupted|shop/i)
  expect(screen.queryByLabelText('Target version')).toBeNull()
  expect(screen.getByRole('button', fleetButton)).toBeEnabled()
  expect(request).toHaveBeenCalledTimes(5)
  request.mockResolvedValueOnce(Response.json({ ...clean, requested_database: 'other' }))
  update({ database: 'other' })
  expect(await screen.findByRole('combobox', compare)).toHaveValue('')
  expect(request.mock.calls[5][0]).toBe(other)
  expect(document.body).not.toHaveTextContent(/original_database|brief interrupted/i)
})

it('forgets removed comparison state when changing the source', async () => {
  const { request, update } = await openComparison()
  update({ databaseInventory: [fleet[0], fleet[2]] })
  expectRemoved()
  request.mockResolvedValueOnce(Response.json({ ...clean, requested_database: 'other' }))
  update({ database: 'other' })
  expect(await screen.findByRole('combobox', compare)).toHaveValue('')
  expect(request.mock.calls[5][0]).toBe(other)
  expect(screen.queryByRole('button', standalone)).toBeNull()
  expect(document.body).not.toHaveTextContent(/original_database|brief interrupted/i)
})

it('withholds clearance until a new brief confirms it after inventory recovery', async () => {
  let finish
  const pending = new Promise(resolve => { finish = resolve })
  const request = vi.fn().mockResolvedValueOnce(Response.json(clean))
    .mockImplementationOnce(() => pending)
  vi.stubGlobal('fetch', request)
  const { rerender } = render(routed({}))
  await screen.findByText(/the checks for shop found no blockers/i)
  rerender(routed(unavailable))
  expect(document.body).toHaveTextContent(/(?:database list|inventory).*(?:stale|unavailable)/i)
  expect(document.body).not.toHaveTextContent(/no blockers|rehearse the upgrade/i)
  expect(request).toHaveBeenCalledTimes(1)
  rerender(routed({}))
  expect(request).toHaveBeenCalledTimes(2)
  expect(request.mock.calls[1][0]).toBe(source)
  expect(document.body).not.toHaveTextContent(/no blockers|rehearse the upgrade/i)
  await act(async () => finish(Response.json(clean)))
  expect(document.body).toHaveTextContent(/the checks for shop found no blockers/i)
  expect(request).toHaveBeenCalledTimes(2)
})
