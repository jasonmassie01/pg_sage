import { describe, expect, it } from 'vitest'
import { landingTab, pendingCountState } from './landingTab'

// ux-05a win 1: Actions opens on Waiting on you when the role can
// review and approvals wait, else on Proposed changes; it waits while the
// count loads and names a count error instead of guessing.
// No concurrent access tests: a pure function of one snapshot.

const reviewer = { canReview: true, pendingCount: 0, loading: false, error: null }

describe('landingTab', () => {
  it('opens on Waiting on you when approvals wait', () => {
    expect(landingTab({ ...reviewer, pendingCount: 3 })).toEqual({ tab: 'pending', error: null })
  })

  it('opens on Waiting on you at exactly one waiting approval', () => {
    expect(landingTab({ ...reviewer, pendingCount: 1 }).tab).toBe('pending')
  })

  it('opens on Proposed changes when nothing waits', () => {
    expect(landingTab(reviewer)).toEqual({ tab: 'recommendations', error: null })
  })

  it('never opens a viewer on Waiting on you', () => {
    expect(landingTab({ ...reviewer, canReview: false, pendingCount: 5 }))
      .toEqual({ tab: 'recommendations', error: null })
  })

  it('waits while the count loads', () => {
    expect(landingTab({ ...reviewer, loading: true })).toEqual({ tab: null, error: null })
  })

  it('does not wait once a part of the queue already shows waiting work', () => {
    expect(landingTab({ ...reviewer, loading: true, pendingCount: 2 }).tab).toBe('pending')
  })

  it('opens on Proposed changes and names the error when the count fails', () => {
    expect(landingTab({ ...reviewer, error: 'pending list: 500' }))
      .toEqual({ tab: 'recommendations', error: 'pending list: 500' })
  })

  it('treats a missing or non-numeric count as zero', () => {
    expect(landingTab({ ...reviewer, pendingCount: undefined }).tab).toBe('recommendations')
    expect(landingTab({ ...reviewer, pendingCount: Number.NaN }).tab).toBe('recommendations')
    expect(landingTab({ ...reviewer, pendingCount: -1 }).tab).toBe('recommendations')
  })

  it('treats no input as a viewer', () => {
    expect(landingTab({})).toEqual({ tab: 'recommendations', error: null })
    expect(landingTab()).toEqual({ tab: 'recommendations', error: null })
  })
})

// Reviewer P3: a database whose plan source could not be read made the tab
// show '?', yet the landing logic still chose a tab from that lower bound.
describe('pendingCountState', () => {
  const ok = { data: { pending: [], errors: [] }, loading: false, error: null }
  const q = plans => ({ pending: ok, managed: { ...ok, data: {} }, plans })

  it('names the databases whose plan source could not be read', () => {
    const plans = { ...ok, data: { items: [], errors: [
      { source: 'plans', database: 'orders', error: 'timeout' },
      { source: 'plans', error: 'pool closed' },
    ] } }
    const state = pendingCountState(q(plans), 0)
    expect(state.error).toBe('could not read the plans of orders (timeout), '
      + 'plans (pool closed)')
    expect(landingTab({ canReview: true, ...state }))
      .toEqual({ tab: 'recommendations', error: state.error })
  })

  it('joins queue and plan source errors', () => {
    const pending = { ...ok, data: { pending: [], errors: [
      { database: 'billing', error: 'denied' }] } }
    const plans = { ...ok, data: { items: [], errors: [
      { source: 'plans', database: 'orders', error: 'timeout' }] } }
    expect(pendingCountState({ ...q(plans), pending }, 0).error).toBe(
      'could not read the queue of billing (denied); '
      + 'could not read the plans of orders (timeout)')
  })

  it('reports no error when every source was read', () => {
    expect(pendingCountState(q({ ...ok, data: { items: [], errors: [] } }), 2))
      .toEqual({ pendingCount: 2, loading: false, error: null })
  })

  it('tolerates an absent plan source (viewer or older server)', () => {
    expect(pendingCountState(q(undefined), 0))
      .toEqual({ pendingCount: 0, loading: false, error: null })
  })
})
