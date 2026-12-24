import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { jsonResponse, PLAN_HASH, proposedPlan, reviewProposal, withStates } from './planTestData'
import { PlanView } from './PlanView'
import { PlansTab } from './PlansTab'

const large = '9007199254740993'
const twin = '9007199254740992'
const high = { id: Number(large), id_text: large }
const button = name => screen.getByRole('button', { name })
const all = 'Approve all 3 stages'

function mount(detail, { mode = 'advisory', id = '7', rows = [], pollMs = 0 } = {}) {
  const posts = []
  const gets = []
  const source = { detail }
  vi.stubGlobal('fetch', vi.fn(async (url, init = {}) => {
    if (init.method === 'POST') {
      posts.push([url, JSON.parse(init.body)])
      return jsonResponse({ ok: true, status: 'approved' })
    }
    gets.push(url)
    if (url.startsWith('/api/v1/outcomes')) return jsonResponse({ rows })
    return source.detail instanceof Response ? source.detail.clone() : jsonResponse(source.detail)
  }))
  render(<PlanView id={id} database="orders" canReview modeForDatabase={() => mode}
    pollMs={pollMs} />)
  return { gets, posts, source }
}

function before(a, b) {
  expect(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
}
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

it('shows scope, SQL, rollback, observation and coverage before plan approval', async () => {
  const detail = proposedPlan()
  detail.coverage[2].needs_own_approval = true
  const { posts } = mount(detail, { mode: 'observation' })
  const head = await screen.findByTestId('plan-header')
  expect(head).toHaveTextContent('orders · Plan #7')
  const sql = screen.getByTestId('plan-stage-sql-3')
  expect(sql).toHaveTextContent('CREATE INDEX CONCURRENTLY idx_c')
  const eligible = button('Approve eligible stages')
  expect(screen.queryByRole('button', { name: all })).toBeNull()
  before(sql, eligible)
  before(screen.getByTestId('plan-stage-rollback-3'), button('Reject plan'))
  before(screen.getByTestId('plan-approval-observation'), eligible)
  const box = within(screen.getByTestId('plan-approval'))
  before(box.getByText(/stage 3 always needs/i), eligible)
  expect(box.getByText(/step by step.*separate approval/i)).toBeVisible()
  expect(posts).toEqual([])
})

it('shows the observation consequence before individual stage approval', async () => {
  const active = withStates(proposedPlan(), 'approved', {})
  active.approvals = [{ plan_id: 7, plan_hash: PLAN_HASH, mode: 'step' }]
  mount(active, { mode: 'observation' })
  before(await screen.findByTestId('plan-stage-observation-1'), button('Approve stage 1'))
})

it.each([
  ['database', { database: 'different' }],
  ['unspecified scope', { database: '' }],
  ['plan', { plan: { id: 8 } }],
  ['rounded', { plan: { id: Number(large) } }],
  ['conflicting', { plan: { id_text: '8' } }],
  ['array', { plan: { id: [7] } }],
  ['no target', { plan: { id: null } }],
])('withholds a mismatched %s response before following any of its links', async (_, patch) => {
  const data = withStates(proposedPlan(patch), 'running', { 1: { action_log_id: 55 } })
  const { gets, posts } = mount(data)
  const head = await screen.findByTestId('plan-header')
  expect(head).toHaveTextContent(/cannot verify|could not verify/i)
  expect(head).not.toHaveTextContent(data.plan.goal)
  expect(screen.queryByTestId('plan-stages')).toBeNull()
  expect(screen.queryByRole('button', { name: /approve|cancel|reject/i })).toBeNull()
  expect(gets).toEqual(['/api/v1/plans/7?database=orders'])
  expect(posts).toEqual([])
})

it.each([
  ['hash', d => { d.plan_hash = '4e'.repeat(32) }],
  ['missing hash', d => { delete d.plan_hash; delete d.plan.plan_hash }],
  ['duplicate step', d => { d.plan.steps[0].id = d.plan.steps[1].id }],
  ['missing rule', d => { d.coverage.pop() }],
  ['wrong rule', d => { d.coverage[0].step_id = 99 }],
  ['rounded rule', d => {
    Object.assign(d.plan.steps[0], high)
    Object.assign(d.coverage[0], { step_id: high.id, step_id_text: twin })
  }],
  ['missing SQL', d => { d.plan.steps[0].proposed_sql = '   ' }],
  ['missing step', d => { d.plan.steps[0].id = 0 }],
  ['duplicate rule', d => { d.coverage.push(d.coverage[0]) }],
  ['rounded stage', d => { d.plan.steps[0].id = Number(large) }],
])('keeps the evidence visible and cannot approve a %s', async (_, damage) => {
  const data = proposedPlan()
  damage(data)
  const { posts } = mount(data)
  await screen.findByTestId('plan-stage-3')
  expect(screen.queryByRole('button', { name: /^Approve/ })).toBeNull()
  expect(screen.getByRole('alert')).toHaveTextContent(/refresh/i)
  expect(posts).toEqual([])
})

it('posts exactly the displayed large plan and stage, including adjacent rounded IDs', async () => {
  const base = withStates(proposedPlan({ plan: high }), 'approved', {})
  Object.assign(base.plan.steps[1], high)
  base.coverage[1].step_id = high.id
  base.coverage[1].step_id_text = large
  base.approvals = [{ plan_id: high.id, plan_hash: PLAN_HASH, mode: 'step' }]
  const { posts } = mount(base, { id: large })
  const stage = await screen.findByRole('button', { name: 'Approve stage 2' })
  expect(screen.getByTestId('plan-header')).toHaveTextContent('orders · Plan #' + large)
  await act(async () => { fireEvent.click(stage) })
  expect(posts).toEqual([
    ['/api/v1/plans/' + large + '/steps/' + large + '/approve?database=orders',
      { plan_hash: PLAN_HASH }],
  ])
})

it('rejects a rounded twin instead of following the other plan', async () => {
  const { posts } = mount(proposedPlan({ plan: high }), { id: twin })
  expect(await screen.findByTestId('plan-header')).toHaveTextContent(/verify/i)
  expect(screen.queryByRole('button', { name: /^Approve/ })).toBeNull()
  expect(posts).toEqual([])
})

it('keeps the correct measurement when the browser rounds two adjacent actions', async () => {
  const base = withStates(proposedPlan(), 'completed', {
    1: { action_log_id: Number(large) }, 2: { action_log_id: Number(twin) },
  })
  base.plan.steps[0].action_log_id_text = large
  base.plan.steps[1].action_log_id_text = twin
  const result = (id, value) => ({
    database: 'orders', plan_id: 7, action_id: Number(id), action_id_text: id,
    verdict: 'improved', measured: { metric: 'time_per_call', change_pct: value },
  })
  mount(base, { rows: [result(large, -18), result(twin, -42)] })
  const first = await screen.findByTestId('plan-stage-1')
  expect(await screen.findByText(/time per call -18%/)).toBeVisible()
  expect(first).toHaveTextContent('-18%')
  expect(first).not.toHaveTextContent('-42%')
  expect(screen.getByTestId('plan-stage-2')).toHaveTextContent('-42%')
})

it.each([
  { database: 'other' }, { plan_id: 5 }, { action_id_text: '6' },
  { database: '' }, { plan_id_text: '9' }, { action_id: Number(large) },
  { plan_measurement: { targets: { 101: null } } }, { measured_reason: {} },
  { plan_measurement: { readback: [] } }, { plan_measurement: { reason: {} } },
])('does not attribute someone else’s benefit %j', async patch => {
  const base = withStates(proposedPlan(), 'completed', { 1: { action_log_id: 501 } })
  const row = { database: 'orders', plan_id: 7, action_id: 501, ...patch, verdict: 'improved',
    measured: { metric: 'time_per_call', change_pct: -88 } }
  mount(base, { rows: [row] })
  const first = await screen.findByTestId('plan-stage-1')
  expect(await screen.findByRole('alert')).toHaveTextContent(/outcome/i)
  expect(first).toHaveTextContent('could not be read')
  expect(first).not.toHaveTextContent('-88%')
})

it('removes decision controls after a failed refresh and recovers on a fresh read', async () => {
  vi.useFakeTimers()
  const { source, posts } = mount(proposedPlan(), { pollMs: 5000 })
  await act(() => vi.advanceTimersByTimeAsync(0))
  expect(button(all)).toBeEnabled()
  source.detail = jsonResponse({ error: 'source unavailable' }, 503)
  await act(() => vi.advanceTimersByTimeAsync(5000))
  expect(screen.getByTestId('plan-stage-3')).toBeVisible()
  expect(screen.queryByRole('button', { name: /^Approve|^Reject/ })).toBeNull()
  source.detail = proposedPlan()
  await act(() => vi.advanceTimersByTimeAsync(60000))
  expect(button(all)).toBeEnabled()
  expect(posts).toEqual([])
})

it('closes approval on the evidence boundary even if the poll is idle', async () => {
  vi.useFakeTimers()
  const expires = new Date(Date.now() + 5000)
  const data = reviewProposal({ evidence_expires_at: expires.toISOString() })
  const { gets, posts } = mount(data)
  await act(() => vi.advanceTimersByTimeAsync(4999))
  expect(button('Approve the stage')).toBeEnabled()
  await act(() => vi.advanceTimersByTimeAsync(1))
  expect(screen.queryByRole('button', { name: /^Approve/ })).toBeNull()
  expect(screen.getByRole('alert')).toHaveTextContent(/expired/i)
  expect(gets).toHaveLength(1)
  expect(posts).toEqual([])
})

it.each(['plan=7&plan=8', 'plan=7&database=wrong', 'plan=7&db=orders', 'plan=0'])(
  'rejects an ambiguous handoff before requesting any plan (%s)', params => {
    window.history.replaceState(null, '', '/#/changes?tab=plans&database=orders&' + params)
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(proposedPlan())))
    render(<PlansTab database="orders" canReview />)
    expect(screen.getByRole('alert')).toHaveTextContent(/plan link/i)
    expect(fetch).not.toHaveBeenCalled()
  })

