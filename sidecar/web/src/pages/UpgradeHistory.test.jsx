import { afterEach, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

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
    { step: 'rehearsal', order: 5, title: 'Rehearse', owner: 'operator', detail: 'Time the copy.' },
  ],
}
const check = 'pg19_objects'
const title = 'Objects that block PostgreSQL 19'
const current = {
  id: check, title, database_state_checked: true, database_oid_checked: true,
  status: 'pass', total: 0, rows: [], reason: 'No conflicting casts or network keys.',
}
const casts = {
  ...current, database_oid_checked: undefined,
  status: 'block', rows: [{ kind: 'cast', object: 'uuid to bytea' }],
  total: 1, totals: { cast: 1 }, reason: 'Check custom casts before restore.',
}
const databases = [{ name: 'shop' }, { name: 'copy' }, { name: 'other' }]
const recheck = { name: 'Run a new check' }
const retry = { name: 'Retry' }
const compare = { name: /compare extensions/i }

function oidConflict(object) {
  const reason = 'Have an operator review source database ' + object +
    ' because its OID 5 conflicts with postgres on the PostgreSQL 19 target, ' +
    'then rehearse pg_upgrade on a fresh copy.'
  return {
    ...current, status: 'block', rows: [{ kind: 'database_oid', oid: '5', object }],
    total: 1, totals: { database_oid: 1 }, reason,
  }
}

async function show(fields) {
  const request = vi.fn().mockResolvedValueOnce(Response.json({ ...base, ...fields }))
  vi.stubGlobal('fetch', request)
  const view = render(<UpgradePage database="shop" databases={databases} />)
  await screen.findByLabelText('Target version')
  return { request, view }
}

function earlier(error) {
  const alert = screen.getByRole('alert')
  expect(alert).toHaveTextContent(error)
  expect(alert).toHaveTextContent(/earlier|previous|out of date|historical/i)
  expect(screen.getByRole('button', retry)).toBeEnabled()
  expect(screen.getByRole('button', { name: 'Reset choices' })).toBeEnabled()
  expect(screen.queryByRole('button', recheck)).toBeNull()
  expect(document.body).not.toHaveTextContent(/no blockers|nothing found that blocks/i)
  expect(document.body).not.toHaveTextContent(/rehearse the upgrade|time the copy/i)
}

function expectCast() {
  expect(document.body.textContent.split(casts.reason)).toHaveLength(2)
  const region = screen.getByRole('region', { name: 'PostgreSQL 19 objects' })
  expect(within(region).getByRole('listitem')).toHaveTextContent('uuid to bytea')
}

it.each([
  '"archive_pg19_objects"', '"no blockers archive"', '"no conflicting data"',
  '"nothing found that blocks"', '"old\\"pg19_objects\\\\no blockers"',
])('keeps quoted source %s verbatim in both the operator action and sample', async object => {
  const conflict = oidConflict(object)
  const reason = casts.reason + ' ' + conflict.reason +
    ' Check casts and network keys in each database.'
  await show({ pg19_objects: { ...conflict, reason } })
  expect(document.body.textContent.split(conflict.reason)).toHaveLength(2)
  expect(document.body.textContent.split(casts.reason)).toHaveLength(2)
  const region = screen.getByRole('region', { name: 'PostgreSQL 19 objects' })
  expect(within(region).getByRole('listitem').textContent).toContain(object)
  expect(document.body).not.toHaveTextContent(/archive_PostgreSQL|review the affected objects/i)
})

it('filters an internal key in saved prose without changing a quoted database name', async () => {
  const action = oidConflict('"pg19_objects"').reason
  const reason = 'Verify pg19_objects. ' + action
  await show({ blockers: { ...known, items: [{ check, title, reason, total: 1 }] } })
  expect(document.body).toHaveTextContent('Verify PostgreSQL 19 objects.')
  expect(document.body.textContent.split(action)).toHaveLength(2)
  expect(document.body.textContent.split(check)).toHaveLength(2)
  expect(document.body).toHaveTextContent(/object check is incomplete/i)
})

it('retains a confirmed cast after a timed-out retry and replaces it on success', async () => {
  const { request } = await show({ pg19_objects: casts })
  request.mockImplementationOnce((_, { signal }) => new Promise((resolve, reject) => {
    signal.addEventListener('abort', () => reject(signal.reason), { once: true })
  }))
  vi.useFakeTimers()
  fireEvent.click(screen.getByRole('button', recheck))
  await act(async () => { await vi.advanceTimersByTimeAsync(30000) })
  vi.useRealTimers()
  earlier(/check did not finish/i)
  expectCast()
  request.mockResolvedValueOnce(Response.json({ ...base, pg19_objects: current }))
  fireEvent.click(screen.getByRole('button', retry))
  await screen.findByText(/the checks for shop found no blockers/i)
  expect(request).toHaveBeenCalledTimes(3)
  expect(request.mock.calls[2][0]).toBe(request.mock.calls[0][0])
  expect(screen.queryByRole('alert')).toBeNull()
  expect(document.body).not.toHaveTextContent(/uuid to bytea|custom casts|did not finish/i)
  expect(document.body).toHaveTextContent(/rehearse the upgrade on a full copy/i)
})

