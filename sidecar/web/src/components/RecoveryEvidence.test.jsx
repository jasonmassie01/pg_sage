import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { stubFetch } from '../test/fetchStub'
import { RecoverabilityPanel } from './RecoverabilityPanel'

const url = '/api/v1/databases/orders/restore-drills?limit=20'
const summary = 'The last restored write marker was 18 minutes old at the request.'
const unknown = 'We could not tell how old the last restored write marker was.'
const older = 'The last restored write marker was 6 minutes old at the request.'
const drill = {
  id: 8, database: 'orders', kind: 'full_copy', provider: 'rds_restore', passed: true,
  requested_at: '2026-11-15T11:59:00Z', finished_at: '2026-11-15T12:10:00Z',
  recovery_point: '2026-11-15T11:45:00Z', rto_seconds: 660, rpo_seconds: 240,
  recovery_summary: summary,
}

function history(latest = drill, overrides = {}) {
  return {
    database: 'orders', status: 'passed', window_days: 35, latest,
    last_pass: { ...latest }, drills: [latest], ...overrides,
  }
}

const advance = ms => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
const panel = () => screen.getByTestId('recoverability')
const rpo = () => screen.getByTestId('recoverability-rpo')

async function load(data, ...refreshes) {
  stubFetch({ [url]: [{ json: data }, ...refreshes] })
  render(<RecoverabilityPanel database="orders" />)
  await advance(0)
}