const pilotPlan = { origin: 'generator', origin_ref: 'review-pilot:12' }

it.each([
  pilotPlan, { ...pilotPlan, evidence_expires_at: null },
  { ...pilotPlan, evidence_expires_at: '2099' },
  { ...pilotPlan, evidence_expires_at: '2099-02-30T15:12:00Z' },
  { ...pilotPlan, evidence_expires_at: '2099-12-17T15:12:00' },
  { ...pilotPlan, origin_ref: 'review-pilot:012', evidence_expires_at: '2099-12-17T15:12:00Z' },
  { created_by: 'review-pilot:' + 'a'.repeat(64), origin: 'person' },
  { created_by: 'alice', evidence_expires_at: '2099-12-17T15:12:00Z' },
  { created_by: 'review-pilot:bad', evidence_expires_at: '2099-12-17T15:12:00Z' },
])('cannot approve a review whose identity or evidence window is unverified %#', async plan => {
  const { posts } = mount(reviewProposal(plan))
  const head = await screen.findByTestId('plan-header')
  expect(head).not.toHaveTextContent(/Approval closes/)
  expect(screen.getByRole('alert')).toHaveTextContent(/refresh the plan/i)
  expect(screen.queryByRole('button', { name: /^Approve/ })).toBeNull()
  expect(posts).toEqual([])
})

