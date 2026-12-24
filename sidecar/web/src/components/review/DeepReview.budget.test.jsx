import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { DeepReview } from './DeepReview'

// The budget and deadline describe work still to do. The RC8 walkthrough
// showed "Remaining budget · 10 calls · deadline <two weeks out>" under a
// concluded, model-free investigation, which reads as an open job.
// No concurrent access tests: a pure render of one run.
const base = { run_id: 2, remaining_calls: 10, remaining_tokens: 100000,
  deadline: '2026-12-31T19:12:00Z', next_wake: '2026-12-17T20:00:00Z' }
const view = state => render(<DeepReview database="orders" run={{ ...base, state }} />)

describe('DeepReview budget line', () => {
  it.each(['concluded', 'failed', 'expired', 'cancelled', 'inconclusive'])(
    'hides the remaining budget and deadline of a %s run', state => {
      view(state)
      expect(screen.queryByText(/Remaining budget/)).toBeNull()
      expect(screen.queryByText(/deadline/)).toBeNull()
      expect(screen.queryByText(/next check/)).toBeNull()
    })

  it.each(['queued', 'investigating', 'waiting_observation', 'waiting_operator'])(
    'shows the remaining budget, next check and deadline of a %s run', state => {
      view(state)
      const line = screen.getByText(/Remaining budget/)
      expect(line).toHaveTextContent('10 calls')
      expect(line).toHaveTextContent('100000 tokens')
      expect(line).toHaveTextContent('next check')
      expect(line).toHaveTextContent('deadline')
    })
})

describe('DeepReview scheduled work', () => {
  const held = { owner: 'operator', task: 'inspect', run_id: '2', change: 'held',
    database: 'orders', heading: 'Check the lock recheck schedule', missing: 'No sample',
    detail: 'Inspect the scheduler and blockers.' }
  const queued = handoff => render(<DeepReview database="orders" role="operator"
    run={{ ...base, state: 'queued', handoff }} />)

  it('does not rebuild a retry promise from a raw wake after the receipt was refused', () => {
    queued(held)
    expect(screen.getByText(held.detail)).toBeVisible()
    const budget = screen.getByText(/Remaining budget/)
    expect(budget).toHaveTextContent('10 calls')
    expect(budget).toHaveTextContent('deadline')
    expect(budget).not.toHaveTextContent(/next check/)
  })

  it('shows an approved recheck time once with the work it belongs to', () => {
    queued({ ...held, owner: 'pg_sage', task: 'observe', heading: 'Wait for a lock check',
      detail: 'Any plan still needs approval.', check_at: base.next_wake,
      check_label: 'Recheck due' })
    const due = screen.getByText(/Recheck due/)
    expect(due).toHaveTextContent(/\d{2}:\d{2}/)
    expect(screen.getByText(/Remaining budget/)).not.toHaveTextContent(/next check/)
  })
})
