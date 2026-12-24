import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import App from './App'
import { settleView } from './test/settleView'

// ux-10b: the header scope is "all", a tag scope (?tag=, read by the pages
// that support it) or one database (?database= links). A link naming a
// database the user cannot see falls back to "all" with a notice. Pages are
// stubbed to report the scope they were given. No concurrent access tests:
// the picker's request races are covered in DatabasePicker.test.jsx.

const api = vi.hoisted(() => ({ useAPI: vi.fn() }))
vi.mock('./hooks/useAPI', () => ({ useAPI: (...args) => api.useAPI(...args) }))
vi.mock('./hooks/useLiveEvents', () => ({
  LiveEventsProvider: ({ children }) => children,
  useLiveRefetch: vi.fn(),
}))
vi.mock('./components/Toast', () => ({
  ToastProvider: ({ children }) => children,
  useToast: () => ({ success: vi.fn(), error: vi.fn(), info: vi.fn() }),
}))
vi.mock('./pages/CasesPage', () => ({
  CasesPage: ({ database }) => <div data-testid="cases-page">cases:{database}</div>,
}))
vi.mock('./pages/ValuePage', () => ({
  ValuePage: ({ database }) => <div data-testid="value-page">value:{database}</div>,
}))
vi.mock('./pages/DatabasesPage', () => ({
  DatabasesPage: ({ scopeTag }) => <div data-testid="fleet-page">fleet:{scopeTag || '-'}</div>,
}))
vi.mock('./pages/InboxPage', () => ({
  InboxPage: ({ database }) => <div data-testid="inbox-page">inbox:{database}</div>,
}))
vi.mock('./components/onboarding/OnboardingPanel', () => ({ OnboardingPanel: () => null }))
vi.mock('./components/onboarding/FirstLookPanel', () => ({ FirstLookPanel: () => null }))

const names = ['orders', 'billing', 'payments', 'payroll', 'search', 'reports', 'audit', 'ml']
// The Fleet page is admin-only, so the scope walk signs in as an admin.
const me = { role: 'admin' }
let fleet = { summary: {}, databases: names.map((name, i) => ({ id: i + 1, name,
  status: { trust_level: 'advisory' } })) }

function mockFetch() {
  globalThis.fetch = vi.fn(async url => {
    if (url === '/api/v1/auth/mode') {
      return { ok: true, status: 200, json: async () => ({ mode: 'session' }) }
    }
    if (url === '/api/v1/auth/me') {
      return { ok: true, status: 200,
        json: async () => ({ email: 'admin@example.com', role: me.role }) }
    }
    if (String(url).startsWith('/api/v1/databases?')) {
      const q = new URL(url, 'http://x').searchParams.get('q') || ''
      const rows = names.filter(n => n.includes(q)).map(name => ({ name }))
      return { ok: true, status: 200, json: async () => ({ databases: rows, total: rows.length,
        next_cursor: '' }) }
    }
    return { ok: false, status: 404, json: async () => null, text: async () => '' }
  })
}

beforeEach(() => {
  me.role = 'admin'
  localStorage.clear()
  fleet = { summary: {}, databases: names.map((name, i) => ({ id: i + 1, name,
    status: { trust_level: 'advisory' } })) }
  api.useAPI.mockReset()
  api.useAPI.mockImplementation(url => ({ data: url === '/api/v1/databases' ? fleet : null,
    loading: false, error: null, refetch: vi.fn() }))
  mockFetch()
})
afterEach(() => {
  window.location.hash = ''
  vi.restoreAllMocks()
})

async function open(hash) {
  window.location.hash = hash
  render(<App />)
  await screen.findByTestId('app-loaded')
  await settleView()
}

const scope = () => screen.getByRole('combobox', { name: 'Database scope' })
const go = hash => act(() => {
  window.location.hash = hash
  window.dispatchEvent(new HashChangeEvent('hashchange'))
})

