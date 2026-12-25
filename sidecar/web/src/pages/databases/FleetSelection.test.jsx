import { Profiler } from 'react'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { useAPI } from '../../hooks/useAPI'
import { DatabaseTable } from './DatabaseTable'

vi.mock('../../hooks/useAPI', () => ({ useAPI: vi.fn() }))

function register(id, extra = {}) {
  return {
    id, name: `database-${id}`, host: 'local.test', port: 5432, database_name: 'app',
    enabled: true, trust_level: 'advisory', execution_mode: 'approval', ...extra,
  }
}

const runtime = ({ id, name }) => ({
  database_id: id, name, status: { connected: true, health_score: 90, findings_open: 0 },
})
const first = register(1)
const second = register(2)
const runtimeFor = db => db.tier === 'observe_only' ? undefined : runtime(db)
const head = () => screen.getByTestId('db-select-all')
const row = index => within(screen.getAllByTestId('db-row')[index])

function report(databases, next = '') {
  useAPI.mockReturnValue({ data: { databases, total: databases.length, next_cursor: next } })
}

afterEach(() => {
  vi.unstubAllGlobals()
  vi.resetAllMocks()
})

it('keeps an independent visit selected when the table header checks and unchecks its rows', () => {
  const visit = register(3, { tier: 'observe_only', id_text: '3' })
  report([first, second].map(runtime))
  render(<DatabaseTable databases={[first, second, visit]} runtimeFor={runtimeFor} />)
  fireEvent.click(screen.getByLabelText('Select database-3'))
  expect(head()).not.toBePartiallyChecked()
  fireEvent.click(screen.getByLabelText('Select database-2'))
  expect(head()).toBePartiallyChecked()
  fireEvent.click(head())
  expect(head()).toBeChecked()
  expect(screen.getByTestId('db-bulk-count')).toHaveTextContent('3 selected')
  fireEvent.click(head())
  expect(head()).not.toBeChecked()
  expect(head()).not.toBePartiallyChecked()
  expect(screen.getByLabelText('Select database-3')).toBeChecked()
  expect(screen.getByTestId('db-bulk-count')).toHaveTextContent('1 selected')
  fireEvent.click(screen.getByTestId('db-bulk-clear'))
  expect(screen.queryByTestId('db-bulk-count')).toBeNull()
})

it('shows mixed selection for new rows arriving during a multi-page selection', async () => {
  report([runtime(first)], 'cursor')
  let respond
  const later = new Promise(resolve => { respond = resolve })
  vi.stubGlobal('fetch', vi.fn(() => later))
  render(<DatabaseTable databases={[first, second]} runtimeFor={runtimeFor} />)
  fireEvent.click(screen.getByTestId('db-load-more'))
  fireEvent.click(head())
  expect(head()).toBeChecked()
  respond({ ok: true, status: 200, json: async () => ({ databases: [runtime(second)] }) })
  expect(await screen.findByLabelText('Select database-2')).not.toBeChecked()
  expect(screen.getByLabelText('Select database-1')).toBeChecked()
  expect(head()).toBePartiallyChecked()
  fireEvent.click(head())
  expect(screen.getByTestId('db-bulk-count')).toHaveTextContent('2 selected')
  expect(fetch).toHaveBeenCalledTimes(1)
})

it('refreshes status, links and callbacks even while the row stays selected', () => {
  const oldEdit = vi.fn()
  report([runtime(first)])
  const { rerender } = render(<DatabaseTable databases={[first]} runtimeFor={runtimeFor}
    onEdit={oldEdit} />)
  fireEvent.click(head())
  const update = { ...first, host: 'updated.test', execution_mode: 'manual' }
  const onEdit = vi.fn()
  const onDelete = vi.fn()
  const onSelectDatabase = vi.fn()
  report([{ ...runtime(first), emergency_stopped: true, emergency_stopped_by: 'owner',
    llm_budget: { allocation: 100, used: 100 },
    status: { connected: false, health_score: 0, health_reasons: ['no samples'],
      findings_critical: 2, findings_open: 3, trust_level: 'observation' } }])
  rerender(<DatabaseTable databases={[update]} runtimeFor={runtimeFor} onEdit={onEdit}
    onDelete={onDelete} onSelectDatabase={onSelectDatabase} />)
  expect(row(0).getByLabelText('Select database-1')).toBeChecked()
  expect(row(0).getByTestId('runtime-connection')).toHaveTextContent('disconnected')
  expect(row(0).getByTestId('runtime-health')).toHaveTextContent('0no samples')
  expect(row(0).getByTestId('runtime-trust-override')).toHaveAttribute('title',
    'registered as advisory')
  expect(row(0).getByTestId('runtime-findings')).toHaveTextContent('3 open · 2 critical')
  expect(row(0).getByTestId('runtime-stop')).toHaveTextContent('stopped by owner')
  expect(row(0).getByTestId('runtime-budget')).toHaveTextContent('100 / 100 · exhausted')
  expect(row(0).getByText('manual')).toBeVisible()
  expect(row(0).getByText('updated.test:5432/app')).toBeVisible()
  fireEvent.click(row(0).getByTestId('runtime-inspect'))
  fireEvent.click(row(0).getByTestId('db-edit-button'))
  fireEvent.click(row(0).getByTestId('db-delete-button'))
  expect(oldEdit).not.toHaveBeenCalled()
  expect(onEdit).toHaveBeenCalledWith(update)
  expect(onDelete).toHaveBeenCalledWith(update)
  expect(onSelectDatabase).toHaveBeenCalledWith(first.name)
})

