import { act, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useAPI } from '../hooks/useAPI'
import { QueriesPage } from './QueriesPage'

vi.mock('../hooks/useAPI', () => ({ useAPI: vi.fn() }))

const recent = { calls: 8, mean_ms: 1352.4, baseline_ms: 4.5, prior_calls: 65 }
const row = {
  database: 'books', queryid: '9007199254740993', query: 'SELECT title FROM books',
  calls: 122, mean_time_ms: 93, rows: 75, load: 0.01, recent_slowdown: recent,
}

function readings(database, queries, state = {}) {
  const until = new Date().toISOString()
  useAPI.mockImplementation(url => url?.startsWith('/api/v1/queries/top?')
    ? { data: { database, queries, until }, loading: false, error: null, ...state }
    : { data: null, loading: true })
}

const notice = { name: /recent slowdown/i }

afterEach(() => vi.clearAllMocks())

describe('recent statement slowdown', () => {
  it('keeps both measurements on the right statement and database', () => {
    readings('all', [
      { ...row, database: 'cards', recent_slowdown: undefined },
      row,
      { ...row, queryid: '42', recent_slowdown: null },
    ])
    render(<QueriesPage database="all" />)
    const rows = screen.getAllByTestId('top-query-row')
    const note = within(rows[1]).getByRole('note', notice)
    expect(rows[1]).toHaveTextContent('9007199254740993')
    expect(rows[1]).toHaveTextContent('books')
    expect(note).toHaveTextContent(/recent mean 1,352\.4 ms \(8 calls\)/i)
    expect(note).toHaveTextContent(/prior mean 4\.5 ms \(65 calls\)/i)
    expect(note).toHaveTextContent(/check for wider inputs, temp files or a plan change/i)
    expect(screen.getAllByRole('note', notice)).toHaveLength(1)
    expect(useAPI.mock.calls.filter(([url]) => url?.includes('/queries/top?'))).toHaveLength(1)
  })

  it('ignores absent, malformed and non-increasing measurements', () => {
    const invalid = [
      undefined, null, {}, [], 'slow', false, { ...recent, stale: true },
      { ...recent, mean_ms: 4.5 }, { ...recent, mean_ms: 3 },
      { ...recent, calls: 0.5 }, { ...recent, prior_calls: 1.5 },
      { ...recent, calls: Number.MAX_SAFE_INTEGER + 1 },
      ...Object.keys(recent).flatMap(field =>
        [undefined, null, 0, -1, NaN, Infinity, '3'].map(v => ({ ...recent, [field]: v }))),
    ]
    readings('books', invalid.map((value, i) => ({
      ...row, queryid: String(i + 1), recent_slowdown: value,
    })))
    render(<QueriesPage database="books" />)
    expect(screen.getAllByTestId('top-query-row')).toHaveLength(invalid.length)
    expect(screen.queryByRole('note', notice)).toBeNull()
  })

  it('requires a current and identifiable fleet row', () => {
    readings('all', [
      { ...row, database: undefined },
      { ...row, queryid: 'not-an-id' },
      { ...row, stale: true },
    ])
    render(<QueriesPage database="all" />)
    expect(screen.getAllByTestId('top-query-row')).toHaveLength(3)
    expect(screen.queryByRole('note', notice)).toBeNull()
  })

  it('drops stale notices on refresh failures, newer samples and scope changes', () => {
    readings('books', [row])
    const page = render(<QueriesPage database="books" />)
    expect(screen.getByRole('note', notice)).toBeInTheDocument()
    readings('books', [row], { error: 'Refresh failed' })
    page.rerender(<QueriesPage database="books" />)
    expect(screen.getByTestId('top-query-row')).toBeInTheDocument()
    expect(screen.queryByRole('note', notice)).toBeNull()
    readings('books', [row])
    page.rerender(<QueriesPage database="all" />)
    expect(screen.queryByRole('note', notice)).toBeNull()
    readings('cards', [row])
    page.rerender(<QueriesPage database="cards" />)
    expect(screen.queryByRole('note', notice)).toBeNull()
    readings('cards', [{ ...row, database: 'cards' }])
    page.rerender(<QueriesPage database="cards" />)
    expect(screen.getByRole('note', notice)).toBeInTheDocument()
    readings('cards', [{ ...row, database: 'cards', recent_slowdown: undefined }])
    page.rerender(<QueriesPage database="cards" />)
    expect(screen.queryByRole('note', notice)).toBeNull()
    readings('cards', [])
    page.rerender(<QueriesPage database="cards" />)
    expect(screen.getByTestId('top-queries-empty')).toBeInTheDocument()
    expect(screen.queryByRole('note', notice)).toBeNull()
  })

  it('preserves small distinct means and singular counts for a scoped statement', () => {
    readings('books', [{ ...row, database: undefined,
      recent_slowdown: { calls: 1, mean_ms: 0.04, baseline_ms: 0.02, prior_calls: 1 } }])
    render(<QueriesPage database="books" />)
    const note = screen.getByRole('note', notice)
    expect(note).toHaveTextContent('0.04 ms (1 call)')
    expect(note).toHaveTextContent('0.02 ms (1 call)')
  })
})

