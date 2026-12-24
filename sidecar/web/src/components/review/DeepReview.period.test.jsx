import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { DeepReview } from './DeepReview'
import { formatTime } from '../../lib/time'

// The walkthrough asks over which period the slowdown was measured, and a
// shared permalink should name its database. No concurrent access tests: a
// pure render of one run.

const discovery = { query_id: '42', calls: 20, from: '2026-12-17T10:00:00Z',
  to: '2026-12-17T12:00:00Z' }

describe('DeepReview period and database', () => {
  it('labels the compared period with both times', () => {
    render(<DeepReview database="orders" run={{ run_id: 2, state: 'concluded', discovery }} />)
    const line = screen.getByText(/^Compared hours:/)
    expect(line).toHaveTextContent(
      `Compared hours: ${formatTime(discovery.from)} – ${formatTime(discovery.to)}`)
    expect(line).toHaveTextContent('prior hour, then recent hour')
  })

  it('names the database in the heading', () => {
    render(<DeepReview database="orders" run={{ run_id: 2, state: 'concluded' }} />)
    expect(screen.getByRole('heading', { name: 'Deep Review #2 · orders · Concluded' }))
      .toBeInTheDocument()
  })
})