it('refuses approval after a clock jump before a background timer runs', async () => {
  vi.useFakeTimers()
  const at = Date.now() + 60000
  const plan = { ...pilotPlan, evidence_expires_at: new Date(at).toISOString() }
  const { posts, gets } = mount(reviewProposal(plan))
  await act(() => vi.advanceTimersByTimeAsync(0))
  const approve = button('Approve the stage')
  expect(approve).toBeEnabled()
  vi.setSystemTime(at)
  fireEvent.click(approve)
  await act(() => vi.advanceTimersByTimeAsync(0))
  expect(posts).toEqual([])
  expect(gets).toHaveLength(2)
  expect(screen.getAllByRole('alert').some(el => /expired/i.test(el.textContent))).toBe(true)
  expect(screen.queryByRole('button', { name: /^Approve/ })).toBeNull()
})

it('never offers approval for a multi-stage plan claiming a single-action review', async () => {
  const { posts } = mount(proposedPlan({ plan: { ...pilotPlan,
    evidence_expires_at: '2099-12-17T15:12:00Z', created_by: 'review-pilot:' + 'cd'.repeat(32),
  } }))
  await screen.findByTestId('plan-header')
  expect(screen.getByRole('alert')).toHaveTextContent(/refresh the plan/i)
  expect(screen.queryByRole('button', { name: /^Approve/ })).toBeNull()
  expect(posts).toEqual([])
})

it('removes the offer immediately on returning to a tab after the evidence expired', async () => {
  vi.useFakeTimers()
  const at = Date.now() + 60000
  const { posts } = mount(reviewProposal({ evidence_expires_at: new Date(at).toISOString() }))
  await act(() => vi.advanceTimersByTimeAsync(0))
  expect(button('Approve the stage')).toBeEnabled()
  vi.setSystemTime(at)
  fireEvent(document, new Event('visibilitychange'))
  expect(screen.getByRole('alert')).toHaveTextContent(/evidence expired/i)
  expect(screen.queryByRole('button', { name: /^Approve/ })).toBeNull()
  expect(screen.queryByText(/Approval closes/)).toBeNull()
  expect(posts).toEqual([])
})
