import { expect, it } from 'vitest'
import { render, screen } from '@testing-library/react'
import { executedColumns } from './ExecutedRow'
import { canRollBackRow, rollbackUnavailableReason } from './ledger'
import { reviewedTarget } from './rollbackReview'

const logged = { id: '9', ledger_key: 'log:9', database_name: 'pay', record_kind: 'executed',
  action_type: 'create_index', outcome: 'success', rollback_review: 'a'.repeat(64),
  rollback_sql: 'DROP INDEX x', sql_executed: 'CREATE INDEX x ON "real name" USING btree(i)' }

function record(row) {
  const columns = executedColumns([row]).filter(c => ['summary', 'outcome'].includes(c.key))
  return render(<div>{columns.map(c => <p key={c.key}>{c.render(row)}</p>)}</div>)
}

it('distinguishes execution from benefit and avoids guessing an object from SQL', () => {
  record({ ...logged, run_state: 'done', label: 'Done', result_state: 'checking',
    result_text: 'Measuring the effect.' })
  expect(screen.getByText('Done')).toBeInTheDocument()
  expect(screen.getByText('Measuring the effect.')).toBeInTheDocument()
  expect(document.body).not.toHaveTextContent(/btree|Success/)
})

it('gives a conflicting stop receipt precedence over labels', () => {
  record({ ...logged, record_kind: 'queued', status: 'blocked', run_state: 'done',
    label: 'Helped', result_text: 'Got faster.' })
  expect(document.body).toHaveTextContent('Outcome unknown')
  expect(document.body).not.toHaveTextContent(/Helped|Got faster/)
})

it.each([false, null, 'true', 0])('invalidates unsafe undo entitlement %j', value => {
  const row = { ...logged, undo_available: value, undo_reason: 'Ownership changed.' }
  expect(canRollBackRow(row)).toBe(false)
  expect(rollbackUnavailableReason(row)).toBe('Ownership changed.')
  expect(reviewedTarget(row, 'pay')).toBe('')
})

it('keeps independent scope and review proofs for supported undo', () => {
  const row = { ...logged, undo_available: true }
  expect(canRollBackRow(row)).toBe(true)
  expect(reviewedTarget(row, 'pay')).toBe('pay')
  expect(reviewedTarget(row, 'dev')).toBe('')
  expect(reviewedTarget({ ...row, rollback_review: '' }, 'pay')).toBe('')
})
