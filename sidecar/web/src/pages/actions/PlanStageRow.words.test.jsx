import { render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { PlanStageRow } from './PlanStageRow'
import { evidenceLabel } from './plans'
import { planStep } from './planTestData'

// W-18: the plan page showed internal keys ("Stage 1 · create_index_concurrently",
// "Guardrail for blocks_per_call", "Evidence: schema/table/public.pilot_ops").
// It now uses words, and keeps each raw key in a title for operators.
// No concurrent access tests: pure renders and a pure function.

describe('evidenceLabel', () => {
  it.each([
    ['schema/table/public.pilot_ops', 'table public.pilot_ops'],
    ['index/idx/public.orders_idx', 'index public.orders_idx'],
    ['table/av/public.orders', 'vacuum state of public.orders'],
    ['stats/column/public.orders.region', 'column statistics of public.orders.region'],
    ['stats/table/public.orders', 'table statistics of public.orders'],
    ['plan/query/42', 'plan of query 42'],
    ['setting/work_mem', 'setting work_mem'],
    ['ev-1', 'ev-1'],
    ['schema/table/', 'schema/table/'],
  ])('words %s as %s', (id, text) => {
    expect(evidenceLabel(id)).toBe(text)
  })
})

describe('PlanStageRow words', () => {
  const step = planStep(70, 1, 'idx_a', { evidence_ids: ['schema/table/public.pilot_ops'],
    guardrails: [{ metric: 'blocks_per_call', max_regress_pct: 10 }] })

  it('names the stage action, guardrail metric and evidence in words', () => {
    render(<ul><PlanStageRow step={step} edges={[]} next={null} /></ul>)
    const row = screen.getByTestId('plan-stage-1')
    expect(within(row).getByText('Stage 1 · Add an index'))
      .toHaveAttribute('title', 'create_index_concurrently')
    expect(within(row).getByText(/Guardrail for blocks per call permits up to 10%/))
      .toHaveAttribute('title', 'blocks_per_call')
    expect(within(row).getByText('table public.pilot_ops'))
      .toHaveAttribute('title', 'schema/table/public.pilot_ops')
    expect(row.textContent).not.toMatch(/create_index_concurrently|blocks_per_call|schema\/table/)
  })
})
