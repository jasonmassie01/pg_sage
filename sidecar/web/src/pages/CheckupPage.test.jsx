import { fireEvent, render, screen, within } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { CheckupBody } from './CheckupPage'

const report = {
  sentence: '1 thing to fix. pg_sage could not check 1 thing.',
  areas: [
    { id: 'tables', name: 'Tables and indexes', state: 'to_fix', checks: [
      { id: 'duplicate_index', name: 'Duplicate indexes', state: 'to_fix',
        text: 'Orders has two copies of this index.', issue_ids: ['a&b'] },
    ] },
    { id: 'space', name: 'Space', state: 'cant_tell', checks: [
      { id: 'disk_growth', name: 'Disk growth', state: 'cant_tell',
        text: 'No current result.', fix: 'Check access.' },
    ] },
  ],
}

it('takes an operator to the scoped issue and explains incomplete evidence', () => {
  const run = vi.fn()
  const { container } = render(<CheckupBody data={report} database="shop&1"
    canRun onRun={run} />)
  expect(screen.getByText('Check access.')).toBeTruthy()
  const link = screen.getByRole('link', { name: /Open issue/ })
  const query = new URLSearchParams(link.getAttribute('href').split('?')[1])
  expect(query.get('database')).toBe('shop&1')
  expect(query.get('id')).toBe('a&b')
  fireEvent.click(screen.getByRole('button', { name: 'Check again' }))
  expect(run).toHaveBeenCalledTimes(1)
  expect(container.textContent).not.toMatch(/%|grade/i)
})

it.each([null, {}, { areas: 'raw' }, { areas: [null] }])(
  'keeps a malformed check-up from hiding the saved review (%j)', data => {
    render(<CheckupBody data={data} database="db" canRun />)
    expect(screen.getByRole('status')).toHaveTextContent(/unavailable/i)
    expect(screen.queryByRole('button', { name: 'Check again' })).toBeNull()
  })

it('keeps unavailable work visible and prevents repeat or viewer checks', () => {
  const { container, rerender } = render(<CheckupBody data={report} database="db" />)
  expect(within(container).queryByRole('button', { name: 'Check again' })).toBeNull()
  rerender(<CheckupBody data={{ ...report, running: true }} canRun database="db" />)
  expect(within(container).getByRole('button').disabled).toBe(true)
  expect(within(container).getByText('No current result.')).toBeTruthy()
})
