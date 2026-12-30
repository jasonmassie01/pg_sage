import { afterEach, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

afterEach(() => vi.unstubAllGlobals())

const known = { state: 'known', items: [] }
const name = 'max_locks_per_transaction'
const row = {
  name, source: 'configuration file', object: 'server', setting: '',
  change: 'Rehearse with your busiest transactions.',
}
const result = {
  requested_database: 'shop', newest_major: 19, source: { major: 18 },
  target: { major: 19 }, method: 'pg_upgrade', checklist: [], blockers: known,
  extension_path: known, slot_plan: known, collation_reindex: known,
}

async function show(rows, status = 'warn') {
  const settings = { status, rows, total: rows.length, reason: 'Review these settings.' }
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(Response.json({ ...result, settings })))
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
  await screen.findByLabelText('Target version')
}

it.each(['command line', 'configuration file'])('explains a %s capacity risk', async source => {
  await show([{ ...row, source }])
  const item = screen.getByText(name).closest('li')
  expect(item).toHaveTextContent(/lock capacity/i)
  expect(item).toHaveTextContent(row.change)
  expect(item).not.toHaveTextContent(/startup risk|blocks restore/i)
})

it('keeps capacity separate from confirmed restore and startup problems', async () => {
  await show([row, { ...row, name: 'io_workers' },
    { ...row, name: 'escape_string_warning', source: 'database' }], 'block')
  expect(screen.getByText(name).closest('li')).toHaveTextContent(/lock capacity/i)
  expect(screen.getByText('io_workers').closest('li')).toHaveTextContent('Startup risk')
  expect(screen.getByText('escape_string_warning').closest('li')).toHaveTextContent('Blocks restore')
})

it('does not infer capacity evidence from a partial name or an absent row', async () => {
  await show([{ ...row, name: name + '_old' }])
  expect(document.body).not.toHaveTextContent(/lock capacity/i)
  expect(document.body).toHaveTextContent('Startup risk')
})
