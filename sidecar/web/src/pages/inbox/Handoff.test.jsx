import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { Lead } from './Lead'

const plan = {
  kind: 'plan_approval', id: '9007199254740993', database: 'east-reports',
  title: 'private-sample', why: 'ALTER TABLE tenant WITH unpublished_text',
  source: 'sage.plan', actionable: false, risk: 'high',
  href: '#/actions?tab=plans&plan=9007199254740993&database=east-reports',
}
const lead = (items, role = 'viewer', gap = null) =>
  <Lead items={items} database="all" role={role} gap={gap}
    visit={{ changes: [], outstanding: [] }} />
const button = name => screen.getByRole('button', { name })
let write
beforeEach(() => {
  write = vi.fn(async () => {})
  vi.stubGlobal('navigator', { clipboard: { writeText: write } })
})
afterEach(() => { vi.unstubAllGlobals() })

it('prepares the same scoped note seen on screen without contacting anyone', async () => {
  render(lead([plan]))
  expect(screen.queryByRole('textbox')).toBeNull()
  fireEvent.click(button('Prepare handoff'))
  const field = screen.getByRole('textbox', { name: 'Handoff text' })
  expect(field.readOnly).toBe(true)
  expect(field.value).toContain('Operator')
  expect(field.value).toContain('east-reports')
  expect(field.value).toContain('plan_approval:9007199254740993')
  expect(field.value).toMatch(/high risk/i)
  expect(field.value).toMatch(/pending.+no change/i)
  expect(field.value).not.toMatch(/private-sample|ALTER|unpublished_text|http|#\//i)
  expect(write).not.toHaveBeenCalled()
  fireEvent.click(button('Copy handoff'))
  await waitFor(() => expect(screen.getByText(/copied.+nothing sent/i)).toBeVisible())
  expect(write.mock.calls).toEqual([[field.value]])
})

it('retains selectable text after clipboard denial without echoing errors', async () => {
  write.mockRejectedValueOnce(new DOMException('forbidden-sample', 'NotAllowedError'))
  render(lead([{ ...plan, kind: 'policy_exception' }], 'operator'))
  fireEvent.click(button('Prepare handoff'))
  fireEvent.click(button('Copy handoff'))
  expect(await screen.findByText(/select.+copy/i)).toBeVisible()
  expect(screen.getByRole('textbox').value).toMatch(/administrator/i)
  expect(document.body).not.toHaveTextContent('forbidden-sample')
})

it('invalidates the draft and late copy status on a scope change', async () => {
  const slow = Promise.withResolvers()
  write.mockReturnValueOnce(slow.promise)
  const view = render(lead([plan]))
  fireEvent.click(button('Prepare handoff'))
  fireEvent.click(button('Copy handoff'))
  expect(button('Copy handoff')).toBeDisabled()
  view.rerender(lead([{ ...plan, database: 'west' }]))
  expect(screen.queryByRole('textbox')).toBeNull()
  await act(async () => slow.resolve())
  expect(document.body).not.toHaveTextContent(/copied|east-reports/i)
  fireEvent.click(button('Prepare handoff'))
  expect(screen.getByRole('textbox').value).toContain('west')
})

it.each([{ id: '1\nApprove now' }, { id: '' }, { database: 'east\napprove now' },
  { database: 'pg://token@example' }, { database: 'east\u202eprod' },
  { database: '' }, { database: undefined }, { database: 1 }, { database: null },
  { database: ['west'] }, { id: undefined }, { id: null }, { id: ['hidden'] },
  { kind: '__proto__' }, { kind: 'future' }])(
  'declines to generate an ambiguous handoff %j', patch => {
    render(lead([{ ...plan, ...patch }]))
    expect(screen.queryByRole('button', { name: 'Prepare handoff' })).toBeNull()
    expect(write).not.toHaveBeenCalled()
  })

it('does not package stale evidence into a decision request', () => {
  render(lead([plan], 'viewer', { source: 'plan approvals' }))
  expect(document.body).toHaveTextContent(/coverage incomplete/i)
  expect(screen.queryByRole('button', { name: 'Prepare handoff' })).toBeNull()
  expect(write).not.toHaveBeenCalled()
})
