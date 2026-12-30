import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

afterEach(() => vi.unstubAllGlobals())

const known = { state: 'known', items: [] }
const local = {
  requested_database: 'orders', source: { major: 18 }, target: { major: 19 },
  newest_major: 19, method: 'pg_upgrade', provider: 'self-managed',
  settings: { status: 'pass' }, checklist: [], slot_plan: known, extension_path: known,
  collation_reindex: known,
  blockers: { state: 'unknown', items: [], unknown_checks: ['cluster_settings'] },
  cluster_settings: {
    status: 'unknown', incomplete: true, databases_required: 4,
    databases_checked_for_routines: 1, defaults_complete: true, total: 0, rows: [],
  },
}

async function show(fields, next) {
  const request = vi.fn().mockResolvedValueOnce(Response.json({ ...local, ...fields }))
  if (next) request.mockResolvedValueOnce(Response.json({ ...local, ...next }))
  vi.stubGlobal('fetch', request)
  render(<UpgradePage database="orders" databases={[{ name: 'orders' }]} />)
  await screen.findByLabelText('Target version')
  return request
}

it('takes a missing routine survey to a read-only copy without making a live request', async () => {
  const request = await show({})
  const text = screen.getByText('Check an isolated copy')
  expect(text.tagName).toBe('SUMMARY')
  const disclosure = text.closest('details')
  expect(disclosure.open).toBe(false)
  fireEvent.click(text)
  expect(disclosure.open).toBe(true)
  expect(disclosure).toHaveTextContent('pg_sage upgrade-copy --help')
  expect(disclosure).toHaveTextContent(/read-only/i)
  expect(disclosure).toHaveTextContent(/unix socket/i)
  expect(disclosure).toHaveTextContent(/shared|other checks/i)
  expect(disclosure).not.toHaveTextContent(/--database orders|--stable-copy|safe to upgrade/i)
  expect(document.body).toHaveTextContent('1 of 4')
  expect(document.body).not.toHaveTextContent(/repeat the checks for orders in each database/i)
  expect(request).toHaveBeenCalledTimes(1)
})

it.each([
  { provider: 'rds' }, { provider: '' }, { provider: undefined },
  { source: { major: 13 } }, { method: 'logical' },
  { source: { major: 17 }, target: { major: 18 } },
])('omits local copy directions outside their scope %j', async fields => {
  if (fields.method || fields.target) {
    const request = await show({ source: fields.source ?? local.source }, fields)
    expect(screen.getByText('Check an isolated copy')).toBeVisible()
    const name = fields.method ? 'Upgrade method' : 'Target version'
    const value = fields.method ?? String(fields.target.major)
    fireEvent.change(screen.getByRole('combobox', { name }), { target: { value } })
    expect(await screen.findByLabelText('Target version')).toHaveValue(fields.method ? '19' : '18')
    const endpoint = '/api/v1/databases/orders/upgrade-brief?method='
    const choice = fields.method ?? 'pg_upgrade&target_major=18'
    const expected = [endpoint + 'pg_upgrade', endpoint + choice]
    expect(request.mock.calls.map(([url]) => url)).toEqual(expected)
  } else {
    await show(fields)
  }
  expect(document.body).not.toHaveTextContent('pg_sage upgrade-copy')
  expect(screen.queryByText('Check an isolated copy')).toBeNull()
})

it('states the shared lock capacity change once and retains the source', async () => {
  const reason = 'Copying this value can halve shared lock capacity.'
  const rows = [{ name: 'max_locks_per_transaction', source: 'configuration file', change: reason }]
  await show({ settings: { status: 'warn', rows, reason, total: 1 } })
  const item = screen.getByText('max_locks_per_transaction').closest('li')
  expect(item).toHaveTextContent('configuration file')
  expect(item).toHaveTextContent(reason)
  expect(document.body.textContent.split(reason)).toHaveLength(2)
})

it.each([14, 15, 16, 17, 18])('explains the rehearsal boundary for PostgreSQL %d', async major => {
  const request = await show({ source: { major } })
  const summary = screen.getByText('Check an isolated copy')
  fireEvent.click(summary)
  const details = summary.closest('details')
  expect(details).toHaveTextContent('--runbook')
  expect(details).toHaveTextContent(/shared settings/i)
  expect(details).toHaveTextContent(/text/i)
  expect(details).toHaveTextContent(/role defaults/i)
  expect(details).toHaveTextContent(/does not (run|start|perform) (an |the )?upgrade/i)
  expect(details).toHaveTextContent(/before (accepting )?(new )?writes/i)
  expect(details.querySelector('button, form, input')).toBeNull()
  expect(request).toHaveBeenCalledTimes(1)
})