it('cannot select a same-named runtime belonging to a different registration', () => {
  report([{ ...runtime(first), database_id: 20 }])
  render(<DatabaseTable databases={[first]} runtimeFor={() => undefined} runtimeKnown={false} />)
  expect(head()).toBeDisabled()
  expect(screen.queryByTestId('db-row')).toBeNull()
  expect(screen.queryByTestId('db-bulk-count')).toBeNull()
})

it('updates runtime independently when registrations and callbacks stay unchanged', () => {
  report([runtime(first)])
  const props = { databases: [first], runtimeFor, onEdit: vi.fn() }
  const { rerender } = render(<DatabaseTable {...props} />)
  const checkbox = row(0).getByTestId('db-select')
  fireEvent.click(checkbox)
  report([{ ...runtime(first), status: { connected: false, health_score: 12 } }])
  rerender(<DatabaseTable {...props} />)
  expect(row(0).getByTestId('db-select')).toBe(checkbox)
  expect(checkbox).toBeChecked()
  expect(row(0).getByTestId('runtime-connection')).toHaveTextContent('disconnected')
  expect(row(0).getByTestId('runtime-health')).toHaveTextContent('12')
})

it('closes a previous Why not? answer when a name is reused by another registration', async () => {
  const data = { database: first.name, failing: [], links: [] }
  vi.stubGlobal('fetch', vi.fn(async () => ({ ok: true, status: 200, json: async () => data })))
  report([runtime(first)])
  const { rerender } = render(<DatabaseTable databases={[first]} runtimeFor={runtimeFor} />)
  fireEvent.click(head())
  fireEvent.click(row(0).getByRole('button', { name: 'Why not?' }))
  expect(await screen.findByTestId('why-not-summary')).toBeVisible()
  const replacement = register(83, { name: first.name })
  report([runtime(replacement)])
  rerender(<DatabaseTable databases={[replacement]} runtimeFor={runtimeFor} />)
  expect(row(0).getByTestId('db-select')).not.toBeChecked()
  expect(screen.queryByTestId('db-bulk-count')).toBeNull()
  expect(row(0).getByRole('button', { name: 'Why not?' })).toHaveAttribute('aria-expanded', 'false')
  expect(screen.queryByTestId('why-not-panel')).toBeNull()
  expect(fetch).toHaveBeenCalledTimes(1)
})

it('keeps sort direction and the tag removal cue legible and labelled', () => {
  report([runtime(first)])
  render(<DatabaseTable databases={[first]} runtimeFor={runtimeFor} initialTags={['team']} />)
  const button = screen.getByTestId('db-sort-Name')
  expect(button).toHaveTextContent('Name ▲')
  expect(button).toHaveAccessibleName('Name')
  fireEvent.click(button)
  expect(screen.getByTestId('db-sort-Name')).toHaveTextContent('Name ▼')
  expect(screen.getByRole('button', { name: 'Remove tag filter team' })).toHaveTextContent('×')
})

it('continues with the selected ids after an earlier connection test fails', async () => {
  const onError = vi.fn()
  report([first, second].map(runtime))
  vi.stubGlobal('fetch', vi.fn()
    .mockResolvedValueOnce({ ok: false, status: 502 })
    .mockResolvedValueOnce({ ok: true, status: 200, json: async () => ({ status: 'ok' }) }))
  render(<DatabaseTable databases={[first, second]} runtimeFor={runtimeFor} onError={onError} />)
  fireEvent.click(head())
  fireEvent.click(screen.getByTestId('db-bulk-test'))
  expect(await screen.findByTestId('db-bulk-summary'))
    .toHaveTextContent('Tested 2: 1 connected, 1 failed')
  expect(onError).toHaveBeenCalledWith('Test request failed for database-1')
  expect(fetch.mock.calls.map(([url]) => url)).toEqual([
    '/api/v1/databases/managed/1/test', '/api/v1/databases/managed/2/test',
  ])
  expect(row(0).getByTestId('db-registration')).toBeEmptyDOMElement()
  expect(row(1).getByTestId('db-registration')).toHaveTextContent('test: connected')
})

it('retains focus and every row control when selecting and clearing a full page', () => {
  const dbs = Array.from({ length: 50 }, (_, index) => register(index + 1))
  report(dbs.map(runtime))
  const times = []
  const onRender = (_id, _phase, ms) => times.push(Math.round(ms))
  const { container } = render(<Profiler id="select" onRender={onRender}>
    <DatabaseTable databases={dbs} runtimeFor={runtimeFor} />
  </Profiler>)
  const input = head()
  input.focus()
  fireEvent.click(input)
  expect(input).toHaveFocus()
  expect(screen.getByTestId('db-bulk-count')).toHaveTextContent('50 selected')
  fireEvent.click(input)
  expect(input).toHaveFocus()
  expect(screen.getAllByTestId('db-select').every(box => !box.checked)).toBe(true)
  expect(screen.getAllByTestId('db-edit-button')).toHaveLength(50)
  expect(screen.getAllByTestId('runtime-inspect')).toHaveLength(50)
  const styles = container.querySelectorAll('tbody [style]').length
  console.log('fleet 50 (ms)', JSON.stringify({ times, styles }))
})
