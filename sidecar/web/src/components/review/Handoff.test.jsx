import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { DeepReview } from './DeepReview'
import { Handoff } from './Handoff'

const database = 'cart & pay'
const runID = '9007199254740999'
const planID = '9223372036854775807'
const query = '-9223372036854775808'
const compare = {
  query_id: query, prior_ms: 1, recent_ms: 2.5, prior_calls: '500', recent_calls: '100',
  ratio: 2.5, doubled: true, time_change_ms: 150, volume_change_ms: -400,
  from: '2026-12-19T00:00:00Z', to: '2026-12-19T02:00:00Z',
  check: 'Compare similar inputs before blaming the plan.',
}
const b = {
  owner: 'operator', task: 'review', change: 'pending', run_id: runID, database,
  plan_id: planID, target: 'public.jobs', heading: 'Review the proposed index',
  detail: 'Check likely use and write overhead.', comparison: compare,
}
function review(handoff = b) {
  return {
    run_id: Number(runID), run_id_text: runID, state: 'concluded', handoff,
    discovery: { query_id: query, pilot: { status: 'proposed', revision: 'bound',
      database, advisory_only: true, proposal: { sql: 'PRIVATE SQL', target: 'public.jobs' } } },
    plan: { plan_id: Number(planID), plan_hash: 'PRIVATE DIGEST', revision: 'bound',
      status: 'proposed', step_state: 'pending', recovery: 'Check ownership before removal.' },
  }
}
const card = () => screen.getByRole('region', { name: 'Next step' })
const copy = () => screen.getByRole('button', { name: 'Copy handoff' })
const clipboard = writeText => {
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
}
const initial = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
afterEach(() => {
  if (initial) Object.defineProperty(navigator, 'clipboard', initial)
  else delete navigator.clipboard
})

