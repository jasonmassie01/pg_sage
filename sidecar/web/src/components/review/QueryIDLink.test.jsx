import { render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { DeepReview } from './DeepReview'
import { QueryIDLink } from './QueryIDLink'
import { PlanStageRow } from '../../pages/actions/PlanStageRow'
import { PlanView } from '../../pages/actions/PlanView'
import { jsonResponse, planStep, proposedPlan } from '../../pages/actions/planTestData'

// Walkthrough step 3 asks the evaluator to find the measured query. Every
// query id on Deep Review and the plan opens its Workload query page in the
// same database, keeping the exact (possibly negative, 19-digit) id.
// No concurrent access tests: pure renders and one plan read.

const ID = '-9223372036854775807'
const href = (id, db) => `#/query?queryid=${encodeURIComponent(id)}&database=${db}`

afterEach(() => vi.unstubAllGlobals())

describe('query id links', () => {
  it('links the Deep Review query to its query page', () => {
    render(<DeepReview database="orders" run={{ run_id: 2, state: 'concluded',
      discovery: { query_id: ID, calls: 20 } }} />)
    expect(screen.getByRole('link', { name: ID })).toHaveAttribute('href', href(ID, 'orders'))
  })

  it('keeps an id it cannot vouch for as text', () => {
    render(<DeepReview database="orders" run={{ run_id: 2, state: 'concluded',
      discovery: { query_id: '42abc' } }} />)
    expect(screen.getByText('42abc')).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: '42abc' })).toBeNull()
  })

  it('links the stage target queries to their query pages', () => {
    const step = planStep(70, 1, 'idx_a', { target_queryids: [Number(ID)],
      target_queryids_text: [ID] })
    render(<ul><PlanStageRow step={step} edges={[]} next={null} database="orders" /></ul>)
    const row = screen.getByTestId('plan-stage-1')
    expect(within(row).getByRole('link', { name: ID })).toHaveAttribute('href', href(ID, 'orders'))
  })

  it('links the plan scope queries in the plan database', async () => {
    const detail = proposedPlan()
    detail.plan.scope = { objects: ['public.orders'], queryids: [Number(ID)],
      queryids_text: [ID] }
    detail.plan.steps = detail.plan.steps.map(s => ({ ...s, target_queryids: [Number(ID)],
      target_queryids_text: [ID] }))
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(detail)))
    render(<PlanView id="7" database="all" pollMs={0} />)
    const head = await screen.findByTestId('plan-header')
    expect(head).toHaveTextContent(`Scope: public.orders · query ${ID}`)
    expect(within(head).getByRole('link', { name: ID })).toHaveAttribute('href',
      href(ID, 'orders'))
  })
})

describe('exact links to query history', () => {
  it.each([
    ['-9223372036854775808', '-9223372036854775808'],
    ['9223372036854775807', '9223372036854775807'],
    [Number.MAX_SAFE_INTEGER, '9007199254740991'],
    [0, '0'],
  ])('preserves %s and encodes the database once', (id, expected) => {
    render(<QueryIDLink id={id} database="orders + & pay?%" />)
    expect(screen.getByRole('link', { name: expected })).toHaveAttribute(
      'href', href(expected, 'orders+%2B+%26+pay%3F%25'))
  })

  it.each([
    null, undefined, '', false, 3.5, 9007199254740992, '9223372036854775808',
    '-9223372036854775809', '-0', '0042', '1.5', '1e6', [['42']], { id: '42' },
  ])('never links an inexact id %j', id => {
    render(<QueryIDLink database="orders" id={id} />)
    expect(screen.queryByRole('link')).toBeNull()
  })

  it.each([null, undefined, '', ' ', '.', '..', 'all', 42, [['orders']], 'a'.repeat(64)])(
    'leaves the text in place for unbound database %j', database => {
      render(<QueryIDLink database={database} id={ID} />)
      expect(screen.getByText(ID)).toBeInTheDocument()
      expect(screen.queryByRole('link')).toBeNull()
    })
})
