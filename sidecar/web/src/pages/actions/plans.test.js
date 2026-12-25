import { describe, expect, it } from 'vitest'
import {
  dependants, expectedText, gateText, haltSummary, measuredText, planHref,
  originText, planParam, stageStatus, tierText, upToChoices,
} from './plans'
import { coverageFor, planStep, proposedPlan, withStates } from './planTestData'

// ux-03: the plan review's pure rules. No concurrent access tests here:
// every helper is a pure function of its arguments.

describe('planHref and planParam', () => {
  it('links to the plan on the Plans tab with its database', () => {
    expect(planHref(7, 'orders db')).toBe('#/changes?tab=plans&plan=7&database=orders+db')
    expect(planHref(7, '')).toBe('#/changes?tab=plans&plan=7')
  })

  it('reads only a positive integer plan id', () => {
    expect(planParam('#/actions?tab=plans&plan=7')).toBe('7')
    for (const bad of ['#/actions?plan=0', '#/actions?plan=-1', '#/actions?plan=7x',
      '#/actions?plan=07', '#/actions', '', '#/actions?plan=99999999999999999999']) {
      expect(planParam(bad), bad).toBe('')
    }
  })
})

describe('upToChoices', () => {
  const steps = [1, 2, 3, 4, 5].map(n => planStep(n * 10, n, `i${n}`))

  it('offers every stage but the last when none is never-automatic', () => {
    expect(upToChoices(steps, coverageFor(steps))).toEqual([1, 2, 3, 4])
  })

  it('stops before the first never-automatic stage', () => {
    const cov = coverageFor(steps, { 3: { needs_own_approval: true } })
    expect(upToChoices(steps, cov)).toEqual([1, 2])
  })

  it('offers nothing when stage 1 is never-automatic, or for one or zero stages', () => {
    expect(upToChoices(steps, coverageFor(steps, { 1: { needs_own_approval: true } })))
      .toEqual([])
    expect(upToChoices(steps.slice(0, 1), coverageFor(steps.slice(0, 1)))).toEqual([])
    expect(upToChoices([], [])).toEqual([])
    expect(upToChoices(null, null)).toEqual([])
  })
})

describe('dependants', () => {
  it('follows edges transitively, in ordinal order, without the stage itself', () => {
    const edges = [{ from: 1, to: 3 }, { from: 3, to: 2 }, { from: 2, to: 4 },
      { from: 5, to: 6 }]
    expect(dependants(edges, 1)).toEqual([2, 3, 4])
    expect(dependants(edges, 4)).toEqual([])
    expect(dependants(null, 1)).toEqual([])
  })

  it('ends on a cycle', () => {
    expect(dependants([{ from: 1, to: 2 }, { from: 2, to: 1 }], 1)).toEqual([2])
  })
})

