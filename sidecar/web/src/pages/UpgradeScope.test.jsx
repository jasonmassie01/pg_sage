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

it('keeps qualified names intact and labels unavailable collation versions', async () => {
  const names = ['"sales east".terms', '"sales  east".terms', '"sales\neast".terms']
  const drift = names.map(name => ({ name, kind: 'collation', recorded: '2.7', actual: '' }))
  await show({ target: { major: 19 }, collation_reindex: { ...clear, drift, drift_total: 3 } })
  const region = screen.getByText('Changed collation versions').closest('section')
  const rows = Array.from(region.querySelectorAll('li'))
  expect(rows.map(item => item.querySelector('strong').textContent)).toEqual(names)
  for (const item of rows) {
    expect(item).toHaveClass('whitespace-pre-wrap')
    expect(item).toHaveTextContent('recorded 2.7')
    expect(item).toHaveTextContent('actual unavailable')
  }
})

it('preserves quoted names in the version comparison step', async () => {
  const detail = 'Compare "sales  east".terms with "sales east".terms.'
  await show({
    target: { major: 19 },
    checklist: [{ order: 1, step: 'reindex_plan', title: 'Inspect', owner: 'operator', detail }],
  })
  const text = screen.getByText('Inspect').closest('li').querySelector('p')
  expect(text.textContent).toBe(detail)
  expect(text).toHaveClass('whitespace-pre-wrap')
})