describe('Senior DBA handoff', () => {
  it('names the responsible party and keeps an exact plan link above details', () => {
    render(<DeepReview database={database} run={review()} role="viewer" />)
    const c = card()
    expect(c).toHaveTextContent('Operator')
    expect(c).toHaveTextContent(/pending/i)
    expect(c).toHaveTextContent('public.jobs')
    expect(c).toHaveTextContent(/read.only/i)
    expect(c).toHaveTextContent('2.50×')
    expect(c).toHaveTextContent('500 calls')
    expect(c).toHaveTextContent('100 calls')
    expect(c).toHaveTextContent('Check likely use')
    expect(screen.getByRole('link', { name: 'View plan #' + planID })).toHaveAttribute(
      'href', '#/changes?tab=plans&plan=' + planID + '&database=cart%20%26%20pay')
    expect(c.querySelector('a[href*="queryid"]')).toHaveAttribute(
      'href', '#/query?queryid=' + query + '&database=cart+%26+pay')
    expect(screen.queryByRole('button', { name: /approve/i })).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('keeps advisory issues separate from an actionable plan with a handoff', () => {
    const step = { ordinal: 1, action_type: 'create_index', proposed_sql: 'DRAFT SQL' }
    const report = { decision: { plan: { steps: [step] } } }
    render(<DeepReview database={database} run={{ ...review(), report }} role="viewer" />)
    const toggle = screen.getByText('Advisory issues and draft steps', { selector: 'summary' })
    expect(toggle.closest('details')).not.toHaveAttribute('open')
    fireEvent.click(toggle)
    const disclosure = within(toggle.closest('details'))
    expect(disclosure.getByText('Draft stage 1 · create_index')).toBeVisible()
    expect(disclosure.getByText('This review cannot execute changes.')).toBeVisible()
    expect(disclosure.queryByRole('button')).toBeNull()
    expect(card()).not.toHaveTextContent('DRAFT SQL')
    expect(screen.getByRole('link', { name: 'View plan #' + planID })).toBeVisible()
  })

  it('explains the arithmetic and separates the comparison from measured benefits', () => {
    render(<Handoff database={database} run={review()} />)
    const summary = within(card()).getByTestId('handoff-calculation')
    expect(summary.tagName).toBe('SUMMARY')
    expect(summary).toHaveTextContent('How to read these numbers')
    fireEvent.click(summary)
    expect(card()).toHaveTextContent('+150 ms')
    expect(card()).toHaveTextContent('−400 ms')
    expect(card()).toHaveTextContent('execution time')
    expect(card()).toHaveTextContent(/not.*savings/i)
    expect(card()).toHaveTextContent('Compare similar inputs')
  })

  it.each([0, 1.99999])('does not round %s up to the alarm threshold', ratio => {
    const comparison = { ...compare, ratio, doubled: false, recent_ms: ratio }
    render(<Handoff database={database} run={review({ ...b, comparison })} />)
    expect(card()).toHaveTextContent(/below 2×/i)
    expect(card()).not.toHaveTextContent('2.00×')
    expect(card()).toHaveTextContent(ratio ? '1.99999' : '0.00×')
  })

  it.each([{ database: 'other' }, { run_id: '2' }, { plan_id: '1' },
    { plan_id: '9223372036854775808' }, { comparison: { ...compare, query_id: '7' } },
    { owner: 'requester' }, { comparison: { ...compare, ratio: null } },
  ])('refuses conflicting scoped links and copy %#', fields => {
    render(<DeepReview database={database} run={review({ ...b, ...fields })} />)
    expect(screen.getByRole('alert')).toHaveTextContent(/refresh/i)
    expect(screen.queryByRole('link', { name: /view plan/i })).toBeNull()
    expect(screen.queryByRole('button', { name: /copy handoff/i })).toBeNull()
  })

  it('states a missing comparison and a timed automatic recheck without offering action', () => {
    const run = { run_id: 3, state: 'waiting_observation', handoff: {
      database, run_id: '3', owner: 'pg_sage', task: 'observe', change: 'held',
      heading: 'Waiting for query history', missing: 'One more usable hour needed.',
      detail: 'You can leave this page.', check_at: compare.to, check_label: 'Next check due',
    } }
    render(<Handoff database={database} run={run} />)
    expect(card()).toHaveTextContent('pg_sage')
    expect(card()).toHaveTextContent(/no database change/i)
    expect(card()).toHaveTextContent('One more usable hour needed.')
    expect(card()).toHaveTextContent('Next check due')
    expect(card()).not.toHaveTextContent('0.00×')
    expect(within(card()).queryByRole('link', { name: /view plan/i })).toBeNull()
  })

  it('copies only the bounded handoff and exact investigation link', async () => {
    const write = vi.fn().mockResolvedValue()
    clipboard(write)
    render(<Handoff database={database} run={review()} />)
    fireEvent.click(copy())
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('Copied'))
    expect(write).toHaveBeenCalledOnce()
    const text = write.mock.calls[0][0]
    for (const piece of [runID, database, planID, query, '2.50×', 'operator',
      'public.jobs', '#/review?db=cart%20%26%20pay&run=' + runID]) {
      expect(text).toContain(piece)
    }
    expect(text).not.toContain('PRIVATE')
    expect(text).not.toContain('localhost:password')
  })

  it('offers manual copying when denied and clears a stale result on change', async () => {
    clipboard(vi.fn().mockRejectedValue(new DOMException('denied', 'NotAllowedError')))
    const { rerender } = render(<Handoff database={database} run={review()} />)
    fireEvent.click(copy())
    const field = await screen.findByRole('textbox', { name: 'Handoff text' })
    expect(field).toHaveAttribute('readonly')
    expect(field.value).toContain('public.jobs')
    const changed = review({ ...b, detail: 'Check the new result.' })
    rerender(<Handoff database={database} run={changed} />)
    expect(screen.queryByRole('textbox')).toBeNull()
  })

  it('suppresses repeated clicks and drops a late receipt after the evidence changes', async () => {
    let done
    const write = vi.fn(() => new Promise(resolve => { done = resolve }))
    clipboard(write)
    const { rerender } = render(<Handoff database={database} run={review()} />)
    fireEvent.click(copy())
    fireEvent.click(copy())
    expect(write).toHaveBeenCalledOnce()
    rerender(<Handoff database={database} run={review({ ...b, heading: 'Check results' })} />)
    await done()
    expect(screen.queryByText(/Copied/)).toBeNull()
    expect(copy()).toBeEnabled()
  })
})

it('keeps the exact query reference with the comparison ahead of the volume breakdown', () => {
  render(<DeepReview database={database} role="operator" run={review()} />)
  const summary = within(card())
  const link = summary.getByRole('link', { name: query })
  const detail = summary.getByText(/Total from slower calls/)
  expect(link.compareDocumentPosition(detail) & Node.DOCUMENT_POSITION_FOLLOWING)
    .toBe(Node.DOCUMENT_POSITION_FOLLOWING)
  expect(link).toHaveAttribute('href', expect.stringContaining(query))
})