describe('haltSummary', () => {
  it('names the halted stage, what was reverted, kept and never started', () => {
    const steps = [1, 2, 3, 4, 5].map(n => planStep(n * 10, n, `i${n}`))
    const detail = withStates(proposedPlan({ steps }), 'halted', {
      1: { state: 'kept', verdict: 'improved' }, 2: { state: 'kept', verdict: 'no_change' },
      3: { state: 'reverted', verdict: 'regressed', state_reason: 'blocks per call rose 40%' },
    })
    expect(haltSummary(detail.plan)).toEqual({ halted: 3, reason: 'blocks per call rose 40%',
      reverted: [3], kept: [1, 2], notStarted: [4, 5] })
  })

  it('prefers a stage in the halted state', () => {
    const detail = withStates(proposedPlan(), 'halted', {
      1: { state: 'kept' }, 2: { state: 'halted', state_reason: 'inconclusive' } })
    expect(haltSummary(detail.plan)).toMatchObject({ halted: 2, reason: 'inconclusive',
      kept: [1], reverted: [], notStarted: [3] })
  })

  it('names the regressed stage, not the checkpoint walk, after revert_to_checkpoint', () => {
    // Stage 4 regressed; the walk back to the checkpoint at 1 also reverted
    // 2 and 3, which had been kept. The plan halted at stage 4.
    const steps = [1, 2, 3, 4, 5].map(n => planStep(n * 10, n, `i${n}`))
    const walk = 'revert_to_checkpoint from step 4'
    const detail = withStates(proposedPlan({ steps }), 'halted', {
      1: { state: 'kept', verdict: 'improved' },
      2: { state: 'reverted', verdict: 'improved', state_reason: walk },
      3: { state: 'reverted', verdict: 'no_change', state_reason: walk },
      4: { state: 'reverted', verdict: 'regressed', state_reason: 'time per call rose 25%' },
    })
    expect(haltSummary(detail.plan)).toEqual({ halted: 4, reason: 'time per call rose 25%',
      reverted: [2, 3, 4], kept: [1], notStarted: [5] })
  })

  it('names a stage whose revert failed over the stages reverted before it', () => {
    const detail = withStates(proposedPlan(), 'halted', {
      1: { state: 'failed', state_reason: 'the revert did not land' },
      2: { state: 'reverted', verdict: 'regressed' } })
    expect(haltSummary(detail.plan)).toMatchObject({ halted: 1,
      reason: 'the revert did not land', reverted: [2] })
  })

  it('reports the current regression even when a person resumed past another one', () => {
    const halted = withStates(proposedPlan(), 'halted', {
      1: { state: 'kept', verdict: 'regressed', state_reason: 'Buffer reads rose' },
      2: { state: 'reverted', verdict: 'regressed', resumed_at: '2026-11-19T10:04:00Z' },
      3: { state: 'skipped', state_reason: 'Earlier attempt failed', attempt: 1 },
    })
    expect(haltSummary(halted.plan)).toMatchObject({ halted: 1, reason: 'Buffer reads rose',
      reverted: [2], kept: [1], notStarted: [] })
  })

  it('never calls queued, attempted or unknown work unstarted', () => {
    const halted = withStates(proposedPlan(), 'halted', {
      1: { state: 'pending', attempt: 1 }, 2: { state: 'queued' }, 3: { state: '' },
    })
    expect(haltSummary(halted.plan)).toMatchObject({ halted: null, notStarted: [] })
  })

  it('does not blame a previous revert when an operator task expires', () => {
    const detail = withStates(proposedPlan(), 'halted', {
      1: { state: 'reverted', resumed_at: '2026-11-19T10:04:00Z' },
      2: { state: 'skipped', verdict: 'expired', state_reason: 'setting not observed' },
    })
    expect(haltSummary(detail.plan)).toMatchObject({ halted: 2, reason: 'setting not observed',
      notStarted: [3] })
  })

  it('is null for a plan that is not halted', () => {
    expect(haltSummary(proposedPlan().plan)).toBeNull()
    expect(haltSummary(null)).toBeNull()
  })
})