describe('App scope links', () => {
  it('falls back to all with a notice for a database the user cannot see', async () => {
    localStorage.setItem('pg_sage_db', 'orders')
    await open('#/cases?database=ghost')
    expect(screen.getByTestId('cases-page')).toHaveTextContent('cases:all')
    expect(screen.getByTestId('scope-notice')).toHaveTextContent(
      'ghost is not a database you can see. Showing all databases.')
    expect(scope()).toHaveValue('All databases')
  })

  it('makes no claim while the inventory is still loading', async () => {
    api.useAPI.mockImplementation(() => ({ data: null, loading: true, error: null,
      refetch: vi.fn() }))
    await open('#/cases?database=ghost')
    expect(screen.queryByTestId('scope-notice')).toBeNull()
  })

  it('opens a visible linked database without a notice', async () => {
    await open('#/cases?database=billing')
    expect(screen.getByTestId('cases-page')).toHaveTextContent('cases:billing')
    expect(screen.queryByTestId('scope-notice')).toBeNull()
  })
})

describe('App scope transitions', () => {
  it.each(['database=orders&', ''])('drops record IDs on database switch (%s)', async prefix => {
    localStorage.setItem('pg_sage_db', 'orders')
    await open('#/issues?' + prefix
      + 'finding=17&investigation=abc&action=1&queue=2&source=forecast')
    fireEvent.focus(scope())
    fireEvent.change(scope(), { target: { value: 'payroll' } })
    await waitFor(() => expect(screen.getAllByRole('option').map(o => o.textContent))
      .toContain('payroll'))
    fireEvent.keyDown(scope(), { key: 'Enter' })
    await waitFor(() => expect(screen.getByTestId('cases-page')).toHaveTextContent('cases:payroll'))
    expect(window.location.hash).toBe('#/issues?source=forecast')
  })

  it('goes all, tag, one database and back to all with no leftovers', async () => {
    await open('#/manage-databases')
    expect(screen.getByTestId('fleet-page')).toHaveTextContent('fleet:-')

    // A tag scope: Fleet reads it; a page without tag support says so.
    fireEvent.focus(scope())
    fireEvent.change(scope(), { target: { value: 'tag:tier=prod' } })
    fireEvent.click(await screen.findByRole('option',
      { name: 'All databases tagged tier=prod' }))
    await waitFor(() => expect(window.location.hash).toBe('#/manage-databases?tag=tier%3Dprod'))
    expect(screen.getByTestId('fleet-page')).toHaveTextContent('fleet:tier=prod')
    expect(scope()).toHaveValue('tag:tier=prod')
    // ux-11: #/value redirects to the ledger's Value section, tag kept.
    go('#/value?tag=tier%3Dprod')
    expect(screen.getByTestId('needs-one-database')).toHaveTextContent(
      'This page needs one database')
    expect(screen.queryByTestId('value-page')).toBeNull()

    // One database: the tag leaves the hash and the page renders it.
    fireEvent.focus(scope())
    fireEvent.change(scope(), { target: { value: 'payroll' } })
    await waitFor(() => expect(screen.getAllByRole('option').map(o => o.textContent))
      .toContain('payroll'))
    fireEvent.keyDown(scope(), { key: 'Enter' })
    await waitFor(() => expect(screen.getByTestId('value-page')).toHaveTextContent(
      'value:payroll'))
    expect(window.location.hash).toBe('#/ledger?section=value')
    expect(screen.queryByTestId('needs-one-database')).toBeNull()

    // Back to all.
    fireEvent.focus(scope())
    fireEvent.click(await screen.findByRole('option', { name: 'All databases' }))
    await waitFor(() => expect(screen.getByTestId('value-page')).toHaveTextContent(
      'value:all'))
    expect(scope()).toHaveValue('All databases')
    expect(screen.queryByTestId('needs-one-database')).toBeNull()
    expect(screen.queryByTestId('scope-notice')).toBeNull()
  })

  it('clears a tag scope from the needs-one-database notice', async () => {
    await open('#/value?tag=tier%3Dprod')
    fireEvent.click(screen.getByRole('button', { name: 'Show all databases' }))
    await waitFor(() => expect(screen.getByTestId('value-page')).toHaveTextContent(
      'value:all'))
    expect(window.location.hash).toBe('#/ledger?section=value')
  })

  it('says no databases yet with the add-database link for an empty fleet', async () => {
    fleet = { summary: {}, databases: [] }
    await open('#/value')
    expect(screen.queryByRole('combobox', { name: 'Database scope' })).toBeNull()
    const empty = screen.getByTestId('scope-empty')
    expect(empty).toHaveTextContent('No databases yet')
    expect(empty.querySelector('a')).toHaveAttribute('href', '#/manage-databases')
  })

  it('asks a non-admin to have a database added, with no link they cannot open', async () => {
    me.role = 'viewer'
    fleet = { summary: {}, databases: [] }
    await open('#/value')
    const empty = screen.getByTestId('scope-empty')
    expect(empty).toHaveTextContent('No databases yet. Ask an admin to add one.')
    expect(empty.querySelector('a')).toBeNull()
  })

  it('links the tagged databases only for an admin', async () => {
    me.role = 'operator'
    await open('#/value?tag=tier%3Dprod')
    expect(screen.getByTestId('needs-one-database')).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'List the tagged databases' })).toBeNull()
  })
})

