import { render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import App from './App'
import { settleView } from './test/settleView'

// W-19: Changes said "Database changes are disabled in Observation mode"
// twice: in the monitoring strip every page shows, and again under the
// page intro. The strip states it once.

const api = vi.hoisted(() => ({ useAPI: vi.fn() }))

vi.mock('./hooks/useAPI', () => ({
  useAPI: (...args) => api.useAPI(...args),
  withTimeRange: path => path,
}))
vi.mock('./hooks/useLiveEvents', () => ({
  LiveEventsProvider: ({ children }) => children,
  useLiveRefetch: vi.fn(),
}))
vi.mock('./components/Toast', () => ({
  ToastProvider: ({ children }) => children,
  useToast: () => ({ success: vi.fn(), error: vi.fn(), info: vi.fn() }),
}))

const fleet = {
  summary: { emergency_stopped: false },
  databases: [{ id: 7, name: 'orders',
    status: { trust_level: 'observation', connected: true } }],
}
const NOTICE = /no database changes will run in this mode/

describe('Changes in Observation mode', () => {
  beforeEach(() => {
    window.location.hash = '#/changes?database=orders'
    localStorage.clear()
    api.useAPI.mockReset()
    api.useAPI.mockImplementation(url => ({
      data: url === '/api/v1/databases' ? fleet : null,
      loading: false, error: null, refetch: vi.fn(),
    }))
    globalThis.fetch = vi.fn(async url => ({
      ok: true, status: 200,
      json: async () => (String(url).startsWith('/api/v1/auth/me')
        ? { email: 'admin@example.invalid', role: 'admin' } : { mode: 'session' }),
    }))
  })

  afterEach(() => {
    window.location.hash = '#/'
    vi.restoreAllMocks()
  })

  it('states the Observation-mode restriction once', async () => {
    render(<App />)
    await screen.findByTestId('app-loaded')
    await settleView()
    expect(screen.getByTestId('actions-page')).toBeInTheDocument()
    const notices = screen.getAllByText(NOTICE)
    expect(notices).toHaveLength(1)
    expect(screen.getByTestId('monitoring-context')).toHaveTextContent(NOTICE)
  })
})
