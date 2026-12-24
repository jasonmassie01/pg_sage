import { afterEach, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import { MigrationCheckPage } from './MigrationCheckPage'

const databases = [{ name: 'shop' }, { name: 'orders' }]
const empty = { state: 'known', items: [] }
const brief = {
  requested_database: 'shop', source: { major: 15, version_num: 150004,
    support: { status: 'supported', ends: '2027-11-11' } },
  newest_major: 18, target: { major: 18 }, checklist: [],
  blockers: { ...empty, unknown_checks: ['U2'] },
  extension_path: { state: 'unknown', reason: 'Access denied' },
  slot_plan: { ...empty, items: [{ name: 'orders_cdc', step: 'Check replication' }] },
  collation_reindex: empty,
}

afterEach(() => vi.unstubAllGlobals())

it('refuses any claim of readiness after a failed check', async () => {
  const fetch = vi.fn().mockImplementation(async () => Response.json(brief))
  vi.stubGlobal('fetch', fetch)
  render(<UpgradePage database="shop" databases={databases} />)
  expect(await screen.findByText(/Access denied/)).toBeInTheDocument()
  expect(screen.getByText(/shop runs Postgres 15.4/)).toBeInTheDocument()
  expect(screen.getByText(/orders_cdc/)).toBeInTheDocument()
  expect(screen.getByText(/U2/)).toBeInTheDocument()
  expect(screen.queryByText(/Nothing found/)).toBeNull()
  fireEvent.change(screen.getByLabelText('Target version'), { target: { value: '16' } })
  expect(fetch.mock.calls.at(-1)[0]).toContain('target_major=16')
  expect(await screen.findByRole('alert')).toHaveTextContent('did not match')
})

it('stops a stalled brief and offers a retry after 30 seconds', async () => {
  vi.useFakeTimers()
  try {
    const fetch = vi.fn((_, { signal }) => new Promise((resolve, reject) =>
      signal.addEventListener('abort', () => reject(new DOMException('timeout', 'AbortError')))))
    vi.stubGlobal('fetch', fetch)
    render(<UpgradePage database="shop" databases={databases} />)
    const signal = fetch.mock.calls[0][1].signal
    await act(async () => { await vi.advanceTimersByTimeAsync(29999) })
    expect(signal.aborted).toBe(false)
    await act(async () => { await vi.advanceTimersByTimeAsync(1) })
    expect(signal.aborted).toBe(true)
    expect(screen.getByRole('alert')).toHaveTextContent('The check did not finish.')
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(fetch).toHaveBeenCalledTimes(2)
    expect(fetch.mock.calls[1][1].signal.aborted).toBe(false)
  } finally {
    vi.useRealTimers()
  }
})

it('never renders a stale cross-database brief', async () => {
  vi.stubGlobal('fetch', async () => Response.json(brief))
  render(<UpgradePage database="orders" databases={databases} />)
  expect(await screen.findByRole('alert')).toHaveTextContent('did not match')
  expect(screen.queryByText(/orders_cdc/)).toBeNull()
})

it('checks SQL only against a named database and discards stale answers after edits', async () => {
  const fetch = vi.fn().mockImplementation(async () => Response.json({
    requested_database: 'shop', static: false, statements: [
      { line: 2, index: 1, status: 'unrecognized', verdict: 'safe' },
      { line: 3, index: 2, status: 'known', verdict: 'risky',
        guarded_rewrite: 'CREATE INDEX CONCURRENTLY i ON t (a)' },
    ],
  }))
  vi.stubGlobal('fetch', fetch)
  render(<MigrationCheckPage database="all" databases={databases} />)
  const check = () => fireEvent.click(screen.getByRole('button', { name: 'Check it' }))
  check()
  expect(screen.getByRole('alert')).toHaveTextContent('Choose a database')
  fireEvent.change(screen.getByLabelText('Database'), { target: { value: 'shop' } })
  check()
  expect(screen.getByRole('alert')).toHaveTextContent('Paste some SQL')
  const edit = value => fireEvent.change(screen.getByLabelText('Paste the SQL of your migration'),
    { target: { value } })
  edit('ü'.repeat(50001))
  check()
  expect(screen.getByRole('alert')).toHaveTextContent('100 KB')
  expect(fetch).not.toHaveBeenCalled()
  const sql = '\nSELCT 1;\nCREATE INDEX i ON t (a)'
  edit(sql)
  check()
  expect(await screen.findByText(/nothing was run/)).toBeInTheDocument()
  expect(screen.getByText(/on line 2/)).toBeInTheDocument()
  expect(screen.queryByText('Safe')).toBeNull()
  expect(screen.getByText('Risky')).toBeInTheDocument()
  expect(screen.getByText(/CONCURRENTLY/)).toBeInTheDocument()
  expect(JSON.parse(fetch.mock.calls[0][1].body)).toEqual({ database: 'shop', sql })
  edit('SELECT 1')
  expect(screen.queryByText(/nothing was run/)).toBeNull()
})