describe('review links share the global authorization scope', () => {
  it('removes the investigation handle on a scope change', async () => {
    await open('#/review?db=orders&run=9')
    const record = '/api/v1/databases/orders/review/runs/9'
    expect(api.useAPI.mock.calls.some(([url]) => url === record)).toBe(true)
    fireEvent.focus(scope())
    fireEvent.change(scope(), { target: { value: 'billing' } })
    fireEvent.click(await screen.findByRole('option', { name: 'billing' }))
    await waitFor(() => expect(window.location.hash).toBe('#/advanced/checkup'))
    const urls = api.useAPI.mock.calls.map(([url]) => url)
    expect(urls.some(url => url?.includes('/billing/review/runs/'))).toBe(false)
  })

  it('aligns the grade request and header, then lets the operator change database', async () => {
    await open('#/review?db=orders')
    expect(scope()).toHaveValue('orders')
    expect(api.useAPI).toHaveBeenCalledWith('/api/v1/databases/orders/review/grade', 60000)
    fireEvent.focus(scope())
    fireEvent.change(scope(), { target: { value: 'billing' } })
    fireEvent.click(await screen.findByRole('option', { name: 'billing' }))
    await waitFor(() => expect(window.location.hash).toBe('#/advanced/checkup'))
    expect(scope()).toHaveValue('billing')
    expect(api.useAPI).toHaveBeenCalledWith('/api/v1/databases/billing/review/grade', 60000)
  })

  it('prevents a hidden or secondary db parameter from overriding the scoped link', async () => {
    await open('#/review?db=hidden')
    expect(scope()).toHaveValue('All databases')
    expect(screen.getByText(/hidden is not a database you can see/)).toBeInTheDocument()
    go('#/review?database=reports&db=hidden')
    expect(scope()).toHaveValue('reports')
    expect(api.useAPI).toHaveBeenCalledWith('/api/v1/databases/reports/review/grade', 60000)
    expect(api.useAPI.mock.calls.some(([url]) => url?.includes('/hidden/'))).toBe(false)
  })
})

// Exercise the shell, hash router and real ReviewPage together. The record component
// alone cannot see database selectors discarded by the shell's alias normalization.
const pinnedReads = () => [...new Set(api.useAPI.mock.calls.map(([url]) => url)
  .filter(url => url?.includes('/review/')))]

