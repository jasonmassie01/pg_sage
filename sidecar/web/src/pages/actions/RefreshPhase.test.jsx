import { render, screen, fireEvent } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { RefreshPhase } from './RefreshPhase'
import { splitPhase } from './refreshItems'

describe('post-upgrade refresh', () => {
  const items = Array.from({ length: 120 }, (_, i) => ({
    ordinal: i + 1, action_type: 'analyze_table',
    proposed_sql: 'ANALYZE public.t' + i,
    runtime: { state: i < 115 ? 'kept' : 'skipped', state_reason: i < 115 ? '' : 'Replaced' },
  }))
  const plan = { origin: 'generator', created_by: 'pg_sage post_upgrade',
    origin_ref: 'post_upgrade:app:17', scope: { upgrade_targets: items } }

  it('shows exceptions and keeps all actual steps available', () => {
    const rows = list => list.map(s => <li key={s.ordinal}>{s.proposed_sql}</li>)
    render(<ul><RefreshPhase items={items} rows={rows} /></ul>)
    expect(screen.getByText(/115 of 120 refreshed/)).toBeTruthy()
    expect(screen.getByText(/5 not refreshed/)).toBeTruthy()
    expect(screen.queryByText('ANALYZE public.t0')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: /Review all 120/ }))
    expect(screen.getAllByText(/^ANALYZE /)).toHaveLength(120)
    expect(screen.getByText('ANALYZE public.t119')).toBeTruthy()
  })

  it('never groups a partial or non-upgrade plan', () => {
    expect(splitPhase(plan, items)).toBe(120)
    expect(splitPhase(plan, items.slice(1))).toBe(0)
    expect(splitPhase({ ...plan, origin: 'person' }, items)).toBe(0)
    expect(splitPhase(null, [])).toBe(0)
  })
})