describe('stage words', () => {
  it('says each runtime state in words, and verified for a kept improvement', () => {
    expect(stageStatus({ state: 'pending' })).toBe('Not started')
    expect(stageStatus({ state: 'running' })).toBe('Running')
    expect(stageStatus({ state: 'kept', verdict: 'improved' })).toBe('Verified: kept')
    expect(stageStatus({ state: 'kept', verdict: 'no_change' })).toBe('Kept: no change')
    expect(stageStatus({ state: 'reverted' })).toBe('Reverted')
    expect(stageStatus({ state: 'awaiting_operator' })).toBe('Waiting for you to run it')
    expect(stageStatus({ state: 'mystery' })).toBe('mystery')
    expect(stageStatus(undefined)).toBe('State unavailable')
    expect(stageStatus({ state: '' })).toBe('State unavailable')
    expect(stageStatus({ state: 'constructor' })).toBe('constructor')
    expect(stageStatus({ state: 'pending', attempt: 1 })).toBe('Pending after an attempt')
  })

  it('says the expected effect with or without a size', () => {
    expect(expectedText(planStep(1, 1, 'a', { expected_pct: 30 })))
      .toBe('blocks per call down 30%')
    expect(expectedText(planStep(1, 1, 'a'))).toBe('blocks per call down (size not estimated)')
    expect(expectedText(planStep(1, 1, 'a', { expected_direction: 'none',
      metric: 'readback' }))).toBe('setting reads back as set')
  })

  it('says the measured effect, or not measured yet', () => {
    expect(measuredText({ measured: { metric: 'blocks_per_call', change_pct: -32.46 } }))
      .toBe('blocks per call -32.5%')
    expect(measuredText({ measured: null, measured_reason: 'too few calls' }))
      .toBe('not measured yet: too few calls')
    expect(measuredText(undefined)).toBe('not measured yet')
  })

  it('says the ledger could not be read instead of not measured yet', () => {
    expect(measuredText(undefined, 'ledger down (500)'))
      .toBe('could not be read: ledger down (500)')
    expect(measuredText({ measured: { metric: 'blocks_per_call', change_pct: -10 } },
      'ledger down (500)')).toBe('blocks per call -10%')
  })

  it('names the ladder tier from the ledger row, else from the expected source', () => {
    expect(tierText(planStep(1, 1, 'a'), { tier: 'clone' })).toBe('Tested on a clone')
    expect(tierText(planStep(1, 1, 'a'), undefined)).toBe('Tested on plans only')
    expect(tierText(planStep(1, 1, 'a', { expected_source: 'canary' })))
      .toBe('Tested in production')
    expect(tierText(planStep(1, 1, 'a', { expected_source: 'none' })))
      .toBe('No pre-production test recorded')
  })

  it('uses actual outcomes and never promises automatic execution of covered work', () => {
    const s = planStep(1, 1, 'a')
    const rule = { covered: true, by: 'plan', needs_own_approval: false }
    const text = gateText(s, [{ ordinal: 3, kind: 'action', rule }])
    expect(text).toContain('Stage 3 has plan approval.')
    expect(text).toContain('Attempt guarded removal of the new index on regression.')
    expect(text).not.toMatch(/automatic|next stage starts|final stage/i)
    const held = { covered: false, needs_own_approval: true, reason: 'drops an object' }
    const own = gateText(s, [{ ordinal: 4, kind: 'action', rule: held }])
    expect(own).toContain('Stage 4 needs separate approval.')
    expect(own).toContain('drops an object')
  })

  it('describes the final gate only for a known terminal stage', () => {
    const s = planStep(1, 1, 'a')
    const final = gateText(s, null)
    expect(final).toContain('Final stage. Verify for up to 60 minutes.')
    expect(final).toContain('Keep the change on improvement or no change.')
    expect(final).toContain('Attempt guarded removal of the new index on regression.')
    expect(final).toContain('Halt for review on an inconclusive result, ' +
      'an unverifiable result, or expiry.')
    expect(final).toContain('A regression halts the plan.')
  })

  it('respects custom final actions without promising the default rollback', () => {
    const s = planStep(1, 1, 'a', { on_regressed: 'halt_ask', on_expired: 'keep',
      on_inconclusive: 'revert_to_checkpoint', on_unverifiable: 'keep', deadline_minutes: 1 })
    const final = gateText(s, null)
    expect(final).toContain('Verify for up to 1 minute.')
    expect(final).toContain('Keep the change on improvement, no change, ' +
      'an unverifiable result, or expiry.')
    expect(final).toContain('Attempt rollback to the checkpoint on an inconclusive result.')
    expect(final).toContain('Halt for review on regression.')
    expect(final).not.toContain('removal')
    expect(final).not.toContain('completes')
  })

  it('distinguishes manual work, checks and non-index recovery', () => {
    const s = planStep(1, 1, 'a')
    const operator = gateText({ ...s, kind: 'operator' }, null)
    expect(operator).toContain('Only an operator can undo this change.')
    expect(operator).not.toContain('removal')
    expect(gateText({ ...s, kind: 'check' }, null))
      .toContain('A failed or inconclusive check halts the plan.')
    const action = gateText({ ...s, action_type: 'set_postgres_conf' }, null)
    expect(action).toContain('Attempt to revert this stage on regression.')
    expect(action).not.toContain('index')
  })

  it.each([null, {}, { kind: 'unknown' },
    planStep(1, 1, 'a', { deadline_minutes: 0 }),
    planStep(1, 1, 'a', { deadline_minutes: '60' }),
    planStep(1, 1, 'a', { on_no_change: 'constructor' }),
    planStep(1, 1, 'a', { on_regressed: null }),
  ])('withholds inaccurate final rules for a malformed stage %#', step => {
    expect(gateText(step, null)).toBe('Final stage rules unavailable.')
  })
})

// The review pilot stores its receipt digest as created_by. A digest is not an
// author, and the Origin line already has the source run to name.
describe('originText', () => {
  const digest = 'ab'.repeat(32)
  it('names the Deep Review investigation of a review-pilot plan, without its digest', () => {
    const text = originText({ origin: 'generator', origin_ref: 'review-pilot:8',
      created_by: 'review-pilot:' + digest })
    expect(text).toBe('Deep Review investigation #8 (plan generator)')
    expect(text).not.toMatch(/[0-9a-f]{64}/)
  })

  it('never prints a review-pilot digest as the author of another origin', () => {
    const text = originText({ origin: 'generator', origin_ref: 'review-pilot:0',
      created_by: 'review-pilot:' + digest })
    expect(text).toBe('the plan generator, review-pilot:0')
  })

  it('keeps the author of other plans', () => {
    expect(originText({ origin: 'person', created_by: 'alice' })).toBe('a person, by alice')
    expect(originText({ origin: 'model', model: 'm1', origin_ref: 'case:3', created_by: 'bot' }))
      .toBe('a model (m1), case:3, by bot')
  })
})
