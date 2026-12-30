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
