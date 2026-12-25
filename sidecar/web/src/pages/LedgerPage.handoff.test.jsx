import { fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { useAPI } from '../hooks/useAPI'
import { LedgerPage } from './LedgerPage'

// Exercise stale and mismatched server responses here. The browser test uses
// the real hash router and fetch client, including overlapping reads.
vi.mock('../hooks/useAPI', () => ({ useAPI: vi.fn() }))

const action = '9007199254740993'
const plan = '9223372036854775807'
const finding = '9007199254740995'
const evidence = 'schema/table/public.orders + review'
const route = '/ledger?' + new URLSearchParams({ evidence, database: 'orders', action, plan })
const viewer = { role: 'viewer' }
const row = {
  database: 'orders', origin: 'plan', what: 'Create orders index', why: 'Reduce reads',
  action_id: Number(action), action_id_text: action, plan_id: Number(plan), plan_id_text: plan,
  finding_id: Number(finding), finding_id_text: finding,
  measured: { metric: 'reads', change_pct: -20 },
  expected: { metric: 'reads', change_pct: -10 }, verdict: 'improved', rollback_state: 'available',
  evidence_id: 'decision-evidence', matched_evidence_id: evidence,
  executed_at: '2026-11-16T12:00:00Z',
}
const summary = { changes: 1, verified: 1, measured: 1, measured_share: 1,
  inconclusive: 0, reverted: 0, pending: 0 }
const complete = { rows: [row], summary, truncated: false, errors: [], since: '' }

function reply(data = complete, extra = {}) {
  const refetch = vi.fn()
  useAPI.mockReturnValue({ data, error: null, loading: false, refetch, ...extra })
  return refetch
}

const handoff = () => render(<LedgerPage database="orders" user={viewer} route={route} />)
const change = () => screen.getByTestId(`ledger-row-orders-${action}`)
const page = () => screen.getByTestId('ledger-page')

beforeEach(() => { reply() })
afterEach(() => { vi.resetAllMocks() })

it('asks for one stage, preserves exact links and keeps the viewer read-only', () => {
  handoff()
  const target = new URL(useAPI.mock.calls[0][0], 'https://local.test')
  expect(target.pathname).toBe('/api/v1/outcomes')
  expect(Object.fromEntries(target.searchParams)).toEqual({
    database: 'orders', plan_id: plan, action_id: action, evidence,
  })
  expect(change()).toHaveTextContent('Improved')
  expect(change()).toHaveTextContent('-20% reads')
  expect(change()).toHaveTextContent('Create orders index')
  expect(within(change()).getByRole('link', { name: `Open action ${action} on orders` }))
    .toHaveAttribute('href', `#/actions?action=${action}&database=orders`)
  expect(within(change()).getByRole('link', { name: /open issue/i }))
    .toHaveAttribute('href', `#/cases?finding=${finding}&database=orders`)
  expect(screen.getByRole('link', { name: /plan/i }))
    .toHaveAttribute('href', `#/changes?tab=plans&plan=${plan}&database=orders`)
  expect(screen.getByRole('link', { name: 'Show all' }))
    .toHaveAttribute('href', '#/ledger?database=orders')
  expect(screen.queryByTestId('ledger-agent-requests')).toBeNull()
  expect(within(change()).queryByRole('button')).toBeNull()
})

it.each([
  ['rounded action', { action_id_text: undefined }],
  ['inconsistent text', { action_id: 19 }],
  ['adjacent large action', { action_id_text: '9007199254740992' }],
  ['another plan', { plan_id_text: '9223372036854775806' }],
  ['another database', { database: 'payroll' }],
  ['another key', { matched_evidence_id: 'other' }],
  ['no stage receipt', { matched_evidence_id: undefined, evidence_id: evidence }],
  ['invalid payload', { why: { text: 'not a string' } }],
])('fails closed for %s', (_name, delta) => {
  reply({ ...complete, rows: [{ ...row, ...delta }] })
  handoff()
  expect(screen.getByRole('alert')).toHaveTextContent(/match|confirm|unavailable/i)
  expect(page()).not.toHaveTextContent('Create orders index')
  expect(page()).not.toHaveTextContent('Improved')
  expect(screen.queryByRole('link', { name: /open action/i })).toBeNull()
})

it.each([
  ['partial', { partial: true }],
  ['read error', { errors: [{ database: 'orders', error: 'offline' }] }],
  ['wrong error scope', { errors: [{ database: 'payroll', error: 'private detail' }] }],
  ['truncated', { truncated: true }],
  ['duplicate', { rows: [row, row] }],
  ['large result', { summary: { ...summary, changes: 2 } }],
  ['missing rows', { rows: null }],
  ['empty', { rows: [], summary: { ...summary, changes: 0 } }],
  ['missing summary', { summary: null }],
])('does not call a %s stage reply successful or empty', (_name, delta) => {
  const retry = reply({ ...complete, ...delta })
  handoff()
  expect(screen.getByRole('alert')).toHaveTextContent(/match|confirm|unavailable/i)
  expect(page()).not.toHaveTextContent(/Improved|private detail|No changes in this window/i)
  expect(screen.queryByTestId('ledger-summary')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: /retry/i }))
  expect(retry).toHaveBeenCalledTimes(1)
})

