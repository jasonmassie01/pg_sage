import { render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { planHref as reviewPlanHref } from '../../lib/review'
import { planHref } from './plans'
import { PlansTab } from './PlansTab'
import { canonicalRoute } from '../../routes'

// W-16: links the dashboard writes use the canonical Changes route, not the
// /actions alias the router redirects. No concurrent access tests: pure
// functions and one render.

vi.mock('../../hooks/useAPI', () => ({
  useAPI: () => ({ data: null, loading: true, error: null, refetch: vi.fn() }),
}))

afterEach(() => { window.location.hash = '' })

describe('plan links', () => {
  it('use the canonical #/changes route', () => {
    for (const href of [planHref(7, 'orders'), planHref(7, ''),
      reviewPlanHref(1, 'orders')]) {
      expect(href.startsWith('#/changes?tab=plans&plan=')).toBe(true)
      const route = href.slice(1)
      expect(canonicalRoute(route)).toBe(route)
    }
  })

  it('point All plans at the canonical route', () => {
    window.location.hash = '#/changes?tab=plans&plan=7&database=orders'
    render(<PlansTab database="orders" />)
    expect(screen.getByRole('link', { name: 'All plans' }))
      .toHaveAttribute('href', '#/changes?tab=plans')
  })
})
