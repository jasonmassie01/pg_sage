import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { PageIntro } from './PageIntro'
import { PAGE_INTRO_KEY } from '../lib/pageIntro'

// Height is sampled once per route. Resizing must not close a guide being read.
// PageIntro.test covers narrow phones, storage errors and the full desktop guide.
beforeEach(() => {
  localStorage.removeItem(PAGE_INTRO_KEY)
  vi.stubGlobal('innerHeight', 768)
  vi.stubGlobal('matchMedia', vi.fn(query => ({
    matches: query.includes('max-height') && window.innerHeight <= parseInt(query.split(':')[1]),
    addEventListener: vi.fn(), removeEventListener: vi.fn(),
  })))
})
afterEach(() => {
  localStorage.removeItem(PAGE_INTRO_KEY)
  vi.unstubAllGlobals()
})

it('reserves short screens for work, retaining keyboard access to the guide', () => {
  const view = route => <PageIntro route={route}
    guide={{ title: 'Review', description: 'Check the next decision.' }} />
  const ui = render(view('#/review'))
  const toggle = () => screen.getByRole('button', { name: 'About this page' })
  expect(toggle()).toHaveAttribute('aria-expanded', 'false')
  expect(screen.queryByTestId('postgres-meme')).toBeNull()
  toggle().focus()
  fireEvent.click(toggle())
  expect(toggle()).toHaveFocus()
  expect(screen.queryByTestId('postgres-meme')).toBeNull()
  expect(toggle()).toHaveAttribute('aria-expanded', 'true')
  expect(screen.getByText('Check the next decision.')).toBeVisible()
  ui.rerender(view('#/review?db=other'))
  expect(toggle()).toHaveAttribute('aria-expanded', 'true')
  ui.rerender(view('#/inbox'))
  expect(toggle()).toHaveAttribute('aria-expanded', 'false')
})
