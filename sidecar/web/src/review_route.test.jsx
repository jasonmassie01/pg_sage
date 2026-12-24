import { act, fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import App from './App'
import { ROUTES, findRoute, routeHref } from './routes'
import { gradedRun, gradePayload } from './test/reviewFixtures'

// review-01b: Review is a page at #/review, for every role, and
// #/review?db=<name> opens that database's review. Since 2.7.0 it is an
// Operate nav entry (the walkthrough could not find it from the grade chips
// alone); without ?db= it opens the database picked in the header. No
// concurrent access tests: one render of the app shell.

const api = vi.hoisted(() => ({ useAPI: vi.fn() }))
vi.mock('./hooks/useAPI', () => ({ useAPI: (...args) => api.useAPI(...args) }))
vi.mock('./hooks/useLiveEvents', () => ({
  LiveEventsProvider: ({ children }) => children,
  useLiveRefetch: vi.fn(),
}))
vi.mock('./components/Toast', () => ({
  ToastProvider: ({ children }) => children,
  useToast: () => ({ success: vi.fn(), error: vi.fn() }),
}))

const fleet = {
  summary: { emergency_stopped: false },
  databases: [{ id: 7, name: 'orders', status: { trust_level: 'advisory' } },
    { id: 8, name: 'billing', status: { trust_level: 'advisory' } }],
}

describe('Review route', () => {
  beforeEach(() => {
    localStorage.clear()
    globalThis.fetch = vi.fn(async url => {
      const body = String(url).startsWith('/api/v1/auth/me')
        ? { id: 1, email: 'v@x.test', role: 'viewer' } : {}
      return { ok: true, status: 200, json: async () => body,
        text: async () => JSON.stringify(body) }
    })
    api.useAPI.mockReset()
    api.useAPI.mockImplementation(url => ({
      data: url === '/api/v1/databases' ? fleet
        : String(url).includes('/review/grade') ? gradePayload()
          : url === '/api/v1/inbox/count' ? { total: 0 } : null,
      loading: false, error: null, refetch: vi.fn(),
    }))
  })

  it('is registered for every role, in the Operate nav', () => {
    const route = ROUTES.find(r => r.id === 'review')
    expect(route).toMatchObject({ path: '/advanced/checkup', title: 'Check-up' })
    expect(route.navGroup).toBe('operate')
    expect(route.testId).toBe('nav-review')
    expect(route.roles).toBeUndefined()
    expect(routeHref(route)).toBe('#/advanced/checkup')
    expect(findRoute('#/advanced/checkup?database=orders')).toBe(route)
    expect(findRoute('#/review?db=orders')).toBe(route)
  })

  // A reload of a review link renders before the inventory answers. The link
  // must wait for it, and a failed read must blame the list, not the link.
  describe('review links wait for the inventory', () => {
    const inventory = vi.hoisted(() => ({ state: 'loading', refetch: null }))
    beforeEach(() => {
      inventory.refetch = vi.fn()
      api.useAPI.mockImplementation(url => {
        if (url === '/api/v1/databases') {
          if (inventory.state === 'loaded') {
            return { data: fleet, loading: false, error: null, refetch: inventory.refetch }
          }
          return { data: null, loading: inventory.state === 'loading',
            error: inventory.state === 'failed' ? 'HTTP 503' : null,
            refetch: inventory.refetch }
        }
        return { data: String(url).includes('/review/runs/9') ? { run_id: 9, state: 'concluded' }
          : String(url).includes('/review/grade') ? gradePayload() : null,
        loading: false, error: null, refetch: vi.fn() }
      })
    })
    const reviewReads = () => api.useAPI.mock.calls.map(([url]) => String(url))
      .filter(url => url.includes('/review/'))

    it.each(['#/review?db=orders&run=9', '#/review?db=orders',
      '#/advanced/checkup?database=orders&run=9', '#/advanced/checkup?database=orders'])(
      'shows loading, not a verdict on %s, then the review', async hash => {
        inventory.state = 'loading'
        window.location.hash = hash
        const view = render(<App />)
        // The route chunk can suspend before it mounts. Hold the inventory open
        // across that real import and check both sides of the mount.
        await screen.findByTestId('app-loaded')
        expect(screen.queryByText(/Invalid investigation link|Select a database/)).toBeNull()
        expect(reviewReads()).toEqual([])
        await act(async () => { await vi.dynamicImportSettled() })
        expect(await screen.findByText('Loading the database list…')).toBeInTheDocument()
        expect(screen.queryByText(/Invalid investigation link/)).toBeNull()
        expect(screen.queryByText(/Select a database/)).toBeNull()
        expect(reviewReads()).toEqual([])
        inventory.state = 'loaded'
        view.rerender(<App />)
        if (hash.includes('run=9')) {
          expect(await screen.findByTestId('deep-review')).toHaveTextContent('Deep Review #9')
        } else {
          expect(await screen.findByTestId('grade-card')).toBeInTheDocument()
        }
        expect(reviewReads().every(url => url.includes('/databases/orders/'))).toBe(true)
      })

    it('says the database list failed, with Retry, when the inventory read fails', async () => {
      inventory.state = 'failed'
      window.location.hash = '#/review?db=orders&run=9'
      render(<App />)
      expect(await screen.findByText(/The database list could not be read: HTTP 503/))
        .toBeInTheDocument()
      expect(screen.queryByText(/Invalid investigation link/)).toBeNull()
      expect(reviewReads()).toEqual([])
      const before = inventory.refetch.mock.calls.length
      // One failure, one Retry: the shell's monitoring note carries no second one.
      fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
      expect(inventory.refetch.mock.calls.length).toBe(before + 1)
    })
  })

  it('keeps an orders grade off the billing page and does not mark it read', async () => {
    window.location.hash = '#/review?db=billing'
    render(<App />)
    expect(await screen.findByText(/identifies a different database/)).toBeInTheDocument()
    expect(screen.queryByTestId('grade-card')).toBeNull()
    expect(fetch.mock.calls.some(([url]) => String(url).includes('/viewed'))).toBe(false)
  })

  it('renders the Review page of the database named in ?db=', async () => {
    window.location.hash = '#/review?db=billing'
    const original = api.useAPI.getMockImplementation()
    api.useAPI.mockImplementation(url => {
      const response = original(url)
      if (url === '/api/v1/databases/billing/review/grade') response.data = gradePayload({
        latest: gradedRun(12, { database: 'billing' }),
        previous: gradedRun(11, { database: 'billing' }),
      })
      return response
    })
    render(<App />)
    expect(await screen.findByTestId('grade-card')).toBeInTheDocument()
    expect(screen.getByTestId('nav-review')).toHaveAttribute('aria-current', 'page')
    expect(api.useAPI).toHaveBeenCalledWith('/api/v1/databases/billing/review/grade',
      expect.any(Number))
  })
})