it.each([
  '/ledger?action=1',
  '/ledger?plan=7&evidence=e&database=orders',
  '/ledger?action=1&plan=2&database=orders',
  '/ledger?database=orders&evidence=',
  '/ledger?database=all&evidence=e&action=1&plan=2',
  '/ledger?database=payroll&evidence=e&action=1&plan=2',
  '/ledger?database=orders&plan_id=2&action_id=3&evidence=e',
  '/ledger?database=orders&evidence=%',
  route + '&database=orders', route + '&action=1', route + '&plan=2', route + '&tag=prod',
  route + '&evidence=x', route + '&db=private', route + '&section=value',
  route.replace(action, '9223372036854775808'),
])('does not broaden an invalid or conflicting hash %s', hash => {
  render(<LedgerPage database="orders" user={viewer} route={hash} />)
  expect(useAPI.mock.calls.every(([url]) => !url)).toBe(true)
  expect(screen.getByRole('alert')).toBeVisible()
  expect(page()).not.toHaveTextContent('Create orders index')
})

it('does not silently fall back to fleet while the selected database is unknown', () => {
  const { rerender } = render(<LedgerPage database="all" user={viewer} route={route} />)
  expect(useAPI.mock.calls.every(([url]) => !url)).toBe(true)
  expect(page()).not.toHaveTextContent('Create orders index')
  rerender(<LedgerPage database="orders" user={viewer} route={route} />)
  expect(change()).toHaveTextContent('Create orders index')
  const receipt = row.evidence_id
  rerender(<LedgerPage database="orders" user={viewer}
    route={route.replace(new URLSearchParams({ evidence }).toString(), 'evidence=' + receipt)} />)
  expect(page()).not.toHaveTextContent('Create orders index')
})

it('replaces a stale positive answer with a retry on failed refresh', () => {
  const retry = reply(complete, { stale: true, error: 'HTTP 502' })
  handoff()
  expect(page()).not.toHaveTextContent(/Improved|Create orders index/)
  fireEvent.click(screen.getByRole('button', { name: /retry/i }))
  expect(retry).toHaveBeenCalledTimes(1)
})

it.each([
  ['rolled_back', /Rolled back/i], ['rollback_failed', /Rollback failed/i],
  ['rolling_back', /unconfirmed/i], ['interrupted', /unconfirmed/i],
])('prioritizes recovery over an old positive measurement for %s', (state, label) => {
  reply({ ...complete, rows: [{ ...row, rollback_state: state }] })
  handoff()
  expect(change()).toHaveTextContent(label)
  expect(change()).not.toHaveTextContent(/Improved|Can roll back/i)
  expect(screen.getByRole('link', { name: /open action/i })).toBeVisible()
})

it('will not convert missing measurements to zero percent or claim improvement', () => {
  const bad = { metric: 'reads', change_pct: null }
  reply({ ...complete, rows: [{ ...row, measured: bad, expected: bad }] })
  handoff()
  expect(page()).not.toHaveTextContent(/Improved|0%|NaN|undefined/)
  expect(page()).toHaveTextContent(/unavailable|not measured|unconfirmed/i)
})

it('keeps credited incident links distinct from the decision, including late arrivals', () => {
  const incident = '/ledger?database=orders&evidence=credited'
  const credited = { ...row, matched_evidence_id: 'credited' }
  reply({ ...complete, rows: [credited] })
  const { rerender } = render(<LedgerPage database="orders" user={viewer} route={incident} />)
  expect(change()).toHaveTextContent('Create orders index')
  expect(change()).toHaveTextContent('decision-evidence')
  rerender(<LedgerPage database="orders" user={viewer} route="/ledger?evidence=other" />)
  expect(page()).not.toHaveTextContent('Create orders index')
  expect(screen.queryByTestId('ledger-summary')).toBeNull()
})

