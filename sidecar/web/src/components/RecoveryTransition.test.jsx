import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { stubFetch } from '../test/fetchStub'
import { BackupAnswer } from './BackupAnswer'
import { RecoverabilityPanel } from './RecoverabilityPanel'

const backupURL = '/api/v1/databases/orders/backup'
const historyURL = '/api/v1/databases/orders/restore-drills?limit=20'
const summary = 'The restored write marker was 14 minutes old at the request.'
const pass = {
  id: 8, database: 'orders', provider: 'rds_restore', kind: 'full_copy', passed: true,
  recovery_point: '2026-11-15T11:45:00Z', requested_at: '2026-11-15T11:59:00Z',
  finished_at: '2026-11-15T12:10:00Z', rpo_seconds: 0, rto_seconds: 660,
}
const history = {
  database: 'orders', status: 'passed', window_days: 35, last_pass: pass, drills: [pass],
  latest: { ...pass, recovery_summary: summary },
  next_restore: { seconds: 660, samples: 5, explanation: 'Allow about 11 minutes for a restore.' },
}
const backup = {
  database: 'orders', version: 2, state: 'ok', running: false, restore_source: 'observed',
  text: 'A restore passed on 15 Nov 2026.', next_test_by: '2027-02-15',
}
const failure = {
  database: 'orders', version: 2, state: 'plan', running: false, issue: 'test_restore_failed',
  text: 'The last test restore failed. Review its log.',
}
const advance = ms => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
const status = () => screen.getByTestId('recoverability-status')

beforeEach(() => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-11-15T12:15:00Z'))
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

it('withdraws an expanded pass as soon as the faster backup read reports a failure', async () => {
  const next = {
    ...pass, id: 10, requested_at: '2026-11-15T12:15:10Z', finished_at: '2026-11-15T12:15:50Z',
    recovery_point: '2026-11-15T12:15:00Z', rto_seconds: 40,
  }
  const forecast = { seconds: 45, samples: 5, explanation: 'Allow about 45 seconds for a restore.' }
  const confirmed = {
    ...history, last_pass: next, drills: [next, pass], next_restore: forecast,
    latest: { ...next, recovery_summary: 'The marker was 10 seconds old at the request.' },
  }
  const start = Date.now()
  const recovered = () => Date.now() >= start + 60000
  stubFetch({
    [backupURL]: [{ json: { ...backup, running: true } },
      () => ({ json: recovered() ? backup : failure })],
    [historyURL]: () => ({ json: recovered() ? confirmed : history }),
  })
  render(<BackupAnswer database="orders" />)
  await advance(0)
  expect(screen.getByRole('status')).toHaveTextContent('Testing a restore')
  fireEvent.click(screen.getByText(/restore history and backup isolation/i))
  await advance(0)
  expect(screen.getByText(history.next_restore.explanation)).toBeVisible()
  await advance(5000)
  const card = screen.getByRole('region', { name: 'Backups for orders' })
  expect(card).toHaveTextContent(failure.text)
  expect(card).not.toHaveTextContent('Passed')
  expect(card).not.toHaveTextContent(summary)
  expect(card).not.toHaveTextContent(history.next_restore.explanation)
  await advance(60000)
  await advance(0)
  expect(card).not.toHaveTextContent(failure.text)
  expect(status()).toHaveTextContent('Passed')
  expect(screen.getByText(forecast.explanation)).toBeVisible()
  expect(card).not.toHaveTextContent(history.next_restore.explanation)
})

function expectExplainedInterval() {
  const interval = screen.getByTestId('recoverability-rpo')
  expect(interval).toHaveTextContent('RPO 0 s')
  expect(interval).toHaveTextContent(/marker.*backup/i)
}

it.each([
  ['Passed', history],
  ['Passed', { ...history, latest: pass, next_restore: undefined }],
  ['Stale', { ...history, status: 'stale', latest: pass, next_restore: undefined }],
  ['Failed', { ...history, status: 'failed', latest: pass, next_restore: undefined,
    reason: 'An unresolved restore failure is open.' }],
])('explains the zero marker interval beside %s history in case %#', async (label, data) => {
  if (label === 'Stale') vi.setSystemTime(new Date('2027-01-01T12:15:00Z'))
  stubFetch({ [historyURL]: { json: data } })
  render(<RecoverabilityPanel database="orders" />)
  await advance(0)
  expect(status()).toHaveTextContent(label)
  expectExplainedInterval()
})

it('keeps the interval explanation when a failed refresh withdraws the summary', async () => {
  stubFetch({ [historyURL]: [{ json: history }, { status: 503, json: { error: 'Offline' } }] })
  render(<RecoverabilityPanel database="orders" />)
  await advance(0)
  expect(screen.getByText(summary)).toBeVisible()
  await advance(60000)
  expect(screen.getByTestId('query-stale')).toHaveTextContent('Offline')
  expect(screen.queryByText(summary)).toBeNull()
  expectExplainedInterval()
})
