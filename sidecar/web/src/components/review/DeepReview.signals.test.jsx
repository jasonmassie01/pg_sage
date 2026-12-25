import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { DeepReview } from './DeepReview'

// The index-retirement and vacuum-debt checks render as their own expandable
// signals. The RC8 walkthrough saw "index retirement · unknown" and "vacuum
// debt · unknown" twice: once as the signal and again in the stage list.
// No concurrent access tests: a pure render of one run.

const signal = (name, state) => ({ name, state: 'partial', reason: state,
  output: { topic: name, state, source: 'indexes.json', values: {} } })

function view(stages) {
  const { container } = render(<DeepReview database="orders"
    run={{ run_id: 2, state: 'concluded', stages }} />)
  return container
}

describe('Deep Review signal stages', () => {
  it('lists each signal once, as its own details, not again as a stage', () => {
    const container = view([{ name: 'discovery', state: 'done' },
      signal('index_retirement', 'unknown'), signal('vacuum_debt', 'unknown')])
    expect(container.textContent.match(/index retirement/g)).toHaveLength(1)
    expect(container.textContent.match(/vacuum debt/g)).toHaveLength(1)
    expect(screen.getByText('index retirement · unknown').tagName).toBe('SUMMARY')
    expect(screen.getByText('vacuum debt · unknown').tagName).toBe('SUMMARY')
    expect(screen.getByText('discovery · done')).toBeInTheDocument()
  })

  it('keeps a signal stage that has no signal output in the stage list', () => {
    const container = view([{ name: 'index_retirement', state: 'failed',
      reason: 'inspect indexes.json: bad json' }])
    expect(screen.getByText(/index retirement · failed/)).toBeInTheDocument()
    expect(container.querySelector('summary')).toBeNull()
  })
})
