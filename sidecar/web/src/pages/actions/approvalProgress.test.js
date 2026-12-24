import { describe, expect, it } from 'vitest'
import { approvalOutcomeMessage, allowAlwaysOutcomeMessage } from './approvalOutcome'

const working = {
  id: 42, queue_id: 42, database: 'orders', status: 'executing',
  execution_started: true, ok: true, label: 'Working',
}

describe('background approval', () => {
  it('identifies exactly where to follow a delayed change', () => {
    const result = approvalOutcomeMessage(202, working)
    expect(result.ok).toBe(true)
    for (const part of ['42', 'orders', 'Changes', 'In progress', 'History', 'pending']) {
      expect(result.text).toContain(part)
    }
    expect(result.text).not.toMatch(/and executed|verified|failed/)
  })

  it('keeps autonomy and the outcome of this particular run separate', () => {
    const result = allowAlwaysOutcomeMessage(202, { ...working, allow_always: true })
    expect(result.ok).toBe(true)
    expect(result.text).toMatch(/42.*orders.*In progress.*pending/i)
    expect(result.text).not.toMatch(/and executed|verified/)
  })

  it.each([null, {}, { ...working, id: 43 }, { ...working, database: ' ' },
    { ...working, id: -1, queue_id: -1 }, { ...working, ok: false },
    { ...working, executed: true }, { ...working, status: 'failed' }])(
    'treats missing and inconsistent 202 receipts as unknown', payload => {
      const result = approvalOutcomeMessage(202, payload)
      expect(result.ok).toBe(false)
      expect(result.text).toMatch(/unconfirmed.*History/i)
      expect(result.text).not.toContain('approved and executed')
    })

  it('preserves a reconciliation warning even with a 202', () => {
    const result = approvalOutcomeMessage(202, { ...working, status: 'indeterminate' })
    expect(result.ok).toBe(false)
    expect(result.text).toContain('may have run')
  })
})
