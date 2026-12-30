import { afterEach, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

afterEach(() => vi.unstubAllGlobals())

const clean = { state: 'known', items: [] }

async function report(settings, other = {}) {
  const brief = {
    requested_database: 'shop', newest_major: 19,
    source: { major: 18, version_num: 180007 }, target: { major: 19 },
    extension_path: clean, slot_plan: clean, collation_reindex: clean,
    blockers: clean, checklist: [], settings: { id: 'U6', ...settings }, ...other,
  }
  const fetch = vi.fn(async () => Response.json(brief))
  vi.stubGlobal('fetch', fetch)
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
  expect(await screen.findByLabelText('Target version')).toHaveValue('19')
  expect(fetch.mock.calls[0][0]).toBe('/api/v1/databases/shop/upgrade-brief?method=pg_upgrade')
}

it('shows a copied startup risk without calling it a confirmed blocker', async () => {
  await report({
    status: 'warn', reason: 'Copying this setting can prevent startup.', total: 1,
    rows: [{ name: 'io_workers', setting: '3', object: 'server',
      source: 'configuration file', change: 'Remove it before copying.' }],
  })
  expect(document.body).toHaveTextContent('io_workers')
  expect(document.body).toHaveTextContent('configuration file')
  expect(document.body).toHaveTextContent('Copying this setting can prevent startup.')
  expect(document.body).toHaveTextContent('Remove it before copying.')
  expect(screen.queryByText(/No specific objects/)).toBeNull()
  expect(screen.queryByText(/Blocks this upgrade/i)).toBeNull()
})

it('distinguishes a confirmed restore failure from missing file access', async () => {
  const reason = 'Stored settings can stop pg_upgrade during restore.'
  await report({
    status: 'block', reason, total: 51, sqlstate: '42501',
    rows: [{ source: 'routine', object: 'public.bad()', name: 'escape_string_warning',
      setting: 'on', change: 'Reset this routine default.' }],
  }, { blockers: { state: 'known', items: [{ check: 'U6', title: 'Settings', reason }] } })
  expect(document.body).toHaveTextContent(reason)
  expect(document.body).toHaveTextContent('public.bad()')
  expect(document.body).toHaveTextContent('escape_string_warning')
  expect(document.body).toHaveTextContent('Reset this routine default.')
  expect(document.body).toHaveTextContent(/1 of 51/)
  expect(document.body).toHaveTextContent(/permission/i)
  expect(screen.queryByText(/Nothing found/)).toBeNull()
})

it('requires a manual file check and confirmation of a managed target', async () => {
  await report({
    status: 'unknown', sqlstate: '42501', total: 0, rows: [],
    reason: 'Check the startup configuration manually.',
  }, { provider: 'rds', target_availability: 'Confirm that RDS offers PostgreSQL 19.' })
  expect(document.body).toHaveTextContent('Confirm that RDS offers PostgreSQL 19.')
  expect(document.body).toHaveTextContent('Check the startup configuration manually.')
  expect(document.body).toHaveTextContent(/permission/i)
  expect(screen.queryByText(/Nothing found/)).toBeNull()
  expect(screen.queryByText(/No specific objects/)).toBeNull()
})