it('preserves an OID blocker and incomplete settings when a refresh fails twice', async () => {
  const conflict = oidConflict('"original_database"')
  const settings = { status: 'unknown', incomplete: true, rows: [], total: 0,
    reason: 'Could not read routine settings.' }
  const { request } = await show({ pg19_objects: conflict, settings })
  request.mockRejectedValueOnce(new Error('Connection interrupted'))
  request.mockResolvedValueOnce(Response.json({ error: 'Check stopped' }, { status: 503 }))
  fireEvent.click(screen.getByRole('button', recheck))
  await screen.findByRole('alert')
  earlier('Connection interrupted')
  fireEvent.click(screen.getByRole('button', retry))
  await screen.findByText(/Check stopped/)
  earlier('Check stopped (503)')
  expect(document.body).toHaveTextContent(settings.reason)
  expect(document.body.textContent.split(conflict.reason)).toHaveLength(2)
  const region = screen.getByRole('region', { name: 'PostgreSQL 19 objects' })
  expect(within(region).getByRole('listitem')).toHaveTextContent(/"original_database".*OID 5/)
  expect(request).toHaveBeenCalledTimes(3)
})

it.each(['source', 'major', 'comparison'])(
  'discards earlier evidence when a changed %s also fails', async change => {
    const { request, view } = await show({ pg19_objects: casts })
    request.mockRejectedValueOnce(new Error('First failure'))
    request.mockRejectedValueOnce(new Error('Other scope failed'))
    fireEvent.click(screen.getByRole('button', recheck))
    await screen.findByRole('alert')
    expectCast()
    let expected = '/api/v1/databases/shop/upgrade-brief'
    if (change === 'source') {
      view.rerender(<UpgradePage database="other" databases={databases} />)
      expected = '/api/v1/databases/other/upgrade-brief'
    } else if (change === 'major') {
      fireEvent.change(screen.getByLabelText('Target version'), { target: { value: '18' } })
      expected += '?target_major=18'
    } else {
      fireEvent.change(screen.getByRole('combobox', compare), { target: { value: 'copy' } })
      expected += '?target_major=19&target_database=copy'
    }
    expect(document.body).not.toHaveTextContent(/uuid to bytea|custom casts|first failure/i)
    expect(await screen.findByRole('alert')).toHaveTextContent('Other scope failed')
    expect(request.mock.calls[2][0]).toBe(expected)
    expect(document.body).not.toHaveTextContent(/uuid to bytea|custom casts|earlier|previous/i)
  })

it('drops prior observations on a mismatched successful response and a later error', async () => {
  const { request } = await show({ pg19_objects: casts })
  request.mockRejectedValueOnce(new Error('Refresh failed'))
  request.mockResolvedValueOnce(Response.json({
    ...base, target_database: 'other', pg19_objects: oidConflict('"wrong_member"'),
  }))
  request.mockRejectedValueOnce(new Error('Read interrupted'))
  fireEvent.click(screen.getByRole('button', recheck))
  await screen.findByRole('alert')
  expectCast()
  fireEvent.click(screen.getByRole('button', retry))
  await screen.findByText(/did not match/i)
  expect(document.body).not.toHaveTextContent(/wrong_member|uuid to bytea|custom casts/i)
  fireEvent.click(screen.getByRole('button', retry))
  await screen.findByText(/Read interrupted/i)
  expect(document.body).not.toHaveTextContent(/wrong_member|uuid to bytea|custom casts/i)
})

it('retains the exact comparison until the operator resets the selection', async () => {
  const { request } = await show({ pg19_objects: current })
  request.mockResolvedValueOnce(Response.json({ ...base, pg19_objects: casts,
    target_database: 'copy' }))
  request.mockRejectedValueOnce(new Error('Comparison interrupted'))
  request.mockResolvedValueOnce(Response.json({ ...base, pg19_objects: current }))
  fireEvent.change(screen.getByRole('combobox', compare), { target: { value: 'copy' } })
  fireEvent.click(await screen.findByRole('button', recheck))
  await screen.findByRole('alert')
  earlier('Comparison interrupted')
  expectCast()
  const baseURL = '/api/v1/databases/shop/upgrade-brief'
  const compared = baseURL + '?target_major=19&target_database=copy'
  expect(request.mock.calls[0][0]).toBe(baseURL)
  expect(request.mock.calls[1][0]).toBe(compared)
  expect(request.mock.calls[2][0]).toBe(compared)
  expect(screen.getByRole('combobox', compare)).toHaveValue('copy')
  fireEvent.click(screen.getByRole('button', { name: 'Reset choices' }))
  expect(await screen.findByRole('combobox', compare)).toHaveValue('')
  expect(request.mock.calls[3][0]).toBe('/api/v1/databases/shop/upgrade-brief')
  expect(document.body).not.toHaveTextContent(/uuid to bytea|custom casts|interrupted/i)
  expect(screen.queryByRole('alert')).toBeNull()
})

it('discards a late retry after switching comparisons', async () => {
  const { request } = await show({ pg19_objects: casts })
  let finish
  const pending = new Promise(resolve => { finish = resolve })
  request.mockRejectedValueOnce(new Error('Check interrupted'))
  request.mockImplementationOnce(() => pending)
  request.mockResolvedValueOnce(Response.json({
    ...base, target_database: 'copy', pg19_objects: current,
  }))
  fireEvent.click(screen.getByRole('button', recheck))
  await screen.findByRole('alert')
  expectCast()
  const button = screen.getByRole('button', retry)
  fireEvent.click(button)
  expect(button).toBeDisabled()
  fireEvent.click(button)
  expect(request).toHaveBeenCalledTimes(3)
  fireEvent.change(screen.getByRole('combobox', compare), { target: { value: 'copy' } })
  expect(await screen.findByRole('combobox', compare)).toHaveValue('copy')
  await act(async () => finish(Response.json({ ...base, pg19_objects: casts })))
  expect(request).toHaveBeenCalledTimes(4)
  expect(screen.queryByRole('alert')).toBeNull()
  expect(document.body).not.toHaveTextContent(/uuid to bytea|custom casts|interrupted/i)
  expect(document.body).toHaveTextContent(/the checks for shop found no blockers/i)
})