describe('pinned investigation links', () => {
  beforeEach(() => {
    localStorage.setItem('pg_sage_db', 'billing')
    api.useAPI.mockImplementation(url => ({
      data: url === '/api/v1/databases' ? fleet
        : url?.includes('/review/runs/') ? { run_id: 9, state: 'queued' } : null,
      loading: false, error: null, refetch: vi.fn(),
    }))
  })

  it.each([
    'db=orders&db=reports',
    'db=orders&db=orders',
    'db=orders&db=hidden',
    'db=orders&db=',
    'db=orders&database=reports',
    'database=orders&db=orders',
    'database=orders&db=hidden',
    'database=&db=orders',
    'database=orders&database=reports',
    'database=orders&%64b=hidden',
    'db=orders&note=a?b&database=reports',
  ])('rejects an ambiguous target without replacing the saved scope for %s', async query => {
    await open('#/review?run=9&' + query)
    expect(pinnedReads()).toEqual([])
    expect(screen.getByText(/Invalid investigation link/)).toBeVisible()
    expect(screen.queryByTestId('deep-review')).toBeNull()
    expect(scope()).toHaveValue('billing')
    expect(localStorage.getItem('pg_sage_db')).toBe('billing')
  })

  it.each(['db', 'database'])('opens just the record selected by one %s', async key => {
    await open('#/review?' + key + '=orders&run=9')
    expect(pinnedReads()).toEqual(['/api/v1/databases/orders/review/runs/9'])
    expect(scope()).toHaveValue('orders')
    expect(screen.getByTestId('deep-review')).toHaveTextContent('Deep Review #9')
    expect(screen.getByRole('link', { name: 'Latest review' }))
      .toHaveAttribute('href', '#/review?db=orders')
    expect(screen.queryByRole('button', { name: /investigation/i })).toBeNull()
  })

  it.each(['db=hidden', 'database=hidden', 'db=', 'database=', ''])(
    'never opens a saved database as a substitute for %s', async query => {
      await open('#/review?run=9&' + query)
      expect(pinnedReads()).toEqual([])
      expect(screen.getByText(/Invalid investigation link/)).toBeVisible()
    },
  )

  it('clears an ambiguous pin on picker selection without transferring the run', async () => {
    await open('#/review?database=orders&db=reports&run=9')
    fireEvent.focus(scope())
    fireEvent.change(scope(), { target: { value: 'payroll' } })
    fireEvent.click(await screen.findByRole('option', { name: 'payroll' }))
    await waitFor(() => expect(window.location.hash).toBe('#/advanced/checkup'))
    await waitFor(() => expect(pinnedReads()).toContain('/api/v1/databases/payroll/review/grade'))
    expect(pinnedReads().some(url => url.includes('/runs/'))).toBe(false)
    expect(scope()).toHaveValue('payroll')
  })

  it.each(['db', 'database'])('clears combined issue and review pins from %s', async key => {
    await open('#/review?' + key + '=orders&run=9&plan=3&queue=4&action=6&evidence=8&tab=notes')
    expect(screen.getByTestId('deep-review')).toHaveTextContent('Deep Review #9')
    api.useAPI.mockClear()
    fireEvent.focus(scope())
    fireEvent.change(scope(), { target: { value: 'payroll' } })
    fireEvent.click(await screen.findByRole('option', { name: 'payroll' }))
    await waitFor(() => expect(window.location.hash).toBe('#/advanced/checkup?tab=notes'))
    await waitFor(() => expect(pinnedReads()).toContain('/api/v1/databases/payroll/review/grade'))
    expect(pinnedReads()).not.toContain('/api/v1/databases/payroll/review/runs/9')
  })

  it('drops the earlier record on navigation to conflicting aliases', async () => {
    await open('#/review?database=orders&run=9')
    expect(screen.getByTestId('deep-review')).toHaveTextContent('Deep Review #9')
    api.useAPI.mockClear()
    go('#/review?db=billing&database=reports&run=9')
    expect(pinnedReads()).toEqual([])
    expect(screen.getByText(/Invalid investigation link/)).toBeVisible()
    expect(screen.queryByTestId('deep-review')).toBeNull()
    expect(scope()).toHaveValue('orders')
  })
})

