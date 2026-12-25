import { render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ReviewPage } from './ReviewPage'

const api = vi.hoisted(() => ({ useAPI: vi.fn() }))
vi.mock('../hooks/useAPI', () => ({ useAPI: (...args) => api.useAPI(...args) }))

const run = { run_id: 7, state: 'waiting_observation', objective: 'observe_debt' }
const route = '/review?database=sales%20east&run=7'
const props = { route, database: 'sales east', user: { role: 'admin' } }

beforeEach(() => {
  vi.stubGlobal('fetch', vi.fn())
  api.useAPI.mockReset().mockReturnValue({ data: run, refetch: vi.fn() })
})
afterEach(() => vi.unstubAllGlobals())

it('links the current investigation to an exact, scoped record', () => {
  api.useAPI.mockReturnValue({ data: { investigation: run } })
  render(<ReviewPage {...props} route="/review" />)
  expect(screen.getByRole('link', { name: 'Investigation link' }))
    .toHaveAttribute('href', '#/review?db=sales%20east&run=7')
})

it('reads just the named investigation without posting a receipt or showing controls', () => {
  render(<ReviewPage {...props} />)
  expect(screen.getByText('observe debt')).toBeInTheDocument()
  expect(screen.getByRole('link', { name: 'Latest review' }))
    .toHaveAttribute('href', '#/review?db=sales%20east')
  expect(screen.queryByRole('button', { name: /cancel|resume/i })).toBeNull()
  expect(api.useAPI.mock.calls.map(([path]) => path))
    .toEqual(['/api/v1/databases/sales%20east/review/runs/7'])
  expect(fetch).not.toHaveBeenCalled()
})

it('preserves large decimal handles without parsing them as JavaScript numbers', () => {
  const id = '9223372036854775807'
  const data = { ...run, run_id: Number(id), run_id_text: id }
  api.useAPI.mockReturnValue({ data })
  render(<ReviewPage {...props} route={'/review?database=sales%20east&run=' + id} />)
  expect(screen.getByRole('heading', { name: new RegExp(id) })).toBeInTheDocument()
  expect(api.useAPI.mock.calls[0][0]).toBe('/api/v1/databases/sales%20east/review/runs/' + id)
})

it.each(['', '0', '-2', '01', '7%2Fcancel', '7&run=9', '9223372036854775808', '7e2'])(
  'does not load an invalid or ambiguous investigation %s', id => {
    render(<ReviewPage {...props} route={'/review?database=sales%20east&run=' + id} />)
    expect(screen.getByRole('alert')).toHaveTextContent('Invalid investigation link')
    expect(api.useAPI).not.toHaveBeenCalled()
  })

it.each(['/review?run=7', '/review?database=hidden&run=7'])(
  'never reassigns an unscoped or hidden record to the selected database %s', link => {
    render(<ReviewPage {...props} route={link} />)
    expect(screen.getByRole('alert')).toHaveTextContent('Invalid investigation link')
    expect(api.useAPI).not.toHaveBeenCalled()
  })

it('suppresses a mismatched response during navigation and surfaces read failures', () => {
  const page = render(<ReviewPage {...props} />)
  api.useAPI.mockReturnValue({ data: run })
  const next = { ...props, route: '/review?database=sales%20east&run=8' }
  page.rerender(<ReviewPage {...next} />)
  expect(screen.queryByText('observe debt')).toBeNull()
  expect(screen.getByRole('alert')).toHaveTextContent('different investigation')
  api.useAPI.mockReturnValue({ data: null, loading: false, error: 'Record unavailable' })
  page.rerender(<ReviewPage {...next} />)
  expect(screen.getByText(/Record unavailable/)).toBeInTheDocument()
  expect(fetch).not.toHaveBeenCalled()
})
