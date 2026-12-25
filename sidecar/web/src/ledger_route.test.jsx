import { render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import App from './App'
import { settleView } from './test/settleView'

// web-product-10: the Outcome ledger is titled once, by the header. The
// page used to add its own h1 with the same text, so the title showed
// twice and heading navigation listed two identical level-1 headings.

const api = vi.hoisted(() => ({ useAPI: vi.fn() }))

vi.mock('./hooks/useAPI', () => ({
  useAPI: (...args) => api.useAPI(...args),
}))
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
  databases: [{ id: 7, name: 'orders', status: { trust_level: 'advisory' } }],
}

describe('Ledger route', () => {
  beforeEach(() => {
    window.location.hash = '#/ledger'
    localStorage.clear()
    api.useAPI.mockReset()
    api.useAPI.mockImplementation(url => ({
      data: url === '/api/v1/databases' ? fleet
        : url?.startsWith('/api/v1/outcomes') ? { rows: [], total: 0 } : null,
      loading: false, error: null, refetch: vi.fn(),
    }))
    globalThis.fetch = vi.fn().mockResolvedValue({
      ok: true, json: async () => ({ email: 'viewer@example.com', role: 'viewer' }),
    })
  })

  afterEach(() => {
    window.location.hash = '#/'
    vi.restoreAllMocks()
  })

  it('has exactly one level-1 heading, the header title', async () => {
    render(<App />)
    await screen.findByTestId('app-loaded')
    await settleView()
    expect(screen.getByTestId('ledger-page')).toBeInTheDocument()
    const titles = screen.getAllByRole('heading', { level: 1 })
    expect(titles).toHaveLength(1)
    expect(titles[0]).toHaveTextContent('Outcome ledger')
    expect(screen.getByTestId('ledger-page')).toHaveTextContent('What pg_sage changed')
  })
})