it('drops the exact observation and its fleet-wide tab when switching target', async () => {
  await open('#/manage-databases?tab=discovered&registration_id=42')
  fireEvent.focus(scope())
  fireEvent.change(scope(), { target: { value: 'payroll' } })
  await waitFor(() => expect(screen.getAllByRole('option').map(o => o.textContent))
    .toContain('payroll'))
  fireEvent.keyDown(scope(), { key: 'Enter' })
  await waitFor(() => expect(window.location.hash).toBe('#/manage-databases'))
})

describe('database links with only one visible target', () => {
  beforeEach(() => {
    localStorage.setItem('pg_sage_db', 'orders')
    fleet = { summary: { total_databases: 1 },
      databases: [{ id: 1, name: 'orders', status: { trust_level: 'advisory' } }] }
  })

  it.each(['/', '/ledger', '/review', '/database', '/changes', '/advanced/checkup'])(
    'never substitutes the only active database for a stale %s handoff', async path => {
      await open('#' + path + '?database=retired')
      expect(screen.getByTestId('scope-notice')).toHaveTextContent(/retired/)
      expect(screen.getByTestId('database-link-unavailable'))
        .toHaveTextContent(/choose a database/i)
      expect(screen.queryByTestId('inbox-page')).toBeNull()
      expect(screen.queryByTestId('ledger-page')).toBeNull()
      expect(screen.queryByTestId('db-summary')).toBeNull()
      expect(screen.queryByTestId('actions-page')).toBeNull()
      expect(pinnedReads()).toEqual([])
      expect(localStorage.getItem('pg_sage_db')).toBe('orders')
    })

  it.each(['/', '/ledger', '/review', '/database', '/changes', '/advanced/checkup'])('rejects duplicates on %s', async path => {
    await open('#' + path + '?database=orders&database=retired')
    expect(screen.getByTestId('database-link-unavailable')).toBeVisible()
    expect(screen.queryByTestId('inbox-page')).toBeNull()
    expect(screen.queryByTestId('ledger-page')).toBeNull()
    expect(pinnedReads()).toEqual([])
  })

  it('does not open a previously verified review after inventory goes offline', async () => {
    const retry = vi.fn()
    api.useAPI.mockImplementation(url => url === '/api/v1/databases'
      ? { data: fleet, error: 'Inventory offline', refetch: retry }
      : { data: null, error: null, refetch: vi.fn() })
    await open('#/review?database=orders')
    expect(pinnedReads()).toEqual([])
    const warning = screen.getByTestId('database-link-unavailable')
    expect(warning).toHaveTextContent(/inventory/i)
    fireEvent.click(warning.querySelector('button'))
    expect(retry).toHaveBeenCalledTimes(1)
  })
})

it.each(['trust', 'autonomy'])('never substitutes a retired %s destination', async path => {
  fleet = { summary: { total_databases: 1 }, databases: [fleet.databases[0]] }
  await open('#/' + path + '?database=retired')
  expect(screen.getByTestId('database-link-unavailable')).toBeVisible()
  expect(screen.getByRole('link', { name: 'Open orders' }))
    .toHaveAttribute('href', '#/autonomy?database=orders')
  const trust = api.useAPI.mock.calls.filter(([url]) => url?.startsWith('/api/v1/trust'))
  expect(trust.length).toBeGreaterThan(0)
  for (const request of trust) expect(request).toEqual(['/api/v1/trust?database=orders', 60000])
  expect(screen.queryByTestId('trust-page')).toBeNull()
  expect(fetch.mock.calls.filter(([, init]) => init?.method === 'POST')).toEqual([])
})

