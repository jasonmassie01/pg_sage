import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { DecisionChoices, SavedAnswers } from './RememberDecision'
import { sendPendingDecision } from './pendingDecision'

const card = { database: 'pay', queue_id: 45, status: 'pending', sql: 'ANALYZE orders',
  card_hash: 'current', risk: { tier: 'safe' } }
const answers = { never_available: true, object: 'public.orders', kind: 'analyze',
  not_now_hours: 168 }
const reply = data => new Response(JSON.stringify(data))
const find = name => screen.findByRole('button', { name })
afterEach(() => vi.unstubAllGlobals())

it('limits never to the exact reviewed request and object', async () => {
  const onSave = vi.fn()
  const fetch = vi.fn(async () => reply({ card, eligible: true, answers }))
  vi.stubGlobal('fetch', fetch)
  render(<DecisionChoices card={card} onSave={onSave} />)
  fireEvent.click(await find(/Never for public.orders/))
  expect(onSave).not.toHaveBeenCalled()
  fireEvent.click(await find('Save this answer'))
  expect(onSave).toHaveBeenCalledWith({ answer: 'never', object: 'public.orders' })
  expect(fetch.mock.calls[0][0]).toBe('/api/v1/approvals/45?database=pay')
})

it('supports a short hold without offering Never on an unstable target', async () => {
  const onSave = vi.fn()
  vi.stubGlobal('fetch', async () => reply({ card, eligible: true, answers: {
    ...answers, object: '', never_available: false, not_now_hours: 1 } }))
  render(<DecisionChoices card={card} onSave={onSave} />)
  fireEvent.click(await find('Ask in 1 hour'))
  expect(screen.queryByText(/Never for/)).toBeNull()
  expect(onSave).toHaveBeenCalledWith({ answer: 'not_now' })
})

it('refuses changed evidence or a mismatched decision receipt', async () => {
  const fetch = vi.fn().mockResolvedValueOnce(reply({ card: { ...card, card_hash: 'new' },
    answers, eligible: true })).mockResolvedValueOnce(reply({ ok: true, answer: 'never' }))
  vi.stubGlobal('fetch', fetch)
  render(<DecisionChoices card={card} />)
  expect(await screen.findByRole('alert')).toHaveTextContent('Refresh')
  const msg = await sendPendingDecision(card, 'reject', { answer: 'not_now' })
  expect(msg.ok).toBe(false)
  expect(msg.text).toMatch(/unconfirmed/i)
  expect(JSON.parse(fetch.mock.calls[1][1].body)).toEqual({
    card_hash: 'current', answer: 'not_now' })
})

it('restores questions only for the displayed registration and requires confirmation', async () => {
  const list = { database: 'pay', registration_key: 'v/3', answers: [
    { id: 42, object: 'public.orders', answer: 'never', kind: 'analyze' }] }
  const fetch = vi.fn().mockResolvedValueOnce(reply(list)).mockResolvedValueOnce(reply({ ok: true }))
    .mockResolvedValueOnce(reply({ ...list, answers: [] }))
  vi.stubGlobal('fetch', fetch)
  render(<SavedAnswers database="pay" />)
  fireEvent.click(await find('Saved answers'))
  fireEvent.click(await find('Ask again'))
  expect(fetch).toHaveBeenCalledTimes(1)
  fireEvent.click(await find('Confirm for public.orders'))
  expect(await screen.findByText('No saved answers for pay.')).toBeInTheDocument()
  expect(fetch.mock.calls[1][0]).toBe('/api/v1/databases/pay/answers/42?registration_key=v%2F3')
  expect(fetch.mock.calls[1][1]).toMatchObject({ method: 'DELETE',
    headers: { 'Content-Type': 'application/json' } })
})
