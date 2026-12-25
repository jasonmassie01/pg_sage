import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'
import App from './App'

// web-product-01: an investigation's "evidence" links open the cited
// evidence on the Issues page. The dashboard routes on the hash, so a link
// to "#evidence-<id>" would leave Issues for "Page not found"; every
// citation (a fact, a model claim, a proposal's target) and every attempt
// link must keep the route and open what it names.

const EV_FACT = '11111111-1111-4111-8111-111111111111'
const EV_MODEL = '22222222-2222-4222-8222-222222222222'
const EV_TARGET = '33333333-3333-4333-8333-333333333333'
const DETAIL = '/api/v1/databases/orders/investigations/inv-1'

const api = vi.hoisted(() => ({ useAPI: vi.fn() }))
vi.mock('./hooks/useAPI', () => ({ useAPI: (...args) => api.useAPI(...args) }))
vi.mock('./hooks/useLiveEvents', () => ({
  LiveEventsProvider: ({ children }) => children, useLiveRefetch: vi.fn(),
}))
vi.mock('./components/Toast', () => ({
  ToastProvider: ({ children }) => children,
  useToast: () => ({ success: vi.fn(), error: vi.fn(), info: vi.fn() }),
}))

const fleet = {
  summary: { emergency_stopped: false },
  databases: [{ id: 7, name: 'orders', status: { trust_level: 'advisory' } }],
}
const lockCase = {
  id: 'incident:orders:lock_contention:1', source_type: 'incident', source_ids: ['1'],
  database_name: 'orders', title: 'Lock storm', severity: 'critical', state: 'open',
}
const investigation = {
  id: 'inv-1', case_id: lockCase.id, database: 'orders', state: 'concluded',
  trigger_kind: 'lock_blocking', attempt: 2, supersedes: 'inv-0', model_turns: 1,
  summary: {
    family: 'lock_blocking', conclusive: true, root: 'idle_in_tx_holder', missing: [],
    narrative: { claims: [{ text: 'the vacuum ran first', evidence_ids: [EV_MODEL] }] },
  },
}
const evidence = id => ({ id, probe_id: `probe-${id.slice(0, 2)}`,
  capability_state: 'available', observed_at: '2026-09-27T10:00:01Z',
  hash_verified: true, payload: { rows: [] } })
const detail = {
  investigation,
  hypotheses: [{ node: 'idle_in_tx_holder', label: 'idle-in-transaction holder',
    status: 'root_cause', confidence: 0.85, subject: 'pid 4242',
    refutation_probe: 'lock_graph', operator_step: 'End the transaction.',
    support: [{ evidence_id: EV_FACT, text: 'pid 4242 is idle in transaction' }],
    contradict: [] }],
  evidence: [evidence(EV_FACT), evidence(EV_MODEL), evidence(EV_TARGET)],
  evidence_available: true, tombstones: [], chain_verified: true,
}
const proposal = {
  id: 'p-1', state: 'proposed', sql: 'SELECT pg_cancel_backend(4242)',
  evidence_ids: [EV_TARGET],
  target: { pid: 4242, user: 'app', database: 'orders', blocking: 2,
    backend_start: '2026-09-27T09:00:00Z', observed_at: '2026-09-27T10:00:01Z' },
  contract: {}, policy: {},
}

function answer(url) {
  if (url === '/api/v1/databases') return fleet
  if (url === DETAIL) return detail
  if (url === `${DETAIL}/proposals`) return { items: [proposal] }
  if (url?.startsWith('/api/v1/cases')) return { cases: [lockCase] }
  if (url?.startsWith('/api/v1/investigations')) return { items: [investigation] }
  return null
}

// Compile the lazy route once before the jsdom interaction deadline starts.
// The real shell, hash navigation, evidence loading and focus assertions still run.
beforeAll(async () => { await import('./pages/CasesPage') })

const scrolled = vi.fn()

beforeEach(() => {
  localStorage.clear()
  window.location.hash = '#/issues?database=orders'
  Element.prototype.scrollIntoView = scrolled
  api.useAPI.mockImplementation(url => ({ data: answer(url), loading: false,
    error: null, refetch: vi.fn() }))
  globalThis.fetch = vi.fn(async url => {
    if (url === '/api/v1/auth/mode') {
      return { ok: true, status: 200, json: async () => ({ mode: 'session' }) }
    }
    if (url === '/api/v1/auth/me') {
      return { ok: true, status: 200,
        json: async () => ({ email: 'viewer@example.invalid', role: 'viewer' }) }
    }
    return { ok: false, status: 404, json: async () => null, text: async () => '' }
  })
})

afterEach(() => {
  window.location.hash = ''
  delete Element.prototype.scrollIntoView
  scrolled.mockReset()
  vi.restoreAllMocks()
})

async function openInvestigation() {
  render(<App />)
  await screen.findByTestId('app-loaded')
  const article = (await screen.findByText('Lock storm')).closest('article')
  fireEvent.click(within(article).getByTestId('investigation-toggle'))
  return within(article).findByTestId('investigation-detail')
}

// clickAndSettle clicks, then lets a queued hash navigation (jsdom follows
// a fragment link after the click) and the App's hashchange render run.
async function clickAndSettle(element) {
  fireEvent.click(element)
  await act(() => new Promise(resolve => setTimeout(resolve, 50)))
}

describe('Issues investigation evidence links', () => {
  it.each([
    ['an observed fact', EV_FACT],
    ['a model claim', EV_MODEL],
    ['a proposed change target', EV_TARGET],
  ])('opens the evidence %s cites and stays on Issues', async (_, id) => {
    const panel = await openInvestigation()
    await clickAndSettle(within(panel).getAllByTestId(`evidence-link-${id}`)[0])
    expect(window.location.hash).toBe('#/issues?database=orders')
    expect(screen.queryByTestId('not-found')).toBeNull()
    const item = within(panel).getByTestId(`evidence-${id}`)
    expect(item.open).toBe(true)
    expect(scrolled.mock.contexts.at(-1)).toBe(item)
  })

  it('opens an earlier attempt without leaving Issues', async () => {
    const panel = await openInvestigation()
    await clickAndSettle(within(panel).getByRole('button', { name: /open the earlier run/i }))
    expect(window.location.hash).toBe('#/issues?database=orders')
    expect(screen.queryByTestId('not-found')).toBeNull()
    expect(api.useAPI).toHaveBeenCalledWith(
      '/api/v1/databases/orders/investigations/inv-0', expect.any(Number))
  })
})
