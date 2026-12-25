import { fireEvent, render, screen, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { PageHelp } from './PageHelp'
import { pageGuide } from './pageGuide'
import { findRoute } from '../routes'

// Local dialog state is per mounted page. Keyboard, scrolling and real focus
// management are covered in the production browser at phone width.
it.each([
  ['#/', 'Inbox', /verify|evidence/i],
  ['#/actions', 'Changes', /rollback/i],
  ['#/review', 'Review', /evidence/i],
  ['#/issues', 'Issues', /tried|previous/i],
  ['#/manage-databases', 'Fleet', /collect|connection/i],
  ['#/autonomy', 'Autonomy', /approval/i],
  ['#/ledger', 'Outcome ledger', /measur/i],
  ['#/agents', 'Agents', /access/i],
])('gives a first action for %s without navigating or performing it', (path, title, next) => {
  const guide = pageGuide(path)
  render(<PageHelp id={findRoute(path).id} title={title} guide={guide} />)
  const name = 'Help for ' + title
  const button = screen.getByRole('button', { name })
  expect(button).toHaveAttribute('aria-haspopup', 'dialog')
  expect(screen.queryByRole('dialog')).toBeNull()
  fireEvent.click(button)
  const dialog = screen.getByRole('dialog', { name })
  expect(dialog).toHaveTextContent(guide.description)
  expect(within(dialog).getByTestId('page-next')).toHaveTextContent(next)
  expect(within(dialog).queryByRole('link')).toBeNull()
  fireEvent.click(within(dialog).getByRole('button', { name: 'Close help' }))
  expect(screen.queryByRole('dialog')).toBeNull()
})

it.each(['Access denied', 'Not found'])('only offers permitted guidance on %s', title => {
  const guide = pageGuide('#/changes', { pageTitle: title })
  render(<PageHelp id="actions" title={title} guide={guide} />)
  fireEvent.click(screen.getByRole('button', { name: 'Help for ' + title }))
  const dialog = screen.getByRole('dialog')
  expect(dialog).toHaveTextContent(guide.description)
  expect(dialog).not.toHaveTextContent(/approval|rollback/i)
  expect(within(dialog).queryByTestId('page-next')).toBeNull()
})

it('keeps the existing guide available for a route without additional steps', () => {
  const guide = pageGuide('#/settings')
  render(<PageHelp id="settings" title="Settings" guide={guide} />)
  fireEvent.click(screen.getByRole('button', { name: 'Help for Settings' }))
  expect(screen.getByRole('dialog')).toHaveTextContent(guide.description)
  expect(screen.queryByTestId('page-next')).toBeNull()
})
