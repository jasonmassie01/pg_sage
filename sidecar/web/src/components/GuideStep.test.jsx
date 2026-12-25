import { render, screen, fireEvent, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { ROUTES, canSee } from '../routes'
import { PageHelp } from './PageHelp'
import { PageIntro } from './PageIntro'
import { pageGuide } from './pageGuide'

// Each view owns its own toggle. The browser covers hotkeys, focus and resize.
const signedIn = ROUTES.filter(route => canSee(route, { role: 'admin' }, false))

it.each(signedIn)('provides the same next step on phone and desktop for $id', route => {
  const path = '#' + route.path
  const guide = pageGuide(path)
  render(<>
    <PageHelp id={route.id} title={route.title} guide={guide} role="admin" />
    <PageIntro route={path} guide={guide} role="admin" />
  </>)
  const toggle = screen.getByTestId('page-intro-toggle')
  if (toggle.getAttribute('aria-expanded') === 'false') fireEvent.click(toggle)
  const desktop = within(screen.getByTestId('tab-introduction')).getByTestId('page-next')
  expect(desktop).toHaveTextContent(/\w+ .{26,}/)
  expect(desktop.textContent).not.toBe(guide.description)
  fireEvent.click(screen.getByRole('button', { name: 'Help for ' + route.title }))
  const phone = within(screen.getByRole('dialog')).getByTestId('page-next')
  expect(phone.textContent).toBe(desktop.textContent)
})

it.each([
  ['actions', '#/changes', /operator/i],
  ['inbox', '#/', /operator/i],
  ['review', '#/review', /operator/i],
  ['autonomy', '#/autonomy', /admin/i],
  ['facts', '#/facts', /evidence/i],
  ['runbooks', '#/advanced/runbooks', /version/i],
])('a viewer can hand off %s without assuming authority', (id, path, owner) => {
  const guide = pageGuide(path)
  render(<PageHelp id={id} title={guide.title} guide={guide} role="viewer" />)
  fireEvent.click(screen.getByRole('button', { name: 'Help for ' + guide.title }))
  expect(screen.getByTestId('page-next')).toHaveTextContent(owner)
  expect(screen.getByRole('dialog')).not.toHaveTextContent(/approve waiting|before changing/i)
})

it.each(['Access denied', 'Page not found'])('hides the route task on desktop for %s', title => {
  const guide = { title, description: 'Check access.' }
  render(<PageIntro route="#/users" guide={guide} role="admin" />)
  const button = screen.getByTestId('page-intro-toggle')
  if (button.getAttribute('aria-expanded') === 'false') fireEvent.click(button)
  expect(screen.getByTestId('tab-introduction')).toHaveTextContent('Check access.')
  expect(screen.queryByTestId('page-next')).toBeNull()
})