beforeEach(() => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-11-15T12:15:00Z'))
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe('Recovery evidence from the latest drill', () => {
  it('distinguishes marker age at the request from the shorter RPO', async () => {
    await load(history())
    expect(screen.getByText(summary)).toBeVisible()
    expect(screen.getByTestId('recoverability-status')).toHaveTextContent('Passed')
    expect(screen.getByTestId('recoverability-rto')).toHaveTextContent('RTO 11 min')
    expect(rpo()).toHaveTextContent('RPO 4 min')
    expect(rpo()).toHaveTextContent(/marker.*backup/i)
  })

  it('takes plain text from latest even if the matching last pass omits it', async () => {
    const text = 'The restored marker was <1 minute old when requested.'
    await load(history({ ...drill, recovery_summary: text }, {
      last_pass: { ...drill, recovery_summary: undefined },
    }))
    expect(screen.getByText(text)).toBeVisible()
  })

  it('accepts a zero interval and a latest result without a separate last pass', async () => {
    const text = 'The restored marker was 14 minutes old at the request.'
    await load(history({ ...drill, rpo_seconds: 0, recovery_summary: text }, { last_pass: null }))
    expect(screen.getByText(text)).toBeVisible()
    expect(rpo()).toHaveTextContent('RPO 0 s')
    expect(panel()).not.toHaveTextContent(/no data loss|zero data loss/i)
  })

  it('explains an unknown marker without turning it into a zero', async () => {
    await load(history({
      ...drill, rpo_seconds: null, rpo_reason: 'No marker found', recovery_summary: unknown,
    }))
    expect(screen.getByText(unknown)).toBeVisible()
    expect(rpo()).toHaveTextContent('RPO unknown')
    expect(rpo()).toHaveTextContent('No marker found')
    expect(panel()).not.toHaveTextContent(/RPO 0|no data loss|zero data loss/i)
  })
})

describe('History that cannot establish current recovery', () => {
  it.each([
    ['an older server', undefined], ['null', null], ['blank', '   '], ['empty', ''],
    ['a number', 12345], ['an array', [summary]], ['an object', { text: summary }],
  ])('keeps the legacy display for %s without inventing a summary', async (_, value) => {
    await load(history({ ...drill, recovery_summary: value }))
    expect(screen.getByTestId('recoverability-rto')).toHaveTextContent('RTO 11 min')
    expect(rpo()).toHaveTextContent(/^RPO 4 min$/)
    expect(panel()).not.toHaveTextContent(/write marker|12345|object Object|data loss/i)
  })

  it.each(['failed', 'stale', 'unknown', 'never_drilled', undefined])(
    'withholds a previous success when the history status is %s', async status => {
      await load(history(drill, { status }))
      expect(screen.getByTestId('recoverability-status')).not.toHaveTextContent('Passed')
      expect(panel()).not.toHaveTextContent(summary)
    },
  )

  it.each([
    ['no latest drill', null],
    ['no database', { ...drill, database: undefined }],
    ['no drill ID', { ...drill, id: undefined }],
    ['no verdict', { ...drill, passed: undefined }],
    ['an invalid verdict', { ...drill, passed: 'true' }],
    ['no summary', { ...drill, recovery_summary: undefined }],
    ['a different result', { ...drill, id: 10 }],
  ])('withholds both summaries for %s beside an older pass', async (_, latest) => {
    const lastPass = { ...drill, recovery_summary: older }
    await load(history(latest, { last_pass: lastPass, drills: [lastPass] }))
    expect(screen.getByRole('heading', { name: 'Recoverability' })).toBeVisible()
    expect(panel()).not.toHaveTextContent(summary)
    expect(panel()).not.toHaveTextContent(older)
    expect(panel()).not.toHaveTextContent(/marker.*backup/i)
  })

  it.each(['history', 'latest', 'last_pass'])('rejects a different database in %s', async key => {
    const data = history()
    if (key === 'history') data.database = 'billing'
    else data[key] = { ...data[key], database: 'billing' }
    await load(data)
    expect(screen.getByRole('alert')).toHaveTextContent('different database')
    expect(panel()).not.toHaveTextContent(summary)
    expect(screen.queryByTestId('recoverability-status')).toBeNull()
  })
})

describe('Live changes to recovery evidence', () => {
  it('replaces a legacy result and removes the summary when a newer drill fails', async () => {
    const legacy = { ...drill, id: 7, recovery_summary: undefined }
    const failed = { ...drill, id: 9, passed: false, failure: 'The restored rows differ.' }
    const failure = history(failed, { last_pass: drill, drills: [failed, drill] })
    await load(history(legacy), { json: history() }, { json: failure })
    expect(rpo()).toHaveTextContent('RPO 4 min')
    expect(panel()).not.toHaveTextContent(summary)
    await advance(60000)
    expect(screen.getByText(summary)).toBeVisible()
    await advance(60000)
    expect(screen.getByTestId('recoverability-status')).toHaveTextContent('Failed')
    expect(screen.getByRole('alert')).toHaveTextContent(failed.failure)
    expect(screen.getByTestId('recoverability-last')).toHaveTextContent('Last pass')
    expect(panel()).not.toHaveTextContent(summary)
  })

  it('withdraws stale evidence after a failed refresh and shows the retry result', async () => {
    const next = { ...drill, id: 9, recovery_summary: unknown, rpo_seconds: null }
    await load(history(), { status: 503, json: { error: 'History offline' } },
      { json: history(next) })
    expect(screen.getByText(summary)).toBeVisible()
    await advance(60000)
    expect(screen.getByTestId('query-stale')).toHaveTextContent('History offline')
    expect(panel()).not.toHaveTextContent(summary)
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await advance(0)
    expect(screen.getByText(unknown)).toBeVisible()
    expect(screen.queryByTestId('query-stale')).toBeNull()
    expect(panel()).not.toHaveTextContent(summary)
  })

  it('ignores a late success for the previous database after abort', async () => {
    const pending = Promise.withResolvers()
    const other = { database: 'billing', status: 'never_drilled', drills: [] }
    const read = vi.fn().mockReturnValueOnce(pending.promise)
      .mockResolvedValueOnce(Response.json(other))
    vi.stubGlobal('fetch', read)
    const { rerender } = render(<RecoverabilityPanel database="orders" />)
    expect(read.mock.calls[0][0]).toBe(url)
    rerender(<RecoverabilityPanel database="billing" />)
    await advance(0)
    expect(read.mock.calls[0][1].signal.aborted).toBe(true)
    expect(screen.getByTestId('recoverability-status')).toHaveTextContent('Never drilled')
    await act(async () => pending.resolve(Response.json(history())))
    expect(screen.getByTestId('recoverability-status')).toHaveTextContent('Never drilled')
    expect(panel()).not.toHaveTextContent(summary)
  })
})

describe('Conflicting and overlapping restore histories', () => {
  // This request started first but finished last, so it can be the newest pass by finish time.
  const first = {
    ...drill, id: 9, provider: 'aurora_restore', recovery_summary: older,
    requested_at: '2026-11-15T11:44:00Z', finished_at: '2026-11-15T12:12:00Z',
    recovery_point: '2026-11-15T11:39:00Z', rto_seconds: 1680, rpo_seconds: 60,
  }

  it('withholds a pass when two copies of the same drill disagree on marker age', async () => {
    await load(history(drill, { last_pass: { ...drill, recovery_summary: older } }))
    expect(screen.getByTestId('recoverability-status')).toHaveTextContent('Unknown')
    expect(panel()).not.toHaveTextContent(summary)
    expect(panel()).not.toHaveTextContent(older)
  })

  it.each(['passed', 'stale'])('uses the newest request for Last drill when %s', async status => {
    if (status === 'stale') vi.setSystemTime(new Date('2027-01-01T12:15:00Z'))
    await load(history(drill, { status, last_pass: first, drills: [drill, first] }))
    const badge = status === 'stale' ? 'Stale' : 'Unknown'
    expect(screen.getByTestId('recoverability-status')).toHaveTextContent(badge)
    expect(screen.getByTestId('recoverability-last')).toHaveTextContent(/Last drill.*rds_restore/)
    expect(screen.getByTestId('recoverability-rto')).toHaveTextContent('RTO 11 min')
    expect(rpo()).toHaveTextContent('RPO 4 min')
    expect(panel()).not.toHaveTextContent('aurora_restore')
    expect(panel()).not.toHaveTextContent(summary)
    expect(panel()).not.toHaveTextContent(older)
  })

  it('keeps the newest failure above a stale pass and marks its figures as history', async () => {
    vi.setSystemTime(new Date('2027-01-01T12:15:00Z'))
    const failed = { ...drill, passed: false, failure: 'The restored copy is missing rows.' }
    await load(history(failed, { status: 'stale', last_pass: first, drills: [failed, first] }))
    expect(screen.getByTestId('recoverability-status')).toHaveTextContent('Failed')
    expect(screen.getByRole('alert')).toHaveTextContent(failed.failure)
    const prior = screen.getByTestId('recoverability-last')
    expect(prior).toHaveTextContent(/Last pass.*aurora_restore/)
    expect(prior).not.toHaveTextContent('Last drill')
    expect(screen.getByTestId('recoverability-rto')).toHaveTextContent('RTO 28 min')
    expect(rpo()).toHaveTextContent('RPO 1 min')
    expect(panel()).not.toHaveTextContent(summary)
    expect(panel()).not.toHaveTextContent(older)
  })
})

describe('An open restore failure without a saved drill', () => {
  const reason = 'An unresolved restore failure is open. Check the drill log and test a fresh copy.'

  it('shows the failure and next step even with no saved history', async () => {
    await load(history(null, { status: 'failed', reason, last_pass: null, drills: [] }))
    expect(screen.getByTestId('recoverability-status')).toHaveTextContent('Failed')
    expect(screen.getByRole('alert')).toBeVisible()
    expect(screen.getByRole('alert')).toHaveTextContent(reason)
    expect(screen.queryByTestId('recoverability-last')).toBeNull()
    expect(screen.queryByTestId('recoverability-rto')).toBeNull()
    expect(screen.queryByTestId('recoverability-rpo')).toBeNull()
    expect(panel()).not.toHaveTextContent(summary)
  })

  it('marks the last saved success as history after an unsaved failure', async () => {
    await load(history(), { json: history(drill, { status: 'failed', reason }) })
    expect(screen.getByText(summary)).toBeVisible()
    await advance(60000)
    expect(screen.getByTestId('recoverability-status')).toHaveTextContent('Failed')
    expect(screen.getByRole('alert')).toHaveTextContent(reason)
    expect(screen.getByTestId('recoverability-last')).toHaveTextContent('Last pass')
    expect(panel()).not.toHaveTextContent('Last drill')
    expect(screen.getByTestId('recoverability-rto')).toHaveTextContent('RTO 11 min')
    expect(rpo()).toHaveTextContent('RPO 4 min')
    expect(panel()).not.toHaveTextContent(summary)
  })

  it('keeps the specific cause when the latest failed drill was saved', async () => {
    const failed = { ...drill, id: 10, passed: false, failure: 'The backup was incomplete.' }
    await load(history(failed, {
      status: 'failed', reason, last_pass: drill, drills: [failed, drill],
    }))
    expect(screen.getByTestId('recoverability-status')).toHaveTextContent('Failed')
    expect(screen.getByRole('alert')).toHaveTextContent(failed.failure)
    expect(screen.getByTestId('recoverability-last')).toHaveTextContent('Last pass')
    expect(panel()).not.toHaveTextContent(summary)
  })
})

const forecast = {
  seconds: 660,
  samples: 5,
  explanation: 'At a similar size, allow about 11 minutes for a restore based on ' +
    'five recent drills.',
}

describe('Time to allow for the next restore', () => {
  it('shows the server estimate separately from the actual last restore time', async () => {
    const measured = { ...drill, rto_seconds: 480, finished_at: '2026-11-15T12:07:00Z' }
    await load(history(measured, { next_restore: forecast }))
    expect(screen.getByText(forecast.explanation)).toBeVisible()
    expect(screen.getByTestId('recoverability-rto')).toHaveTextContent('RTO 8 min')
    expect(screen.getByText(summary)).toBeVisible()
  })

  it('does not infer an estimate from a last pass when the server omits it', async () => {
    await load(history())
    expect(screen.getByTestId('recoverability-rto')).toHaveTextContent('RTO 11 min')
    expect(panel()).not.toHaveTextContent(/allow about|recent drills|estimate|next restore/i)
  })

  it.each([
    ['seconds', 0], ['seconds', -1], ['seconds', null], ['seconds', undefined], ['seconds', '660'],
    ['samples', 4], ['samples', 6], ['samples', 5.1], ['samples', '5'], ['samples', undefined],
    ['explanation', undefined], ['explanation', ''], ['explanation', '    '],
    ['explanation', [forecast.explanation]], ['explanation', { text: forecast.explanation }],
  ])('withholds an estimate when %s is %j', async (key, value) => {
    await load(history(drill, { next_restore: { ...forecast, [key]: value } }))
    expect(screen.getByText(summary)).toBeVisible()
    expect(panel()).not.toHaveTextContent(/allow about|recent drills|estimate|next restore/i)
  })

  it('rejects a JSON number that overflows to infinity', async () => {
    // JSON.stringify would silently turn Infinity into null.
    const data = history(drill, { next_restore: { ...forecast, seconds: 'overflow' } })
    const text = JSON.stringify(data).replace('"overflow"', '1e999')
    stubFetch({ [url]: { text, headers: { 'content-type': 'application/json' } } })
    render(<RecoverabilityPanel database="orders" />)
    await advance(0)
    expect(screen.getByText(summary)).toBeVisible()
    expect(panel()).not.toHaveTextContent(forecast.explanation)
  })
})

describe('A forecast needs a current, consistent pass', () => {
  it('removes a previous estimate when a successful refresh has none', async () => {
    await load(history(drill, { next_restore: forecast }), { json: history() })
    expect(screen.getByText(forecast.explanation)).toBeVisible()
    await advance(60000)
    expect(screen.getByText(summary)).toBeVisible()
    expect(panel()).not.toHaveTextContent(forecast.explanation)
  })

  it.each([
    ['a stale history', { status: 'stale' }],
    ['an open failure', { status: 'failed', reason: 'A restore failed.' }],
    ['an unknown result', { status: 'unknown' }],
    ['a newer failure', { latest: { ...drill, id: 9, passed: false } }],
    ['a different pass', { last_pass: { ...drill, id: 7 } }],
    ['conflicting summaries', { last_pass: { ...drill, recovery_summary: older } }],
  ])('withdraws the estimate after %s', async (_, change) => {
    const current = history(drill, { next_restore: forecast })
    await load(current, { json: { ...current, ...change } })
    expect(screen.getByText(forecast.explanation)).toBeVisible()
    await advance(60000)
    expect(screen.getByTestId('recoverability-status')).not.toHaveTextContent('Passed')
    expect(panel()).not.toHaveTextContent(forecast.explanation)
  })

  it('withdraws the estimate if a refresh fails and the old result remains', async () => {
    await load(history(drill, { next_restore: forecast }),
      { status: 503, json: { error: 'History offline' } })
    expect(screen.getByText(forecast.explanation)).toBeVisible()
    await advance(60000)
    expect(screen.getByTestId('query-stale')).toHaveTextContent('History offline')
    expect(panel()).not.toHaveTextContent(forecast.explanation)
  })
})

import { BackupAnswer } from './BackupAnswer'
import { FleetRecoverabilityLine } from './RecoverabilityPanel'

const backupURL = '/api/v1/databases/orders/backup'
const backup = {
  database: 'orders', version: 2, state: 'ok', text: 'A test restore worked.', running: false,
}
const problem = { ...backup, state: 'plan', text: 'The scheduled test restore failed.' }
const offline = { status: 503, json: { error: 'Restore history offline' } }
const card = () => screen.getByRole('region', { name: 'Backups for orders' })

function expectReads(read, path, count) {
  expect(read).toHaveBeenCalledTimes(count)
  for (const [target, options] of read.mock.calls) {
    expect(target).toBe(path)
    expect(options?.method || 'GET').toBe('GET')
  }
}

describe('Backup status while the card is open', () => {
  it('picks up a scheduled failure after one idle minute and stops on close', async () => {
    const read = stubFetch({ [backupURL]: [{ json: backup }, { json: problem }] })
    const { unmount } = render(<BackupAnswer database="orders" />)
    await advance(0)
    expect(card()).toHaveTextContent(backup.text)
    await advance(59999)
    expectReads(read, backupURL, 1)
    await advance(1)
    expectReads(read, backupURL, 2)
    expect(card()).toHaveTextContent(problem.text)
    expect(card()).not.toHaveTextContent(backup.text)
    unmount()
    await advance(60000)
    expectReads(read, backupURL, 2)
  })

  it('checks a running restore every five seconds without starting a test', async () => {
    const running = { json: { ...backup, running: true } }
    const read = stubFetch({ [backupURL]: [running, running, { json: problem }] })
    render(<BackupAnswer database="orders" />)
    await advance(0)
    expect(screen.getByRole('status')).toHaveTextContent('Testing a restore')
    await advance(4999)
    expectReads(read, backupURL, 1)
    await advance(1)
    expectReads(read, backupURL, 2)
    await advance(5000)
    expectReads(read, backupURL, 3)
    expect(screen.queryByRole('status')).toBeNull()
    expect(card()).toHaveTextContent(problem.text)
  })

  it('withdraws the old OK and its details while a refresh error persists', async () => {
    const read = stubFetch({ [backupURL]: [{ json: backup }, offline, { json: problem }] })
    render(<BackupAnswer database="orders" />)
    await advance(0)
    expect(card()).toHaveTextContent('OK')
    expect(card()).toHaveTextContent(backup.text)
    await advance(60000)
    expect(screen.getByRole('alert')).toHaveTextContent(offline.json.error)
    expect(card()).not.toHaveTextContent('OK')
    expect(card()).not.toHaveTextContent(backup.text)
    await advance(60000)
    expectReads(read, backupURL, 3)
    expect(screen.queryByRole('alert')).toBeNull()
    expect(card()).toHaveTextContent(problem.text)
  })
})

describe('Fleet restore counts after a failed refresh', () => {
  it('withdraws the previous count and median until a fresh read succeeds', async () => {
    const path = '/api/v1/fleet/recoverability'
    const before = { total: 2, passed: 2, window_days: 35, median_rto_seconds: 660 }
    const after = { ...before, passed: 0, median_rto_seconds: null }
    const read = stubFetch({ [path]: [{ json: before }, offline, { json: after }] })
    render(<FleetRecoverabilityLine />)
    await advance(0)
    const line = () => screen.getByTestId('fleet-recoverability')
    expect(line()).toHaveTextContent('2 of 2 databases passed')
    expect(line()).toHaveTextContent('median RTO 11 min')
    await advance(60000)
    expectReads(read, path, 2)
    expect(screen.queryByTestId('fleet-recoverability')).toBeNull()
    await advance(60000)
    expectReads(read, path, 3)
    expect(line()).toHaveTextContent('0 of 2 databases passed')
    expect(line()).not.toHaveTextContent('median RTO')
  })
})
