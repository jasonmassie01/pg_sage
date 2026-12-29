import { afterEach, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

afterEach(() => vi.unstubAllGlobals())

const clear = { state: 'known', items: [] }

function show(changes) {
  const brief = {
    requested_database: 'shop', newest_major: 19, source: { major: 14 }, target: { major: 16 },
    blockers: clear, extension_path: clear, slot_plan: clear, collation_reindex: clear,
    settings: { status: 'pass' }, ...changes,
  }
  vi.stubGlobal('fetch', async () => Response.json(brief))
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }, { name: 'member' }]} />)
  return screen.findByLabelText('Target version')
}

it('keeps startup warnings visible for selected targets below 19', async () => {
  await show({
    settings: {
      status: 'warn', total: 1, reason: 'Check startup settings.',
      rows: [{ name: 'stats_temp_directory', source: 'configuration file',
        change: 'Remove from the transferred file.' }],
    },
  })
  expect(document.body).toHaveTextContent('stats_temp_directory')
  expect(document.body).toHaveTextContent('Remove from the transferred file.')
  expect(document.body).toHaveTextContent(/startup risk/i)
  expect(document.body).not.toHaveTextContent(/blocks restore|nothing found|no specific objects/i)
})

it('shows named version drift even when the rebuild list is empty', async () => {
  await show({
    collation_reindex: {
      ...clear, total: 0, drift_total: 7,
      drift: [{ kind: 'collation', name: 'public.no_keys', recorded: '0.0', actual: '153.99' }],
    },
  })
  expect(document.body).toHaveTextContent('public.no_keys')
  expect(document.body).toHaveTextContent(/0\.0.*153\.99/)
  expect(document.body).toHaveTextContent('1 of 7')
  expect(document.body).not.toHaveTextContent(/no specific objects/i)
})

it('distinguishes a member comparison from actual deployment evidence', async () => {
  await show({
    blockers: { ...clear, state: 'unknown', unknown_checks: ['U2'] },
    extension_path: {
      state: 'known', reason: 'Comparison only. Verify the actual deployment.',
      items: [{ extension: 'pg_trgm', installed_version: '1.6', path: 'Member lists 1.6.' }],
    },
  })
  expect(document.body).toHaveTextContent('Comparison only. Verify the actual deployment.')
  expect(document.body).toHaveTextContent('pg_trgm')
  expect(document.body).not.toHaveTextContent(/Nothing found that blocks/i)
})
