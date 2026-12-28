import { afterEach, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

afterEach(() => vi.unstubAllGlobals())

it('keeps the known local slot and missing subscriber check side by side', async () => {
  const clean = { state: 'known', items: [] }
  const result = {
    requested_database: 'shop', newest_major: 19,
    source: { major: 14, version_num: 140025 }, target: { major: 19 },
    extension_path: clean, collation_reindex: clean, checklist: [],
    settings: { id: 'U6', status: 'pass', total: 0, rows: [] },
    blockers: { state: 'known', items: [{
      check: 'U3', title: 'Logical replication', reason: 'These slots cannot be carried.',
    }] },
    slot_plan: {
      state: 'unknown', sqlstate: '42501', total: 51,
      reason: 'Could not check subscriptions in this database.',
      items: [{ kind: 'slot', name: 'orders_slot', plugin: 'pgoutput',
        consumer: 'orders', step: 'Drain the consumer first.' }],
    },
  }
  vi.stubGlobal('fetch', async () => Response.json(result))
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
  await screen.findByLabelText('Target version')
  expect(document.body).toHaveTextContent('These slots cannot be carried.')
  expect(document.body).toHaveTextContent('Could not check subscriptions in this database.')
  expect(document.body).toHaveTextContent(/permission/i)
  expect(document.body).toHaveTextContent('orders_slot')
  expect(document.body).toHaveTextContent('pgoutput')
  expect(document.body).toHaveTextContent(/1 of 51/)
  expect(screen.queryByText(/Nothing found/)).toBeNull()
})
