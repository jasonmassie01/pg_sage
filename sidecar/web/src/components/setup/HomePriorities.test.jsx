import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { HomePriorities } from './HomePriorities'

const cards = [
  { database: 'shop', id: 'counter:1', title: 'Tickets is running out of ID numbers',
    urgency: 'plan', horizon: 'this week', effect: 'New tickets could fail.' },
  { database: 'shop', id: 'backup:2', title: 'No backup is visible', urgency: 'plan' },
  { database: 'shop', id: 'idx:6', title: 'Two copies of the same index', urgency: 'tidy' },
]
const sample = { total_issues: 4, cards, state: 'issues', sentence: 'Open issues on shop.' }
const databases = [{ name: 'shop' }]

function show(data, extra = {}) {
  const refetch = vi.fn()
  render(<HomePriorities query={{ data, refetch, ...extra }} database="shop"
    databases={databases} />)
  return refetch
}

it('leads with the same ranked subjects as Issues and links one exact scope and issue', () => {
  show(sample)
  const links = screen.getAllByRole('link')
  expect(links.map(link => link.textContent)).toEqual([...cards.map(c => c.title), '1 more issue'])
  expect(links[0]).toHaveAttribute('href', '#/issue?database=shop&id=counter%3A1')
  expect(links[3]).toHaveAttribute('href', '#/issues?view=priorities&database=shop')
  expect(screen.getByText('New tickets could fail.')).toBeVisible()
})

it.each([null, { cards: null }, { ...sample, total_issues: 1 }, {
  ...sample, cards: [{ ...cards[0], database: 'private' }],
}])('never shows malformed or another database’s issue %j', data => {
  const retry = show(data)
  expect(screen.getByRole('alert')).toHaveTextContent(/could not confirm/i)
  expect(screen.queryByText(cards[0].title)).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
  expect(retry).toHaveBeenCalledTimes(1)
})

it('retains confirmed cards while a source is missing, without claiming a clean bill', () => {
  show({ ...sample, incomplete: true })
  expect(screen.getByRole('status')).toHaveTextContent(/incomplete/i)
  expect(screen.getByText(cards[0].title)).toBeVisible()
})

it('hides a stale response on a failed refresh', () => {
  show(sample, { stale: true, error: 'offline' })
  expect(screen.queryByText(cards[0].title)).toBeNull()
  expect(screen.getByRole('alert')).toHaveTextContent(/could not confirm/i)
})
