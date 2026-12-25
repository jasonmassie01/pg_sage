import { fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { useAPI } from '../../hooks/useAPI'
import { AutonomyHub } from './AutonomyHub'

vi.mock('../../hooks/useAPI', () => ({ useAPI: vi.fn() }))
const row = (cls, mode, reason, extra = {}) => ({
  family: 'hygiene', kind: 'self_initiated', class: cls, level: 'L1', effective: 'L1',
  cap: 'L3', evidence: {}, mode, mode_because: reason ? [reason] : [], ...extra,
})
const quiet = () => Array.from({ length: 36 }, (_, i) =>
  row(i ? `task_${i}` : 'vacuum', 'observes', 'trust ceiling observation'))
const pending = { id: 'unique', from: 'L1', to: 'L2' }
const api = (rows, options = {}) => ({
  data: { enforced: true, databases: [{ database: 'orders', rows }] },
  refetch: vi.fn(), ...options,
})
const hub = (role = 'viewer', database = 'orders') => (
  <AutonomyHub database={database} user={{ role }} />
)
const answer = () => screen.getByTestId('autonomy-answer')
const handoff = () => screen.getByTestId('autonomy-handoff')
const overview = () => within(screen.getByTestId('autonomy-overview'))
const button = name => screen.getByRole('button', { name })
const find = () => screen.getByRole('searchbox', { name: 'Find a class' })
const changes = () => globalThis.fetch.mock.calls.filter(([, req]) =>
  req?.method && req.method !== 'GET')
let state

beforeEach(() => {
  state = api(quiet())
  useAPI.mockImplementation(path => path.startsWith('/api/v1/trust') ? state : {})
  vi.stubGlobal('fetch', vi.fn(async () => ({ ok: true, json: async () => ({}) })))
})
afterEach(() => {
  vi.unstubAllGlobals()
  vi.clearAllMocks()
})

it('turns the badge into a no-action answer without another request', async () => {
  render(hub())
  await screen.findByTestId('model-lift-empty')
  expect(answer()).toHaveTextContent('Watch only')
  expect(answer()).toHaveTextContent('36 classes')
  expect(answer()).toHaveTextContent(/observation/i)
  expect(handoff()).toHaveTextContent('No promotions waiting')
  expect(handoff()).toHaveTextContent(/leave/i)
  expect(overview().getByRole('link', { name: /Issues/i })).toHaveAttribute('href', '#/issues')
  expect(overview().queryByRole('link', { name: /waiting changes/i })).toBeNull()
  expect(button('Explore 36 classes')).toHaveAttribute('aria-expanded', 'false')
  expect(useAPI.mock.calls.every(([path]) => path === '/api/v1/trust?database=orders')).toBe(true)
  expect(changes()).toEqual([])
})

it.each([
  ['orders', {}, true], ['other', {}, false], ['all', {}, false],
  ['orders', { error: 'refresh failed' }, false],
])('checks permissions only for the matching live database %s %j', async (database, flags, ok) => {
  state = api(quiet(), flags)
  state.data.permission_supported = true
  render(hub('admin', database))
  await screen.findByTestId('model-lift-empty')
  const reads = useAPI.mock.calls.filter(([path]) => path.endsWith('/permission'))
  expect([...new Set(reads.map(([path]) => path))]).toEqual(
    ok ? ['/api/v1/databases/orders/permission'] : [])
  expect(changes()).toEqual([])
})

it('counts potential automation separately from actual decisions', async () => {
  state = api([
    row('index_create', 'acts_in_window', 'within the window'),
    row('vacuum', 'acts_then_tells', 'earned level L3'),
    row('reindex', 'asks_first', 'trust ceiling advisory'),
    row('analyze', 'asks_first', 'earned level L2'),
  ])
  render(hub('operator'))
  await screen.findByTestId('model-lift-empty')
  expect(answer()).toHaveTextContent('2 classes may act without approval')
  expect(answer()).toHaveTextContent(/1.*window/)
  expect(answer()).toHaveTextContent(/2 ask first/)
  expect(answer()).toHaveTextContent(/policy/i)
  expect(handoff()).toHaveTextContent('No promotions waiting')
  expect(overview().getByRole('link', { name: /waiting changes/i }))
    .toHaveAttribute('href', '#/changes?tab=pending')
  expect(overview().getByRole('link', { name: /outcomes/i })).toHaveAttribute('href', '#/ledger')
})

it.each(['admin', 'operator', 'viewer'])('keeps the %s role and one decision surface',
  async role => {
    const rows = quiet()
    rows[35].pending = pending
    state = api(rows)
    render(hub(role))
    await screen.findByTestId('model-lift-empty')
    expect(handoff()).toHaveTextContent(/1 promotion.*admin/i)
    expect(handoff()).toHaveTextContent(/future/i)
    fireEvent.click(button('Go to waiting promotions'))
    expect(screen.getByRole('region', { name: 'Waiting promotions' })).toHaveFocus()
    expect(screen.queryAllByRole('button', { name: 'Approve' }))
      .toHaveLength(role === 'admin' ? 1 : 0)
    expect(screen.queryAllByRole('button', { name: 'Reject' }))
      .toHaveLength(role === 'viewer' ? 0 : 1)
    expect(changes()).toEqual([])
  })

it('searches family, class, evidence and the exact limiting input without hiding a promotion',
  async () => {
    const rows = quiet()
    rows[35] = row('index_create', 'observes', 'downgraded: ha_role_not_primary', {
      family: 'tuning', level: 'L3', downgrades: [{ reason: 'ha_role_not_primary' }],
      next: { met: false, checks: [{ name: 'class_successes', how: 'Review two recoveries' }] },
    })
    rows[2].pending = pending
    state = api(rows)
    render(hub('admin'))
    await screen.findByTestId('model-lift-empty')
    fireEvent.click(button('1 limited'))
    const target = 'trust-row-orders-tuning-index_create'
    expect(screen.getByTestId(target)).toBeInTheDocument()
    expect(screen.getAllByTestId(/^trust-row-/)).toHaveLength(1)
    expect(button('Approve')).toBeVisible()
    fireEvent.click(button('Clear filters'))
    for (const term of ['tuning', 'index create', 'HA role', 'two recoveries']) {
      fireEvent.change(find(), { target: { value: term } })
      expect(screen.getAllByTestId(/^trust-row-/)).toEqual([screen.getByTestId(target)])
    }
    fireEvent.change(find(), { target: { value: 'not-in-this-ledger' } })
    expect(screen.getByText(/no matching classes/i)).toBeVisible()
    fireEvent.click(button('Clear filters'))
    expect(screen.getAllByTestId(/^trust-row-/)).toHaveLength(36)
    expect(changes()).toEqual([])
  })

it('avoids claims of permission for missing and unrecognized modes, including a high level',
  async () => {
    state = api([row('vacuum', 'new_value', '', { level: 'L3' }),
      row('analyze', undefined, '', { level: 'L3' })])
    render(hub())
    await screen.findByTestId('model-lift-empty')
    expect(answer()).toHaveTextContent(/2.*unknown/i)
    expect(answer()).not.toHaveTextContent(/watch only|may act without approval/i)
    expect(screen.getByTestId('trust-row-orders-hygiene-vacuum'))
      .toHaveTextContent(/mode unknown/i)
  })

it('shows an emergency stop before promotion advice and leaves the stop alone', async () => {
  state = api(quiet().map(r => ({ ...r, mode_because: ['emergency stop is on'] })))
  render(hub('admin'))
  await screen.findByTestId('model-lift-empty')
  expect(answer()).toHaveTextContent(/emergency stop/i)
  expect(handoff()).toHaveTextContent(/owner/i)
  expect(handoff()).not.toHaveTextContent(/leave .*settings/i)
  expect(changes()).toEqual([])
})

it('surfaces when earned levels do not control execution', async () => {
  state.data.enforced = false
  render(hub())
  await screen.findByTestId('model-lift-empty')
  expect(overview().getByTestId('trust-not-enforced')).toHaveTextContent('sre.autonomy.enforce')
  expect(handoff()).not.toHaveTextContent(/leave .*settings/i)
})

it('does not turn a failed refresh into a current all-clear or an approval', async () => {
  const rows = quiet()
  rows[0].pending = pending
  state = api(rows, { error: 'refresh failed', stale: true })
  render(hub('admin'))
  await screen.findByTestId('model-lift-empty')
  expect(answer()).toHaveTextContent(/last|stale/i)
  expect(handoff()).toHaveTextContent(/retry/i)
  expect(handoff()).not.toHaveTextContent(/nothing waits|no promotions/i)
  expect(screen.queryByRole('button', { name: 'Approve' })).toBeNull()
  expect(screen.queryByRole('button', { name: 'Reject' })).toBeNull()
  expect(screen.getByTestId('query-stale')).toBeVisible()
  expect(changes()).toEqual([])
})

it('opens evidence on demand and never runs an evaluation just to explain a limit', async () => {
  render(hub('admin'))
  await screen.findByTestId('model-lift-empty')
  fireEvent.click(button('History and evidence'))
  expect(await screen.findByTestId('autonomy-page')).toBeVisible()
  expect(useAPI.mock.calls.some(([path]) =>
    path === '/api/v1/sre/autonomy?database=orders')).toBe(true)
  expect(changes()).toEqual([])
})

it('refuses another database’s snapshot and clears the old filter on a scope change', async () => {
  const rows = quiet()
  rows[1].pending = pending
  state = api(rows)
  const { rerender } = render(hub('admin'))
  await screen.findByTestId('model-lift-empty')
  fireEvent.click(button('Explore 36 classes'))
  fireEvent.change(find(), { target: { value: 'vacuum' } })
  rerender(hub('admin', 'support / db'))
  expect(screen.queryByTestId('autonomy-overview')).toBeNull()
  expect(screen.queryByRole('button', { name: 'Approve' })).toBeNull()
  expect(screen.getByText(/selected database/i)).toBeVisible()
  state = api(quiet())
  state.data.databases[0].database = 'support / db'
  rerender(hub('admin', 'support / db'))
  await screen.findByTestId('model-lift-empty')
  await screen.findByTestId('tuning-calibration-empty')
  expect(answer()).toHaveTextContent('support / db')
  fireEvent.click(button('Explore 36 classes'))
  expect(find()).toHaveValue('')
  expect(useAPI.mock.calls.at(-1)[0]).toBe('/api/v1/trust?database=support%20%2F%20db')
  expect(changes()).toEqual([])
})

it('keeps an incomplete read distinct from no pending work', async () => {
  state = api(quiet())
  state.data.databases.push({ database: 'other', rows: [] })
  render(hub('admin', 'all'))
  await screen.findByTestId('model-lift-empty')
  expect(handoff()).toHaveTextContent(/incomplete/i)
  expect(screen.queryByText(/nothing waits/i)).toBeNull()
})

it('explains a missing window separately from earned levels and waiting promotions', async () => {
  const rows = quiet()
  rows[17].mode_because = ['no maintenance window is configured (trust.maintenance_window)']
  rows[15].pending = pending
  state = api(rows)
  render(hub())
  await screen.findByTestId('model-lift-empty')
  fireEvent.click(button('1 blocker'))
  expect(screen.getAllByTestId(/^trust-row-/)).toHaveLength(1)
  expect(screen.getByTestId('trust-row-orders-hygiene-task_17'))
    .toHaveTextContent(/maintenance window/i)
  fireEvent.click(button('Promotion evidence'))
  expect(screen.getAllByTestId(/^trust-row-/)).toHaveLength(1)
  expect(screen.getByTestId('trust-row-orders-hygiene-task_15'))
    .toHaveTextContent('Waiting promotion')
  expect(screen.queryByRole('button', { name: 'Approve' })).toBeNull()
  expect(changes()).toEqual([])
})

it('refreshes scoped counts without conflating a met check with a pending promotion', async () => {
  const rows = quiet()
  rows[0].next = { met: false, checks: [{ name: 'evidence', how: 'Wait for more outcomes' }] }
  state = api(rows)
  const { rerender } = render(hub())
  await screen.findByTestId('model-lift-empty')
  fireEvent.click(button('Explore 36 classes'))
  fireEvent.change(screen.getByRole('combobox', { name: /Show/ }),
    { target: { value: 'evidence' } })
  expect(screen.getAllByTestId(/^trust-row-/)).toHaveLength(1)
  rows[0].next = { met: true, target: 'L2' }
  state = api(rows)
  rerender(hub())
  expect(screen.getByText(/no matching classes/i)).toBeVisible()
  expect(handoff()).toHaveTextContent('No promotions waiting')
  expect(changes()).toEqual([])
})