it('rejects a foreign row even when the page is a plain database window', () => {
  reply({ ...complete, rows: [{ ...row, database: 'private' }] })
  render(<LedgerPage database="orders" route="/ledger" />)
  expect(page()).not.toHaveTextContent(/private|Create orders index|1 verified/i)
  expect(screen.getByRole('alert')).toBeVisible()
})

it('explains the page limit and a truncated summary, with no invented ID', () => {
  reply({ ...complete, rows: [{ ...row, action_id_text: undefined, finding_id_text: undefined }],
    truncated: true, summary: { ...summary, changes: 900 } })
  render(<LedgerPage database="all" route="/ledger" />)
  expect(page()).toHaveTextContent(/showing 1 of 900/i)
  expect(page()).toHaveTextContent(/partial|incomplete|truncated/i)
  expect(page()).not.toHaveTextContent(String(Number(action)))
  expect(screen.queryByRole('link', { name: /Open (action|issue)/i })).toBeNull()
})

it.each([
  ['reversal', { reverted: 1 }], ['pending verdict', { verified: 0, pending: 1 }],
  ['absent measurement', { measured: 0, measured_share: 0 }], ['missing count', { verified: null }],
])('rejects a positive result contradicted by a %s in the same receipt', (_label, counts) => {
  reply({ ...complete, summary: { ...summary, ...counts } })
  handoff()
  expect(page()).not.toHaveTextContent(/Improved|-20%/)
  expect(screen.getByRole('alert')).toHaveTextContent(/confirm/i)
  expect(screen.getByRole('button', { name: /retry/i })).toBeEnabled()
})

it('keeps an actual zero measurement distinguishable from an absent measurement', () => {
  reply({ ...complete, rows: [{ ...row, verdict: 'no_change',
    measured: { metric: 'reads', change_pct: 0 } }] })
  handoff()
  expect(change()).toHaveTextContent(/No change/)
  expect(change()).toHaveTextContent('0% reads')
  expect(change()).not.toHaveTextContent(/unavailable|unconfirmed/i)
})

it('does not use a different metric as the expected change for a measurement', () => {
  reply({ ...complete, rows: [{ ...row, expected: { metric: 'duration', change_pct: -10 } }] })
  handoff()
  expect(change()).toHaveTextContent('-20% reads')
  expect(change()).not.toHaveTextContent(/expected -10%\)/i)
})

const disconnected = {
  ...complete, rows: [], summary: { changes: 0, verified: 0, reverted: 0,
    measured: 0, measured_share: null, pending: 0, inconclusive: 0 },
  errors: [{ database: 'orders', error: 'read outcomes: orders: not connected' }],
}

it('states the scoped disconnection cause and gives the viewer a safe retry', () => {
  const retry = reply(disconnected)
  handoff()
  const alert = screen.getByRole('alert')
  expect(alert).toHaveTextContent(/disconnected from orders/i)
  expect(alert).toHaveTextContent(/retry.*reconnect/i)
  expect(screen.queryByRole('link', { name: /open action/i })).toBeNull()
  fireEvent.click(within(alert).getByRole('button', { name: /retry/i }))
  expect(retry).toHaveBeenCalledTimes(1)
})

it.each([
  ['extra diagnostics', { errors: [{ database: 'orders',
    error: 'read outcomes: orders: not connected at private.example.invalid:5432' }] }],
  ['foreign name', { errors: [{ database: 'payroll',
    error: 'read outcomes: payroll: not connected' }] }],
  ['untrusted URI', { errors: [{ database: 'orders',
    error: 'postgresql://private.example.invalid:5432/tenant' }] }],
  ['mismatched name', { errors: [{ database: 'orders',
    error: 'read outcomes: payroll: not connected' }] }],
  ['extra scope', { errors: [...disconnected.errors, { database: 'payroll', error: 'secret' }] }],
  ['unexpected records', { rows: [row] }],
  ['truncation', { truncated: true }],
  ['stale', {}, { stale: true, error: 'private.example.invalid' }],
])('withholds the cause and all raw details for %s', (_name, changes, extra) => {
  reply({ ...disconnected, ...changes }, extra)
  handoff()
  expect(screen.getByRole('alert')).toHaveTextContent(/confirm/i)
  expect(page()).not.toHaveTextContent(/disconnected|private|secret|payroll|5432|Improved/i)
})
