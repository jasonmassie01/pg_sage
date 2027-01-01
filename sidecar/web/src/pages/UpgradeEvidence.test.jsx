import { afterEach, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'

afterEach(() => vi.unstubAllGlobals())

const known = { state: 'known', items: [] }
const osLimit = 'The source cannot report a change in the destination’s collation library.'

it('shows destination limits beside stored phonetics and avoids a stale extension all-clear',
  async () => {
    const brief = {
      requested_database: 'shop', newest_major: 19,
      source: { major: 18 }, target: { major: 19 },
      settings: { status: 'pass' }, blockers: { ...known, summary: 'no blockers found' },
      slot_plan: known,
      extension_path: { state: 'unknown', reason: 'The target comparison timed out.',
        items: [{ extension: 'vector', installed_version: '0.8.1', path: 'unknown' }] },
      collation_reindex: { ...known, reason: osLimit, stored_total: 1,
        stored: [{ column: 'public.people.phon', storage: 'generated',
          reason: 'Recompute stale values using the original expression.' }] },
      checklist: [{ order: 1, step: 'resolve_blockers', title: 'Resolve blockers',
        detail: 'no blockers found', owner: 'operator' }],
    }
    vi.stubGlobal('fetch', async () => Response.json(brief))
    render(<UpgradePage database="shop" databases={[{ name: 'shop' }]} />)
    await screen.findByLabelText('Target version')
    expect(document.body).toHaveTextContent(osLimit)
    expect(document.body).toHaveTextContent('public.people.phon')
    expect(document.body).toHaveTextContent('The target comparison timed out.')
    expect(document.body).not.toHaveTextContent(/no blockers found|nothing found that blocks/i)
  })
