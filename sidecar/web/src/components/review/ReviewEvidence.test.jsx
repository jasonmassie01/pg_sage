import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { DeepReview } from './DeepReview'

// Read-only render. Concurrent decisions and approval failures use the actual HTTP store in Go.
const pilot = { revision: 'v1', advisory_only: true, status: 'proposed',
  proposal: { target: 'test.table', sql: 'CREATE INDEX ...' } }
const plan = { revision: 'v1', plan_id: 81, plan_hash: 'digest', status: 'proposed' }
const review = props => <DeepReview database="payments & orders"
  run={{ run_id: 22, state: 'concluded', discovery: { pilot }, ...props }} />

it('links the exact scoped plan, preserves the distinction between proposal and effect', () => {
  const { rerender } = render(review({ plan }))
  expect(screen.getByRole('link', { name: /plan #81/i })).toHaveAttribute(
    'href', '#/changes?tab=plans&plan=81&database=payments%20%26%20orders')
  expect(screen.getByText(/awaiting approval/i)).toBeInTheDocument()
  expect(screen.queryByText(/no changes submitted/i)).toBeNull()
  expect(screen.queryByRole('button')).toBeNull()
  rerender(review({ plan: { ...plan, expired: true } }))
  expect(screen.getByText(/change expired/i)).toBeInTheDocument()
  expect(screen.queryByText(/awaiting approval/i)).toBeNull()
  rerender(review({ plan: { ...plan, status: 'rejected', reason: 'declined' } }))
  expect(screen.getByText(/Rejected/)).toBeInTheDocument()
  expect(screen.queryByText(/awaiting approval/i)).toBeNull()
  rerender(review({ plan: { ...plan, status: 'completed', verdict: 'improved',
    action_id: 62, measurement: { calls: 0 } } }))
  expect(screen.getByText(/action #62/i)).toBeInTheDocument()
  expect(screen.getByText('Watch result · improved')).toBeInTheDocument()
  expect(screen.getByText(/improved/)).toBeInTheDocument()
  expect(screen.getByText('calls · 0')).toBeInTheDocument()
})

it('never links an invalid or drifted recommendation and handles older reports', () => {
  const { rerender } = render(review({}))
  expect(screen.getByText(/no changes submitted/i)).toBeInTheDocument()
  for (const bad of [{ ...plan, revision: 'v2' }, { ...plan, plan_id: -1 }, {}]) {
    rerender(review({ plan: bad }))
    expect(screen.queryByRole('link')).toBeNull()
    expect(screen.getByText(/plan link unavailable/i)).toBeInTheDocument()
  }
})

it('shows missing prices, measured zero, observations and plan changes', () => {
  const usage = { runs: 2, priced_runs: 1, input_tokens: 45, output_tokens: 0, cost_usd: null }
  const stages = [{ name: 'index_retirement', state: 'partial', output: {
    topic: 'index_retirement', source: 'indexes.json', state: 'unknown',
    values: { local_scans: 0 }, next: 'Check replica history', alternative: 'Rare workload',
  } }]
  const discovery = { contrast: { plan: 'changed', prior_rows: 71, recent_rows: 41 } }
  const { rerender } = render(review({ usage, stages, discovery }))
  for (const s of [/cost unknown/i, /45 input/, /0 output/, /local scans · 0/,
    /Check replica history/, /Rare workload/, /plan changed/i, /71 → 41/]) {
    expect(screen.getByText(s)).toBeInTheDocument()
  }
  rerender(review({ usage: { ...usage, priced_runs: 2, cost_usd: 0 } }))
  expect(screen.getByText(/USD 0/)).toBeInTheDocument()
})

it('separates refreshed statistics from the intervention and hides unsafe drafts', () => {
  const output = { cleaned: true, reason: 'improved estimate',
    before: { estimated_rows: 5, actual_rows: 100 },
    control: { estimated_rows: 6, actual_rows: 100 },
    after: { estimated_rows: 100, actual_rows: 100 },
    proposal: { set: { sql: 'change target' }, verification: 'Check selectivity' } }
  const exp = data => review({ stages: [{ name: 'experiment', state: 'done', output: data }] })
  const { rerender } = render(exp(output))
  expect(screen.getByText(/refresh alone.*6.*100/i)).toBeInTheDocument()
  expect(screen.getByText(/higher target.*100.*100/i)).toBeInTheDocument()
  expect(screen.getByText('Check selectivity')).toBeInTheDocument()
  rerender(exp({ ...output, cleaned: false }))
  expect(screen.queryByText('change target')).toBeNull()
  expect(screen.getByText(/cleanup unconfirmed/i)).toBeInTheDocument()
})

it('keeps unranked evidence visible without offering approval or rendering markup', () => {
  const item = { candidate_id: 'av1', kind: 'vacuum_debt', target: 'public.orders',
    reason: 'kept by 0 of 1 runs', evidence_ids: ['table/av/orders'] }
  const stage = { name: 'model_request_1', state: 'done',
    output: { model: 'local-eval', tool_policy: 'readers/3', prompt_sha256: ['digest'] } }
  const { rerender } = render(review({ stages: [stage],
    report: { analysis: { ranked: [], dropped: [item] } } }))
  for (const t of [/vacuum debt.*public.orders/, /kept by 0/, /table\/av\/orders/,
    /local-eval/, /readers\/3/, /digest/]) {
    expect(screen.getByText(t)).toBeInTheDocument()
  }
  expect(screen.queryByRole('button')).toBeNull()
  rerender(review({ report: { analysis: { dropped: [{ candidate_id: '<b>old</b>' }] } } }))
  expect(screen.getByText(/<b>old<\/b>/).querySelector('b')).toBeNull()
})

it('distinguishes zero query time from unavailable or invalid comparisons', () => {
  const withRatio = ratio => review({ discovery: { query_id: '42', ratio } })
  const { rerender } = render(withRatio(0))
  expect(screen.getByText(/0\.00× baseline/)).toBeInTheDocument()
  for (const bad of [undefined, null, '', '0', false, -1, NaN, Infinity]) {
    rerender(withRatio(bad))
    expect(screen.queryByText(/× baseline/)).toBeNull()
  }
  rerender(withRatio(1.25))
  expect(screen.getByText(/1\.25× baseline/)).toBeInTheDocument()
})

it('keeps the skip reason without reporting an unrequested clone or its costs', () => {
  const skipped = (reason, output) => review({
    stages: [{ name: 'experiment', state: 'skipped', reason, output }],
  })
  const { rerender } = render(skipped('clone experiments disabled',
    { skip_code: 'disabled', details: null }))
  expect(screen.getByText(/experiment · skipped.*clone experiments disabled/)).toBeInTheDocument()
  expect(screen.queryByText(/cleanup unconfirmed/i)).toBeNull()
  expect(screen.queryByText('Clone cost unknown')).toBeNull()
  rerender(skipped('no column statistics candidate', { skip_code: 'not_applicable' }))
  expect(screen.getByText(/no column statistics candidate/)).toBeInTheDocument()
  expect(screen.queryByText(/Clone experiment ·/)).toBeNull()
  rerender(skipped('no approved clone adapter', null))
  expect(screen.queryByText(/Clone experiment ·/)).toBeNull()
})

it('warns when a previously requested clone has no recorded result', () => {
  const stages = [{ name: 'experiment', state: 'partial',
    reason: 'Prior clone result unavailable. Check cleanup receipts before any new experiment.',
    output: { status: 'unavailable', error_class: 'missing_result',
      request_attempt: 1, retryable: false } }]
  render(review({ stages }))
  expect(screen.getByText(/Check cleanup receipts/)).toBeInTheDocument()
  expect(screen.getByText(/Clone experiment · cleanup unconfirmed/)).toBeInTheDocument()
  expect(screen.getByText('Clone cost unknown')).toBeInTheDocument()
  expect(screen.queryByText(/Statistics advice/)).toBeNull()
})

it.each(['rejected', 'cancelled', 'voided'])(
  'a %s decision does not leave an unstarted stage marked as pending', status => {
    const closed = { ...plan, status, step_state: 'pending', expired: true }
    render(review({ plan: closed }))
    expect(screen.getByText(status[0].toUpperCase() + status.slice(1))).toBeInTheDocument()
    expect(screen.queryByText(/pending|not started|awaiting approval|expired/i)).toBeNull()
  })

it('preserves identifiers in human decisions and still labels actual stage work', () => {
  const reason = 'Check public.batch_run with night_shift first'
  const { rerender } = render(review({ plan: { ...plan, status: 'rejected', reason } }))
  expect(screen.getByText(reason)).toBeInTheDocument()
  rerender(review({ plan: { ...plan, status: 'cancelled', reason, step_state: 'reverted' } }))
  expect(screen.getByText(reason)).toBeInTheDocument()
  expect(screen.getByText('Cancelled · Reverted')).toBeInTheDocument()
  rerender(review({ plan: { ...plan, status: 'running', step_state: 'awaiting_approval' } }))
  expect(screen.getByText('Running · Waiting for its own approval')).toBeInTheDocument()
  expect(screen.queryByText(reason)).toBeNull()
})

// The API embeds coordinator.View. Only analysis.dropped[*].claims has
// checked observations for the withheld candidate. This path has no requests.
const outside = dropped => review({ report: { analysis: { dropped,
  rejected: [{ item: 'private rejected title' }],
  dropped_claims: [{ text: 'private filtered observation', reason: 'ungrounded' }],
} } })
const withheld = { candidate_id: 'idx1', kind: 'unused_index', target: 'public.orders_idx',
  reason: 'A reviewer requested more evidence.', evidence_ids: ['index/idx/public.orders_idx'] }
const observation = { text: 'Check replica usage before removing this index.',
  evidence_ids: ['cand:idx1', 'review/22/1/index_usage'], aliases: ['E1', 'E6'] }

it('opens cited advisory observations in their own withheld issue, without approval', async () => {
  const user = userEvent.setup()
  render(outside([{ ...withheld, claims: [observation, {
    text: 'The workload baseline is incomplete.', evidence_ids: ['coverage/window/all'],
  }] }, { ...withheld, candidate_id: 'idx2', target: 'public.other_idx', claims: [{
    text: 'A separate issue.', evidence_ids: ['cand:idx2'],
  }] }]))
  expect(screen.getByText(/Issues outside the model ranking · 2/)).toBeVisible()
  expect(screen.getAllByText(withheld.reason)).toHaveLength(2)
  const summary = screen.getByText('Advisory model observations · 2', { selector: 'summary' })
  const panel = summary.closest('details')
  expect(panel).toHaveAccessibleName(/public\.orders_idx/)
  expect(panel).not.toHaveAttribute('open')
  expect(screen.getByText(observation.text)).not.toBeVisible()
  await user.click(summary)
  expect(panel).toHaveAttribute('open')
  const items = within(panel).getAllByRole('listitem')
  expect(items).toHaveLength(2)
  expect(items[0]).toHaveTextContent(observation.text)
  for (const id of observation.evidence_ids) expect(items[0]).toHaveTextContent(id)
  expect(items[0]).not.toHaveTextContent('coverage/window/all')
  expect(items[1]).toHaveTextContent('coverage/window/all')
  expect(items[1]).not.toHaveTextContent('cand:idx1')
  expect(screen.getByText('A separate issue.')).not.toBeVisible()
  expect(screen.queryByText(/private|\bE[16]\b/)).toBeNull()
  expect(screen.queryByRole('button')).toBeNull()
  expect(within(panel).queryByRole('link')).toBeNull()
  await user.click(summary)
  expect(screen.getByText(observation.text)).not.toBeVisible()
})

it('ignores malformed and uncited observations while retaining the cited subset', () => {
  const bad = { text: 'private unsupported statement', aliases: ['E3'] }
  const invalid = [null, true, '', {}, { text: {}, evidence_ids: ['cand:idx1'] },
    { text: '   ', evidence_ids: ['cand:idx1'] }, bad,
    ...[null, 'cand:idx1', [], [''], ['  '], [false], [{}], ['E3'], ['cand:'], ['cand:idx1', null]]
      .map(evidence_ids => ({ ...bad, evidence_ids }))]
  const { rerender } = render(outside([{ ...withheld, claims: [...invalid, observation] }]))
  expect(screen.getByText('Advisory model observations · 1')).toBeInTheDocument()
  expect(screen.getByText(observation.text)).toBeInTheDocument()
  expect(screen.queryByText(/private/)).toBeNull()
  for (const claims of [undefined, null, 'not an array', {}, [], invalid]) {
    rerender(outside([{ ...withheld, claims }]))
    expect(screen.getByText(withheld.reason)).toBeVisible()
    expect(screen.getByText(withheld.evidence_ids[0])).toBeVisible()
    expect(screen.queryByText(/Advisory model observations|private/)).toBeNull()
  }
})

it('keeps a malformed withheld group from obscuring other review evidence', () => {
  const { rerender } = render(outside(null))
  for (const bad of ['bad', {}, [null, false, {}, { candidate_id: {} }]]) {
    rerender(outside(bad))
    expect(screen.queryByText(/Issues outside the model ranking/)).toBeNull()
  }
  rerender(outside([null, { candidate_id: 'older', kind: {}, target: [], reason: {},
    evidence_ids: 'invalid' }, { ...withheld, claims: [observation] }]))
  expect(screen.getByText(/older/)).toBeVisible()
  expect(screen.getByText(withheld.reason)).toBeVisible()
  expect(screen.getByText(observation.text)).toBeInTheDocument()
})

it('wraps long observations and citations as literal text even with HTML syntax', async () => {
  const text = '<img src=x onerror=alert(1)>' + 'x'.repeat(1100)
  const id = 'index/idx/<b>literal</b>.' + 'y'.repeat(300)
  render(outside([{ ...withheld, claims: [{ text, evidence_ids: [id] }] }]))
  const summary = screen.getByText(/Advisory model observations/)
  await userEvent.setup().click(summary)
  const panel = summary.closest('details')
  expect(panel).toHaveStyle({ overflowWrap: 'anywhere' })
  expect(screen.getByText(text)).toBeVisible()
  expect(panel).toHaveTextContent(id)
  expect(panel.querySelector('img, b, a, button')).toBeNull()
})

it('presents each baseline separately and hides incomplete comparisons', () => {
  const contrast = {
    plan: 'changed', prior_rows: 100, recent_rows: 410,
    prior_temp_blocks_written: 0, recent_temp_blocks_written: 402,
    prior_shared_reads: 7, recent_shared_reads: 0,
  }
  const { rerender } = render(review({ discovery: { contrast } }))
  expect(screen.getByText('Query plan changed · rows 100 → 410')).toBeVisible()
  expect(screen.getByText('Temporary blocks written · 0 → 402')).toBeVisible()
  expect(screen.getByText('Shared blocks read · 7 → 0')).toBeVisible()
  rerender(review({ discovery: { contrast: {
    ...contrast, prior_temp_blocks_written: null, recent_shared_reads: undefined,
  } } }))
  expect(screen.getByText('Query plan changed · rows 100 → 410')).toBeVisible()
  expect(screen.queryByText(/Temporary blocks written|Shared blocks read/)).toBeNull()
})

it('labels priced clone estimates explicitly and keeps unknown prices distinct', () => {
  const estimate = cost => review({
    stages: [{ name: 'experiment', state: 'done', output: { cost, cleaned: true } }],
  })
  const { rerender } = render(estimate({ priced: true, currency: 'USD', amount: 0 }))
  expect(screen.getByText('Clone estimate · USD 0')).toBeInTheDocument()
  rerender(estimate({ priced: true, currency: 'USD', amount: 4.25 }))
  expect(screen.getByText('Clone estimate · USD 4.25')).toBeInTheDocument()
  rerender(estimate({ priced: false }))
  expect(screen.queryByText(/Clone estimate/)).toBeNull()
  expect(screen.getByText('Clone cost unknown')).toBeInTheDocument()
})

it('omits malformed counters without losing valid plan and read evidence', () => {
  const contrast = {
    plan: 'stable', prior_rows: 0, recent_rows: 0, prior_temp_blocks_written: 0,
    recent_temp_blocks_written: 1, prior_shared_reads: 0, recent_shared_reads: 8,
  }
  const { rerender } = render(review({ discovery: { contrast } }))
  expect(screen.getByText('Query plan stable · rows 0 → 0')).toBeVisible()
  for (const bad of [null, '', '7', -1, 0.5, Infinity, NaN, {}, Number.MAX_SAFE_INTEGER + 1]) {
    rerender(review({ discovery: { contrast: {
      ...contrast, prior_rows: bad, recent_temp_blocks_written: bad,
    } } }))
    expect(screen.getByText('Query plan stable')).toBeVisible()
    expect(screen.queryByText(/Temporary blocks written|rows .*→/)).toBeNull()
    expect(screen.getByText('Shared blocks read · 0 → 8')).toBeVisible()
  }
})

it('explains the evidence limit without promising approval after the issue clears', () => {
  const current = { ...plan, expires_at: '2099-12-17T15:12:00Z' }
  const { rerender } = render(review({ plan: current }))
  expect(screen.getByText(/at the latest/i)).toHaveTextContent(/issue clears/i)
  expect(screen.queryByText(/evidence valid until/i)).toBeNull()
  rerender(review({ plan: { ...current, expired: true } }))
  expect(screen.getByText(/change expired/i)).toBeVisible()
  expect(screen.queryByText(/at the latest|evidence valid until/i)).toBeNull()
})
