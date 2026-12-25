import { act, render, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { InboxPage } from '../InboxPage'
import { stubFetch } from '../../test/fetchStub'

const url = '/api/v1/databases/discovered?view=coverage'
const inventory = { data: { mode: 'meta', databases: [], summary: { total_databases: 0 } } }
const base = {
  registration_id: '15', name: 'preview-rocket', dbname: 'rocket', status: 'ok', enabled: true,
  tier: 'observe_only', limited: false, urgency: 'none', next_action: 'none',
  exposure_findings: 0, coverage_pct: 100, swept_at: '2026-12-21T01:58:00Z', overdue: false,
}
const snapshot = { as_of: '2026-12-21T02:00:00Z', members: [base], partial: false,
  truncated: false, stale_after_seconds: 1800, interval_seconds: 900 }
const view = (role = 'admin', id = 41, defaultInbox = true) => (
  <InboxPage user={{ role, id }} inventory={inventory} visitsOnly defaultInbox={defaultInbox} />
)
const card = () => screen.findByTestId('periodic-visits')

afterEach(() => vi.unstubAllGlobals())

async function settle() {
  await act(async () => {})
  const panel = await card()
  expect(panel).not.toHaveTextContent(/checking periodic/i)
  return panel
}

it.each([
  ['unreachable', 'restore_access', /connect|reach/i, 'review'],
  ['stale', 'inspect_sweep', /missed|overdue/i, 'review'],
  ['identity_mismatch', 'verify_identity', /registration|identity/i, 'review'],
  ['never', 'await_sweep', /first.*visit/i, 'none'],
  ['unknown', 'check_coverage', /incomplete|checks/i, 'review'],
  ['ok', 'review_ttl', /expire|keep|expiry/i, 'review'],
  ['ok', 'none', /checked|completed|visit/i, 'none'],
])('gives a read-only handoff for %s and %s', async (status, next_action, wording, urgency) => {
  const limited = status !== 'ok'
  const member = { ...base, status, next_action, urgency, limited,
    exposure_findings: limited ? null : 0, ttl_review: next_action === 'review_ttl',
    reason: 'sensitive content from untrusted source', href: '#/reviews?database=another' }
  stubFetch({ [url]: { json: { ...snapshot, members: [member], partial: limited } } })
  render(view())
  const panel = await settle()
  expect(panel).toHaveTextContent(wording)
  expect(panel).toHaveTextContent(/read.only/i)
  expect(panel).not.toHaveTextContent(/sensitive|untrusted/i)
  const link = within(panel).getByRole('link', { name: /preview-rocket/i })
  expect(link).toHaveAttribute('href', '#/manage-databases?tab=discovered&registration_id=15')
  expect(fetch.mock.calls.map(([path]) => path)).toEqual([url])
  expect(within(panel).queryByRole('button')).toBeNull()
})

it('prioritizes an earlier exposure over pending and does not call it current', async () => {
  const old = { ...base, status: 'stale', exposure_findings: null, limited: true,
    registration_id: '2147483647', name: 'old-access', urgency: 'high',
    next_action: 'review_exposure', last_known_exposure_findings: 2 }
  stubFetch({ [url]: { json: {
    ...snapshot, members: [base, old], partial: true, truncated: true,
  } } })
  render(view())
  const panel = await settle()
  expect(panel).toHaveTextContent(/earlier|previous/i)
  expect(panel).toHaveTextContent(/incomplete|omitted/i)
  expect(panel).toHaveTextContent(/at least|1\+/i)
  expect(panel).not.toHaveTextContent(/current.*[12] exposure/i)
  const link = within(panel).getByRole('link', { name: /old-access/ })
  expect(link).toHaveAttribute('href',
    '#/manage-databases?tab=discovered&registration_id=2147483647')
})

it.each([
  null, {}, { ...snapshot, as_of: 'not-an-instant' }, { ...snapshot, partial: null },
  { ...snapshot, members: [base, base] }, { ...snapshot, truncated: 0 },
  ...[{ registration_id: 15 }, { registration_id: '15&database=rocket' },
    { registration_id: '2147483648' }, { name: '' }, { urgency: 'none', status: 'failed' },
    { urgency: 'bad' }, { next_action: 'javascript:alert()' },
  ].map(fields => ({ ...snapshot, members: [{ ...base, ...fields }] })),
])('withholds malformed or contradictory coverage %j', async json => {
  stubFetch({ [url]: { json } })
  render(view())
  const panel = await settle()
  expect(panel).toHaveTextContent(/unavailable/i)
  expect(panel).not.toHaveTextContent(/preview-rocket|javascript/i)
  expect(within(panel).queryByRole('link')).toBeNull()
})

it.each([403, 404])('keeps restricted or unsupported access private (%s)', async status => {
  stubFetch({ [url]: { status, json: { error: 'private role details' } } })
  render(view())
  await act(async () => {})
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(screen.queryByText(/private role details/)).toBeNull()
  expect(screen.queryByRole('link')).toBeNull()
})

it('does not describe a full or disabled registration as periodic work', async () => {
  const disabled = { ...base, enabled: false, status: 'disabled' }
  const full = { ...base, registration_id: '16', tier: 'full', status: 'full' }
  stubFetch({ [url]: { json: { ...snapshot, members: [disabled, full] } } })
  render(view())
  await act(async () => {})
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(screen.queryByTestId('periodic-visits')).toBeNull()
})

it.each([['viewer', 41, true], ['admin', 17, true], ['admin', 41, false]])(
  'withdraws previous evidence immediately when the session changes to %j %j %j',
  async (role, id, isDefault) => {
    const pending = Promise.withResolvers()
    stubFetch({ [url]: [{ json: snapshot }, () => pending.promise] })
    const root = render(view())
    expect(await settle()).toHaveTextContent('preview-rocket')
    root.rerender(view(role, id, isDefault))
    expect(screen.queryByText(/preview-rocket/)).toBeNull()
    const active = role === 'admin' && isDefault
    expect(fetch).toHaveBeenCalledTimes(active ? 2 : 1)
    root.rerender(view('viewer', 17))
    if (active) expect(fetch.mock.calls[1][1].signal.aborted).toBe(true)
    pending.resolve({ json: snapshot })
    await act(async () => {})
    expect(screen.queryByTestId('periodic-visits')).toBeNull()
    expect(screen.queryByText(/preview-rocket/)).toBeNull()
  },
)

it.each([
  ['due', '2026-12-21T15:00:00Z', /due|expires/i],
  ['expired', '2026-12-21T01:00:00Z', /expired/i],
  ['none', null, /no expiry.*set/i],
])('separates a retention decision from expiry %s', async (ttl_state, expires_at, words) => {
  const row = { ...base, next_action: 'review_ttl', urgency: 'review', ttl_review: true,
    ttl_state, expires_at }
  stubFetch({ [url]: { json: { ...snapshot, members: [row] } } })
  render(view())
  const panel = await settle()
  expect(panel).toHaveTextContent(/keep/i)
  expect(panel).toHaveTextContent(words)
  if (expires_at) expect(panel.querySelector('time')).toHaveAttribute('datetime', expires_at)
})

it.each([
  { swept_at: null }, { swept_at: '2026-12-21T01:30:00Z' }, { swept_at: '2026-12-21T02:00:01Z' },
  { next_action: 'review_exposure', urgency: 'high', exposure_findings: '2' },
  { next_action: 'review_exposure', urgency: 'high', exposure_findings: 0 },
  { next_action: 'review_exposure', urgency: 'high', exposure_findings: 1, overdue: true },
])('withholds a contradictory current reading %j', async fields => {
  stubFetch({ [url]: { json: { ...snapshot, members: [{ ...base, ...fields }] } } })
  render(view())
  const panel = await settle()
  expect(panel).toHaveTextContent(/unavailable/i)
  expect(within(panel).queryByRole('link')).toBeNull()
})

it('shows a count as of a valid visit and never widens the metadata read', async () => {
  const row = { ...base, next_action: 'review_exposure', urgency: 'high', exposure_findings: 3 }
  stubFetch({ [url]: { json: { ...snapshot, members: [row] } } })
  render(view())
  const panel = await settle()
  expect(panel).toHaveTextContent(/3 (access|exposure)/i)
  expect(panel.querySelector('time')).toHaveAttribute('datetime', base.swept_at)
  expect(fetch.mock.calls.map(([path]) => path)).toEqual([url])
})

it('keeps the wizard available on a fleet without a metadata database', async () => {
  const yaml = { data: { ...inventory.data, mode: 'fleet' } }
  stubFetch({ [url]: { status: 404 } })
  render(<InboxPage visitsOnly defaultInbox user={{ role: 'admin', id: 4 }} inventory={yaml} />)
  await act(async () => {})
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(screen.queryByTestId('periodic-visits')).toBeNull()
})

it('shows the next review, prioritizing other access issues over routine retention', async () => {
  const keep = { ...base, next_action: 'review_ttl', urgency: 'review', ttl_review: true }
  const first = { ...base, name: 'urgent-a', registration_id: '17', next_action: 'review_exposure',
    urgency: 'high', exposure_findings: 1 }
  const second = { ...first, registration_id: '18', name: 'urgent-b' }
  stubFetch({ [url]: { json: { ...snapshot, members: [keep, first, second] } } })
  render(view())
  const panel = await settle()
  expect(panel).toHaveTextContent(/high priority/i)
  expect(panel).toHaveTextContent(/1 access issue · Last visit/)
  expect(panel).toHaveTextContent(/next.*urgent-b/i)
  expect(within(panel).getByRole('link', { name: /urgent-a/ })).toHaveAttribute('href',
    '#/manage-databases?tab=discovered&registration_id=17')
  expect(within(panel).getByRole('link', { name: /urgent-b/ })).toHaveAttribute('href',
    '#/manage-databases?tab=discovered&registration_id=18')
  expect(panel).not.toHaveTextContent('preview-rocket')
  expect(fetch.mock.calls.map(([path]) => path)).toEqual([url])
})

it('counts multiple access issues without treating the visit as permission to act', async () => {
  const member = { ...base, next_action: 'review_exposure', urgency: 'high', exposure_findings: 3 }
  stubFetch({ [url]: { json: { ...snapshot, members: [member] } } })
  render(view())
  const panel = await settle()
  expect(panel).toHaveTextContent('3 access issues · Last visit')
  expect(panel).not.toHaveTextContent(/access findings?|3 access issue\b/i)
  expect(within(panel).getByRole('link', { name: /preview-rocket/ })).toHaveAttribute(
    'href', '#/manage-databases?tab=discovered&registration_id=15',
  )
  expect(fetch.mock.calls.map(([path]) => path)).toEqual([url])
})

it('refuses an invalid deadline or an inconsistent timestamp without showing a name', async () => {
  const row = { ...base, next_action: 'review_ttl', urgency: 'review', ttl_review: true,
    ttl_state: 'due', expires_at: 'junk' }
  stubFetch({ [url]: { json: { ...snapshot, members: [row] } } })
  render(view())
  const panel = await settle()
  expect(panel).toHaveTextContent(/unavailable/)
  expect(panel).not.toHaveTextContent('preview-rocket')
})

it('names the exact registration in the visible primary link and its accessible name', async () => {
  stubFetch({ [url]: { json: snapshot } })
  render(view())
  const panel = await settle()
  const link = within(panel).getByRole('link', { name: /preview-rocket/ })
  expect(link).toHaveAccessibleName(/Open visit for registration 15.*preview-rocket/i)
  const visible = link.cloneNode(true)
  for (const node of visible.querySelectorAll('.sr-only,[hidden]')) node.remove()
  expect(visible.textContent).toContain('Open visit for registration 15')
  expect(link).toHaveAttribute('href', '#/manage-databases?tab=discovered&registration_id=15')
})
