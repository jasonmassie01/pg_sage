import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { ExecutedDetail, executedColumns } from './ExecutedRow'
import { canRollBackRow } from './ledger'

// Queue shape from buildQueuedActionLedgerMap. Deliberately include stale SQL,
// a very large exact finding ID and a safe proposal risk. These are receipts.
const finding = '9007199254740993'
const earlier = `This step did not run. Reconcile the earlier attempt for finding ${finding}, `
  + 'then cancel this plan.'
const interrupted = 'This step may have run. Reconcile the current attempt, then cancel this plan.'
const ran = 'This step ran without a recorded result. Reconcile the current attempt, '
  + 'then cancel this plan.'

function row(status, reason, extra = {}) {
  return {
    id: '14', database_name: 'orders', record_kind: 'queued', ledger_key: 'queue:14',
    finding_id: finding, status, outcome: status, rollback_reason: reason,
    action_type: 'create_index', action_risk: 'safe', sql_executed: 'CREATE INDEX i ON t (a)',
    rollback_sql: 'DROP INDEX i', attempt_count: status === 'blocked' ? 0 : 1,
    verification_status: status === 'blocked' ? 'not_started' : status,
    ...extra,
  }
}

function summary(r) {
  const cols = executedColumns([r, { attempts: 2 }])
  render(<div>{['summary', 'outcome', 'attempts', 'verification_status', 'action_risk']
    .map(key => <div key={key} data-testid={key}>{cols.find(c => c.key === key).render(r)}</div>)}
  </div>)
}

function detail(r) {
  return <ExecutedDetail row={r} database="orders" cases={[]} canRollback onRollback={vi.fn()} />
}

function noAction() {
  expect(screen.queryByTestId('rollback-action-button')).toBeNull()
  expect(screen.queryByText(/SQL Executed|Rollback SQL|DROP INDEX|CREATE INDEX/)).toBeNull()
  expect(screen.queryByRole('button')).toBeNull()
}

describe('History for closed queue items', () => {
  it.each([
    ['blocked', earlier, 'Blocked', 'This step did not run', '0', 'Not started'],
    ['indeterminate', interrupted, 'Outcome unknown', 'may have run', '1', 'Unconfirmed'],
    ['executed_but_unrecorded', ran, 'Ran without a record', 'change ran', '1', 'Record missing'],
  ])('explains %s without execution controls', (status, why, label, text, n, check) => {
    const q = row(status, why)
    summary(q)
    expect(screen.getByTestId('outcome')).toHaveTextContent(label)
    expect(screen.getByTestId('summary')).toHaveTextContent(text)
    expect(screen.getByTestId('attempts').textContent).toBe(n)
    expect(screen.getByTestId('verification_status').textContent).toBe(check)
    expect(screen.queryByText(/safe|success|verified|approved/i)).toBeNull()
    expect(canRollBackRow(q)).toBe(false)
    render(detail(q))
    expect(screen.getByText(why)).toBeVisible()
    expect(screen.getByText('Change #14')).toBeVisible()
    expect(screen.getByText(`Issue #${finding}`)).toBeVisible()
    expect(screen.getByText(/do not retry/i)).toBeVisible()
    expect(screen.getByRole('link', { name: 'View issues for this database' })).toHaveAttribute(
      'href', '#/cases?database=orders')
    noAction()
  })

  it.each([undefined, '', null, 7, {}, 'raw provider text', earlier.replace(finding, '8')])(
    'keeps an unverified block generic (%j)', reason => {
      const q = row('blocked', reason)
      summary(q)
      render(detail(q))
      expect(screen.getByText('Blocked')).toBeVisible()
      expect(screen.getByText(/check the approval and current database/i)).toBeVisible()
      expect(screen.queryByText(/earlier attempt|raw provider|did not run/i)).toBeNull()
      noAction()
    })

  it.each(['0', '01', 0, -1, 9007199254740992, '9223372036854775808', {}])(
    'does not attribute a prior refusal to an invalid finding (%j)', id => {
      const q = row('blocked', earlier.replace(finding, String(id)), { finding_id: id })
      render(detail(q))
      expect(screen.queryByText(/earlier attempt|did not run|Issue #/i)).toBeNull()
      noAction()
    })

  it.each([
    { status: 'approved' }, { outcome: 'success' }, { verification_status: 'verified' },
    { verification_outcome: { verdict: 'improved' } }, { attempt_count: 2 },
  ])('falls back to uncertainty when fields conflict (%j)', fields => {
    const q = row('blocked', earlier, fields)
    summary(q)
    render(detail(q))
    expect(screen.getByTestId('outcome')).toHaveTextContent('Outcome unknown')
    expect(screen.queryByText(/did not run|improved|success|verified|approved/i)).toBeNull()
    noAction()
  })

  it.each([
    { id: '' }, { id: -1 }, { id: 9007199254740992 }, { ledger_key: 'log:14' },
    { ledger_key: 'queue:15' }, { attempt_count: null }, { attempt_count: -1 },
    { status: undefined }, { outcome: null }, { verification_status: '' },
  ])('does not infer a specific plan refusal from incomplete identity (%j)', fields => {
    const q = row('blocked', earlier, fields)
    summary(q)
    render(detail(q))
    expect(screen.queryByText(/did not run|earlier attempt|cancel this plan|not started/i))
      .toBeNull()
    expect(screen.getByTestId('verification_status')).toHaveTextContent('Unconfirmed')
    noAction()
  })

  it.each(['indeterminate', 'executed_but_unrecorded'])(
    'keeps ordinary queue receipts separate from plan advice for %s', status => {
      const q = row(status, 'Inspect the durable execution attempt and target before any retry.')
      summary(q)
      render(detail(q))
      expect(screen.getByText(/do not retry/i)).toBeVisible()
      expect(screen.queryByText(/cancel this plan|safe|approved|verified/i)).toBeNull()
      expect(screen.getByTestId('summary')).toHaveTextContent(
        status === 'indeterminate' ? 'may have run' : 'ran without a record')
      noAction()
    })

  it.each([
    ['expired', 0, '0'], ['rejected', 0, '0'], ['approved', 0, '0'],
    ['failed', 2, '2'], ['expired', undefined, '—'], ['pending', -1, '—'],
  ])('does not invent attempts for a neighboring %s queue row', (status, n, expected) => {
    const q = row(status, '', { attempt_count: n })
    const column = executedColumns([row('blocked', earlier), q]).find(c => c.key === 'attempts')
    const { container } = render(column.render(q))
    expect(container.textContent).toBe(expected)
  })

  it('replaces an older reason when the row changes and withholds arbitrary content', () => {
    const view = render(detail(row('blocked', earlier)))
    expect(screen.getByText(earlier)).toBeVisible()
    view.rerender(detail(row('indeterminate', 'unexpected diagnostic payload')))
    expect(screen.queryByText(earlier)).toBeNull()
    expect(screen.queryByText(/diagnostic payload/i)).toBeNull()
    expect(screen.getByText(/inspect the execution attempt/i)).toBeVisible()
    noAction()
  })
})
