import { render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { PlanView } from './PlanView'
import { PLAN_HASH, jsonResponse, proposedPlan } from './planTestData'

// The scheduled PG17 case voided an approved, unchanged review at the first
// engine read. These are immutable GET snapshots. Concurrent requests and
// navigation are exercised separately by PlanView.refusal and senior-dba.cjs.
const receipt = {
  id: 41, plan_id: 7, mode: 'all', plan_hash: PLAN_HASH,
  decided_at: '2026-11-16T09:31:00Z', voided_at: '2026-11-16T09:46:00Z',
  void_reason: 'review_stale',
}
const source = { origin: 'generator', origin_ref: 'review-pilot:45', status: 'voided' }
const changed = 'This plan changed after approval'
const generic = 'Check the latest plan and stage results before acting.'

function open(approvals, changes = {}, database = 'orders') {
  const data = proposedPlan({ database, plan: { ...source, ...changes }, approvals })
  vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(data)))
  render(<PlanView id="7" database={database} canReview pollMs={0} />)
}

async function notice() {
  const message = await screen.findByTestId('plan-voided')
  expect(fetch).toHaveBeenCalledTimes(1)
  const [url, init] = fetch.mock.calls[0]
  expect(url).toBe('/api/v1/plans/7?database=orders')
  expect(init.method ?? 'GET').toBe('GET')
  return message
}

afterEach(() => vi.unstubAllGlobals())

it.each([
  ['review_stale', 'The review could not be revalidated.'],
  ['review_expired', 'The review evidence expired.'],
])('distinguishes %s from an edit on the same approved plan', async (reason, text) => {
  open([{ ...receipt, void_reason: reason }])
  const note = await notice()
  expect(note).toHaveTextContent('Approval voided.')
  expect(note).toHaveTextContent(text)
  expect(note).not.toHaveTextContent(changed)
  expect(screen.getByRole('link', { name: 'Open latest review' }))
    .toHaveAttribute('href', '#/review?db=orders')
  expect(screen.getByRole('link', { name: 'Source investigation #45' }))
    .toHaveAttribute('href', '#/review?db=orders&run=45')
  expect(screen.queryByRole('button', { name: /^Approve/ })).toBeNull()
})

it('uses the latest approval, not an earlier edited revision', async () => {
  const older = { ...receipt, id: 5, plan_hash: 'a'.repeat(64), void_reason: 'edited' }
  open([older, receipt])
  const note = await notice()
  expect(note).toHaveTextContent('The review could not be revalidated.')
  expect(note).not.toHaveTextContent(changed)
})

it('explains a cancelled plan using its own cancellation receipt', async () => {
  open([{ ...receipt, void_reason: 'cancelled' }], { status: 'cancelled' })
  const note = await notice()
  expect(note).toHaveTextContent('Approval voided when this plan was cancelled.')
  expect(note).toHaveTextContent(/check.*stage results/i)
  expect(note).not.toHaveTextContent(changed)
  expect(screen.queryByRole('link', { name: 'Open latest review' })).toBeNull()
})

it('preserves a proven fingerprint change from older servers without a reason', async () => {
  // Review proposals are immutable. Only an editable plan can have this history.
  open([{ ...receipt, plan_hash: 'c'.repeat(64), void_reason: undefined }],
    { status: 'proposed', origin: 'person', origin_ref: '' })
  const note = await notice()
  expect(note).toHaveTextContent(changed)
  expect(note).toHaveTextContent('approval voided')
  expect(screen.getByRole('button', { name: 'Approve all 3 stages' })).toBeEnabled()
})

it('links the latest review only to the selected database, including punctuation', async () => {
  open([receipt], {}, 'orders & billing')
  const link = await screen.findByRole('link', { name: 'Open latest review' })
  expect(link).toHaveAttribute('href', '#/review?db=orders%20%26%20billing')
  expect(fetch.mock.calls[0][0]).toBe('/api/v1/plans/7?database=orders%20%26%20billing')
})

it('uses an explicit hash mismatch when the fingerprints also differ', async () => {
  open([{ ...receipt, plan_hash: 'a'.repeat(64), void_reason: 'hash_mismatch' }])
  const note = await notice()
  expect(note).toHaveTextContent(changed)
  expect(note).not.toHaveTextContent(/revalidated|expired/i)
})

it('suppresses superseded history once an approval is live', async () => {
  open([receipt, { ...receipt, id: 50, voided_at: undefined, void_reason: undefined }],
    { status: 'approved' })
  expect(await screen.findByTestId('plan-header')).toHaveTextContent('Approved')
  expect(screen.queryByTestId('plan-voided')).toBeNull()
})

it.each([
  ['missing approval row', [], {}],
  ['other plan', [{ ...receipt, plan_id: 8 }], {}],
  ['zero approval ID', [{ ...receipt, id: 0 }], {}],
  ['duplicate approval ID', [receipt, receipt], {}],
  ['out-of-order approvals', [{ ...receipt, id: 50 }, receipt], {}],
  ['wrong source', [receipt], { origin: 'person' }],
  ['mismatched current fingerprint', [receipt], { plan_hash: 'f'.repeat(64) }],
  ['conflicting edit claim', [{ ...receipt, void_reason: 'hash_mismatch' }], {}],
  ['missing decision time', [{ ...receipt, decided_at: undefined }], {}],
  ['missing approval hash', [{ ...receipt, plan_hash: null }], {}],
  ['invalid investigation', [receipt], { origin_ref: 'review-pilot:0' }],
  ['incompatible status', [receipt], { status: 'cancelled' }],
  ['different review hash', [{ ...receipt, plan_hash: 'a'.repeat(64) }], {}],
  ['invalid previous hash', [{ ...receipt, plan_hash: 'bad', void_reason: 'edited' }],
    { status: 'proposed' }],
  ['contradictory edit', [{ ...receipt, void_reason: 'edited' }], { status: 'proposed' }],
  ['no void timestamp', [{ ...receipt, voided_at: undefined }], {}],
  ['invalid void timestamp', [{ ...receipt, voided_at: 'invalid' }], {}],
  ['void before decision', [{ ...receipt, voided_at: '2026-11-16T05:31:00Z' }], {}],
  ['unreadable reason', [{ ...receipt, void_reason: { code: 'review_stale' } }], {}],
  ['free text', [{ ...receipt, void_reason: 'review_stale. Approve anyway!' }], {}],
  ['empty reason', [{ ...receipt, void_reason: '' }], {}],
  ['unrecognized reason', [{ ...receipt, void_reason: 'new_reason' }], {}],
])('gives a safe next check without attributing a cause for %s', async (_, approvals, plan) => {
  open(approvals, plan)
  const note = await notice()
  expect(note).toHaveTextContent(generic)
  expect(note).not.toHaveTextContent(/changed after|revalidated|expired|cancelled/i)
  expect(screen.getByTestId('plan-view')).not.toHaveTextContent(/Approve anyway|new_reason/)
  expect(screen.queryByRole('link', { name: 'Open latest review' })).toBeNull()
})
