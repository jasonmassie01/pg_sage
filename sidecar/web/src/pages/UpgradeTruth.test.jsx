import { afterEach, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

afterEach(() => vi.unstubAllGlobals())

const clean = { state: 'known', items: [] }
const base = {
  requested_database: 'shop',
  source: { major: 18, version_num: 180007 }, target: { major: 19 },
  newest_major: 19, community_major: 19,
  settings: { id: 'U6', status: 'pass', total: 0, rows: [] },
  blockers: { ...clean, summary: 'no blockers found' },
  extension_path: clean, slot_plan: clean, collation_reindex: clean,
  checklist: [{ step: 'resolve_blockers', order: 1, title: 'Resolve the blockers',
    owner: 'operator', detail: 'no blockers found' }],
}

function show(fields) {
  vi.stubGlobal('fetch', async () => Response.json({ ...base, ...fields }))
  render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
}

it('never echoes a stale all-clear from a partially verified stored checklist', async () => {
  show({
    settings: { status: 'unknown', sqlstate: '42501', total: 0, rows: [],
      reason: 'Verify the startup configuration manually.' },
    blockers: { ...clean, unknown_checks: ['U6'] },
    checklist: [{ ...base.checklist[0], detail: 'no blockers found; could not tell: U6' }],
  })
  await screen.findByLabelText('Target version')
  expect(document.body).toHaveTextContent('Verify the startup configuration manually.')
  expect(document.body).toHaveTextContent(/incomplete/i)
  expect(document.body).not.toHaveTextContent(/no blockers found|nothing found that blocks/i)
})

it('keeps a disabled subscriber distinct from a local slot and never advises activation',
  async () => {
    show({ slot_plan: { state: 'unknown', reason: 'Verify origin capacity.', total: 1,
      items: [{ kind: 'subscription', name: 'feed', enabled: false,
        consumer: 'this database', step: 'Check the replication origin.' }] } })
    await screen.findByLabelText('Target version')
    expect(document.body).toHaveTextContent(/feed.*disabled/i)
    expect(document.body).not.toHaveTextContent(/resume|repoint|no blockers found/i)
  })

it('shows the real reindex total and makes stored search values a separate job', async () => {
  show({ collation_reindex: { state: 'known', total: 51, stored_total: 1,
    items: [{ index: 'public.first_fts', reason: 'PostgreSQL 19 text classification' }],
    stored: [{ column: 'public.docs.derived',
      reason: 'Recompute and verify against its original expression.' }] } })
  await screen.findByLabelText('Target version')
  expect(document.body).toHaveTextContent(/1 of 51/)
  expect(document.body).toHaveTextContent('public.first_fts')
  expect(document.body).toHaveTextContent('public.docs.derived')
  expect(document.body).toHaveTextContent('Recompute and verify against its original expression.')
})

it('distinguishes a provider limit from the latest community release', async () => {
  show({ newest_major: 18, newest_offered_major: 18, target: { major: 18 }, provider: 'rds',
    checklist: [] })
  expect(await screen.findByText(/shop runs Postgres 18.7/)).toBeInTheDocument()
  expect(document.body).toHaveTextContent(/provider.*18/i)
  expect(document.body).toHaveTextContent(/community.*19/i)
  expect(document.body).not.toHaveTextContent(/runs the newest version that pg_sage knows/i)
  expect(screen.queryByLabelText('Target version')).toBeNull()
})