describe('repairing unsafe or ambiguous handoffs', () => {
  it.each(['/', '/ledger', '/database'])('rejects the Review shorthand on %s', async path => {
    await open('#' + path + '?db=orders')
    expect(screen.getByTestId('database-link-unavailable')).toBeVisible()
    expect(screen.queryByTestId('inbox-page')).toBeNull()
    expect(screen.queryByTestId('ledger-page')).toBeNull()
    fireEvent.focus(scope())
    fireEvent.change(scope(), { target: { value: 'payroll' } })
    fireEvent.click(await screen.findByRole('option', { name: 'payroll' }))
    await waitFor(() => expect(window.location.hash).toBe('#' + path))
    expect(scope()).toHaveValue('payroll')
  })

  it.each(['/', '/ledger', '/review', '/database', '/changes', '/advanced/checkup'])('offers a fresh %s link', async path => {
    fleet = { summary: { total_databases: 1 }, databases: [fleet.databases[0]] }
    await open('#' + path + '?database=retired&plan=9&action=4&evidence=old')
    const replacement = screen.getByRole('link', { name: 'Open orders' })
    const next = path === '/review' ? '/advanced/checkup' : path
    expect(replacement).toHaveAttribute('href', '#' + next + '?database=orders')
    expect(pinnedReads()).toEqual([])
  })

  it.each(['.', '..', 'all'])('never opens the reserved name %s as a target', async name => {
    fleet = { summary: { total_databases: 1 }, databases: [{ name }] }
    await open('#/review?db=' + name)
    expect(screen.getByTestId('database-link-unavailable')).toBeVisible()
    expect(screen.queryByRole('link', { name: 'Open ' + name })).toBeNull()
    expect(pinnedReads()).toEqual([])
  })
})

it.each(['/review', '/ledger', '/database'])(
  'does not use a stored target on %s before the inventory is ready', async path => {
    localStorage.setItem('pg_sage_db', 'orders')
    api.useAPI.mockImplementation(url => ({
      data: null, error: url === '/api/v1/databases' ? 'Inventory offline' : null,
      loading: false, refetch: vi.fn(),
    }))
    await open('#' + path)
    expect(screen.getByTestId('database-link-unavailable')).toHaveTextContent(/inventory/i)
    expect(screen.queryByTestId('ledger-page')).toBeNull()
    expect(screen.queryByTestId('db-summary')).toBeNull()
      expect(screen.queryByTestId('actions-page')).toBeNull()
    expect(pinnedReads()).toEqual([])
  })

describe('query database changes', () => {
  async function select(name) {
    fireEvent.focus(scope())
    fireEvent.change(scope(), { target: { value: name } })
    fireEvent.click(await screen.findByRole('option', { name }))
    await settleView()
  }

  it.each(['', '&database=orders'])(
    'returns to Workload without ever requesting the same id after switching %s', async suffix => {
      localStorage.setItem('pg_sage_db', 'orders')
      await open('#/query?queryid=42' + suffix)
      expect(api.useAPI).toHaveBeenCalledWith('/api/v1/queries/42?database=orders', 60000)
      await select('billing')
      expect(window.location.hash).toBe('#/queries?database=billing')
      expect(scope()).toHaveValue('billing')
      expect(api.useAPI.mock.calls.some(([url]) =>
        String(url).startsWith('/api/v1/queries/42?database=billing'))).toBe(false)
    })

  it('binds a bare query when the user selects a database for the first time', async () => {
    await open('#/query?queryid=-42')
    expect(await screen.findByTestId('query-detail-pick')).toBeInTheDocument()
    await select('billing')
    expect(window.location.hash).toBe('#/query?queryid=-42&database=billing')
    expect(api.useAPI).toHaveBeenCalledWith('/api/v1/queries/-42?database=billing', 60000)
  })
})

it.each(['queryid=42&database=orders&database=audit', 'queryid=oops&database=orders'])(
  'does not let a rejected query link change the picker %s', async params => {
    localStorage.setItem('pg_sage_db', 'billing')
    await open('#/query?' + params)
    expect(await screen.findByText(/invalid query link|no valid query ID/i)).toBeInTheDocument()
    expect(scope()).toHaveValue('billing')
    expect(localStorage.getItem('pg_sage_db')).toBe('billing')
    expect(api.useAPI.mock.calls.some(([url]) =>
      String(url).startsWith('/api/v1/queries/'))).toBe(false)
  })