describe('statement response window', () => {
  const clock = Date.parse('2026-12-31T17:14:32.000Z')

  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(clock)
  })

  afterEach(() => vi.useRealTimers())

  it('expires every notice on a retained response even if the refresh hangs', () => {
    readings('books', [row, { ...row, queryid: '24' }])
    const page = render(<QueriesPage database="books" />)
    expect(screen.getAllByRole('note', notice)).toHaveLength(2)
    expect(vi.getTimerCount()).toBe(1)
    act(() => vi.advanceTimersByTime(59_999))
    page.rerender(<QueriesPage database="books" />)
    expect(screen.getAllByRole('note', notice)).toHaveLength(2)
    act(() => vi.advanceTimersByTime(1))
    expect(screen.queryByRole('note', notice)).toBeNull()
    expect(screen.getAllByTestId('top-query-row')).toHaveLength(2)
    readings('books', [row])
    page.rerender(<QueriesPage database="books" />)
    expect(screen.getByRole('note', notice)).toBeInTheDocument()
    page.unmount()
    expect(vi.getTimerCount()).toBe(0)
  })

  it.each([
    undefined, null, '', 'bad timestamp', clock, new Date(clock - 60_001).toISOString(),
    new Date(clock + 600_000).toISOString(),
  ])('keeps the row but hides notices for an unreliable response end %s', until => {
    readings('books', [row], { data: { database: 'books', queries: [row], until } })
    render(<QueriesPage database="books" />)
    expect(screen.getByTestId('top-query-row')).toHaveTextContent('SELECT title FROM books')
    expect(screen.queryByRole('note', notice)).toBeNull()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('uses the server window and cancels its old deadline on replacement', () => {
    const until = new Date(clock - 50_000).toISOString()
    readings('books', [row], { data: { database: 'books', queries: [row], until } })
    const page = render(<QueriesPage database="books" />)
    expect(screen.getByRole('note', notice)).toBeInTheDocument()
    act(() => vi.advanceTimersByTime(10_000))
    expect(screen.queryByRole('note', notice)).toBeNull()
    readings('books', [row])
    page.rerender(<QueriesPage database="books" />)
    act(() => vi.advanceTimersByTime(30_000))
    readings('books', [row])
    page.rerender(<QueriesPage database="books" />)
    expect(vi.getTimerCount()).toBe(1)
    act(() => vi.advanceTimersByTime(30_000))
    expect(screen.getByRole('note', notice)).toBeInTheDocument()
    act(() => vi.advanceTimersByTime(30_000))
    expect(screen.queryByRole('note', notice)).toBeNull()
  })
})
