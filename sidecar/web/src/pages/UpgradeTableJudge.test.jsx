import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import { verified19 } from './upgradeEvidence.fixture'

const known = { state: 'known', items: [] }
const clear = 'no blockers found'
const assurance = /no blockers found|nothing found that blocks it|found no blockers/i
const title = 'Tables without a primary key or replica identity'
const reason = 'Logical replication needs a row identity on two tables.'
const blocked = 'U1 ' + title + ' (2)'
const blocker = { check: 'U1', title, reason, total: 2 }
const problems = { state: 'known', items: [blocker], summary: '1 blocker' }
const gap = {
  state: 'unknown', items: [], unknown_checks: ['U1'], summary: 'Checks incomplete',
  reason: 'Verify U1 ' + title + ' before upgrading.',
}
const north = { table: 'north.invoices', replica_identity: 'default' }
const south = { table: 'south.invoices', replica_identity: 'nothing' }
const stamp = '2026-11-23T19:23:03Z'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

function report(blockers, detail) {
  return {
    requested_database: 'sales', database: 'sales', method: 'logical',
    source: { major: 17, version_num: 170004 }, target: { major: 19 }, newest_major: 19,
    stored: true, brief_id: 82, stored_at: stamp, built_at: stamp,
    blockers, extension_path: known, slot_plan: known, collation_reindex: known,
    checklist: [{
      order: 1, step: 'resolve_blockers', title: 'Resolve the blockers', owner: 'operator', detail,
    }],
  }
}

function pair(second) {
  return {
    ...report(problems, blocked),
    replica_identity: { id: 'U1', title, status: 'block', total: 2, reason, rows: [north, second] },
  }
}

// Use the real request and selection hooks. Only the two HTTP responses are synthetic.
async function selectLogical(result) {
  const url = '/api/v1/databases/sales/upgrade-brief?method='
  const first = { ...verified19, ...report(known, clear), method: 'pg_upgrade', brief_id: 81 }
  const read = vi.fn(async path => Response.json(path === url + 'logical' ? result : first))
  vi.stubGlobal('fetch', read)
  render(<UpgradePage database="sales" databases={[{ name: 'sales' }]} />)
  await screen.findByRole('heading', { name: 'Steps' })
  expect(document.body).toHaveTextContent(/revision 81/i)
  expect(document.body).toHaveTextContent('The checks for sales found no blockers.')
  expect(document.body).toHaveTextContent('Rehearse the upgrade on a full copy.')
  const method = screen.getByRole('combobox', { name: /upgrade method/i })
  fireEvent.change(method, { target: { value: 'logical' } })
  await screen.findByText(/^(Retry|Steps)$/i)
  expect(read.mock.calls.map(([path]) => path)).toEqual([url + 'pg_upgrade', url + 'logical'])
  expect(document.body).not.toHaveTextContent(/revision 81/i)
}

function refused() {
  expect(screen.getByRole('alert')).toHaveTextContent(/table/i)
  expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled()
  expect(document.body).not.toHaveTextContent(/revision 82|north\.invoices/i)
  expect(document.body).not.toHaveTextContent(assurance)
}

it('J01 keeps the same table name in two different schemas', async () => {
  await selectLogical(pair(south))
  const items = screen.getAllByRole('listitem').map(item => item.textContent)
  const first = items.find(text => text.includes(north.table))
  const second = items.find(text => text.includes(south.table))
  expect(first).toMatch(/default.*no usable primary key/i)
  expect(first).not.toMatch(/nothing|disabled/i)
  expect(second).toMatch(/nothing.*disabled/i)
  expect(second).not.toMatch(/primary key/i)
  expect(document.body).toHaveTextContent(/revision 82/i)
  expect(document.body).not.toHaveTextContent(assurance)
})

it('J02 refuses two different identity modes for the same table in one observation', async () => {
  await selectLogical(pair({ ...south, table: north.table }))
  refused()
})

it('J03 refuses a repeated row standing in for the second affected table', async () => {
  await selectLogical(pair({ ...north }))
  refused()
})

it('J04 keeps a coherent older incomplete plan without inventing table names', async () => {
  await selectLogical(report(gap, gap.reason))
  expect(document.body).toHaveTextContent(gap.reason)
  expect(document.body).toHaveTextContent(/revision 82/i)
  expect(document.body).not.toHaveTextContent(assurance)
  expect(document.body).not.toHaveTextContent(/invoices/)
})

it('J05 never clears an unread legacy U1 in the first step', async () => {
  await selectLogical(report(gap, clear))
  expect(document.body).not.toHaveTextContent(assurance)
  expect(document.body).toHaveTextContent(/retry|verify U1|not checked: U1/i)
})

it('J06 never clears a confirmed legacy U1 blocker in the first step', async () => {
  await selectLogical(report(problems, clear))
  expect(document.body).not.toHaveTextContent(assurance)
  expect(document.body).toHaveTextContent(/retry|row identity on two tables/i)
})

it('J07 refuses a pass while the first step still lists U1 for two tables', async () => {
  const passed = 'No replica identity issue found on the tables checked.'
  await selectLogical({
    ...report({ ...known, summary: clear }, blocked),
    replica_identity: { id: 'U1', title, status: 'pass', reason: passed, rows: [], total: 0 },
  })
  expect(document.body).not.toHaveTextContent(assurance)
  expect(document.body).not.toHaveTextContent(passed)
  expect(document.body).toHaveTextContent(/retry|verify U1|not checked: U1/i)
})
