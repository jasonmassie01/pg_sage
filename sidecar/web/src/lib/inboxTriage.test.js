import { expect, it } from 'vitest'
import { firstTask, requestQueue, trustedLink } from './inboxTriage'

const request = { database: 'orders', kind: 'agent_request', id: '7', actionable: true,
  href: '#/agents?database=orders&request=7', title: 'Review read access' }
const queue = (items, role = 'operator', extra = {}) => requestQueue({
  data: { items, total: items.length, lower_bound: false, errors: [], truncated: false },
  ...extra,
}, 'orders', role)
const task = (items, rows = [], missing = null) =>
  firstTask(items, rows, missing, 'orders')
const action = { database: 'orders', action_id: '1', rollback_state: 'available',
  what: 'Created an index', verdict: 'improved' }

// Stateless. The hooks test refreshes, real-time scope changes and receipt writes.
it('distinguishes a quiet inbox from verified work and missing activity', () => {
  expect(task([])).toMatchObject({
    level: 'quiet', owner: 'none', heading: 'No follow-up due',
    state: 'No requests or changes in this window.',
  })
  expect(task([], [action]).level).toBe('good')
  expect(task([], [], { source: 'ledger' })).toMatchObject({
    level: 'warning', heading: 'Restore coverage and refresh',
  })
})

it('prioritizes failed recovery and unresolved harm over ordinary decisions or coverage', () => {
  const bad = { ...action, rollback_state: 'rollback_failed', verdict: 'regressed' }
  const lead = task([request], [action, bad], { database: 'other', source: 'ledger' })
  expect(lead.database).toBe('orders')
  expect(lead.reference).toBe('1')
  expect(lead.heading).toMatch(/recover/i)
  expect(lead.state).toMatch(/failed/i)
  expect(lead.result).toMatch(/regress/i)
  expect(lead.owner).toBe('operator')
})

it.each([
  ['pending', 'sage', /observ|verif/i, /unproven/i],
  ['expired', 'operator', /verif/i, /unproven/i],
  ['inconclusive', 'operator', /verif/i, /unproven/i],
  ['unverifiable', 'operator', /verif/i, /unproven/i],
  ['improved', 'none', /improved|complete/i, /improved/i],
  ['no_change', 'none', /unchanged|complete/i, /unchanged/i],
])('distinguishes a %s verdict', (verdict, owner, heading, result) => {
  const lead = task([], [{ ...action, verdict }])
  expect(lead.owner).toBe(owner)
  expect(lead.heading).toMatch(heading)
  expect(lead.result).toMatch(result)
  expect(lead.reference).toBe('1')
})

it.each([
  ['policy_exception', 'admin'], ['runbook_signature', 'admin'], ['agent_request', 'operator'],
  ['autonomy_promotion', 'admin'], ['plan_approval', 'operator'], ['change_approval', 'operator'],
])('attributes %s to its minimum role', (kind, owner) => {
  const lead = task([{ ...request, kind }])
  expect(lead.owner).toBe(owner)
  expect(lead.reference).toBe(kind + ':7')
  expect(lead.state).toMatch(/pending|waiting/i)
})

it('distinguishes paused plans and notices from a request for new approval', () => {
  for (const patch of [{ source: 'sage.plan_step' },
    { source: 'sage.plan', why: 'the plan halted mid-change' }]) {
    expect(task([{ ...request, ...patch, kind: 'plan_approval' }]).state)
      .not.toMatch(/pending approval/i)
  }
  const held = { ...request, kind: 'advice', attention: { category: 'observe_only',
    registration_id: '915', owner: 'admin', task: 'review_ttl' } }
  const lead = task([held])
  expect(lead.owner).toBe('admin')
  expect(lead.state).toMatch(/read.only/i)
  expect(lead.detail).toContain('915')
  expect(queue([held], 'admin').items[0].actionable).toBe(false)
})

it('never offers a stale, unauthorized or recovery decision even on a contradictory wire flag',
  () => {
    expect(queue([request]).items[0].actionable).toBe(true)
    const policy = { ...request, kind: 'policy_exception' }
    expect(queue([policy]).items[0].actionable).toBe(false)
    expect(queue([policy], 'admin').items[0].actionable).toBe(true)
    expect(queue([request], 'viewer').items[0].actionable).toBe(false)
    expect(queue([request], 'admin', { stale: true }).items[0].actionable).toBe(false)
    const item = { ...request, kind: 'change_approval', recovery: { state: 'failed' } }
    expect(queue([item], 'admin').items[0].actionable).toBe(false)
  })

it('rejects a foreign link or malformed scope and distinguishes an empty list', () => {
  expect(trustedLink(request)).toBe(request.href)
  for (const href of [null, '/', 'javascript:alert(1)', '#//unsafe',
    '#/review?db=other', '#/agents?database=orders&database=west',
    '#/agents?database=west', '#/agents?database=orders&db=elsewhere']) {
    expect(trustedLink({ ...request, href })).toBeNull()
  }
  expect(queue([]).partial).toBe(false)
  expect(queue([null, {}, { ...request, title: ['foreign'] }]).partial).toBe(true)
  expect(queue([{ ...request, database: 'other' }]).items).toEqual([])
})

it('preserves a complete all-clear and names a coverage failure', () => {
  const empty = task([])
  expect(empty.owner).toBe('none')
  expect(empty.database).toBe('orders')
  expect(empty.reference).toBe('')
  const gap = task([], [action], { source: 'agent_request', database: 'west' })
  expect(gap.reference).toBe('agent_request')
  expect(gap.owner).toBe('operator')
  expect(gap.database).toBe('west')
  expect(gap.result).toMatch(/unproven/i)
})
