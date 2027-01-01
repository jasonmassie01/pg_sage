import { afterEach, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

afterEach(() => vi.unstubAllGlobals())

it('shows unproven text membership and materialized values as operator review', async () => {
  const known = { state: 'known', items: [] }
  const brief = {
    requested_database: 'shop', newest_major: 19,
    source: { major: 18 }, target: { major: 19 },
    settings: { status: 'pass' }, extension_path: known, slot_plan: known,
    blockers: { ...known, state: 'unknown', unknown_checks: ['U5'] },
    collation_reindex: {
      state: 'unknown', reason: 'Check these expressions on a copy.', total: 0, items: [],
      review_total: 51,
      review: [
        { name: 'public.predicate_text', kind: 'partial index',
          reason: 'Compare index membership against a heap scan.' },
        { name: 'public.phonetic', kind: 'materialized view',
          reason: 'Compare stored rows with the defining query.' },
      ],
    },
    checklist: [{ order: 3, step: 'reindex_plan', owner: 'operator',
      title: 'Verify text results', detail: 'Check the source definitions.' }],
  }
  vi.stubGlobal('fetch', async () => Response.json(brief))
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
  await screen.findByLabelText('Target version')
  expect(document.body).toHaveTextContent('public.predicate_text')
  expect(document.body).toHaveTextContent(/partial index/i)
  expect(document.body).toHaveTextContent('Compare index membership against a heap scan.')
  expect(document.body).toHaveTextContent('public.phonetic')
  expect(document.body).toHaveTextContent(/materialized view/i)
  expect(document.body).toHaveTextContent('Compare stored rows with the defining query.')
  expect(document.body).toHaveTextContent(/2 of 51/)
  expect(document.body).toHaveTextContent(/Verify text results.*You/)
  expect(document.body).not.toHaveTextContent(/No specific objects|Nothing found that blocks/i)
})
