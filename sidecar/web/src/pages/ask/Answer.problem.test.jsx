import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { Answer } from './Answer'

it('offers another question after a retryable interruption, never after queuing a change', () => {
  const retry = vi.fn()
  const answer = {
    id: 9, question: 'How full is the database?', status: 'incomplete', stop: 'provider_error',
    problem: { text: 'The AI service did not answer.', retry: true },
  }
  const { rerender } = render(<Answer answer={answer} onRetry={retry} />)
  expect(screen.queryByText(/provider_error/)).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
  expect(retry).toHaveBeenCalledWith(answer.question)
  const limited = { ...answer, problem: { text: 'Limit reached', retry: false } }
  rerender(<Answer answer={limited} onRetry={retry} />)
  expect(screen.queryByRole('button', { name: 'Try again' })).toBeNull()
  rerender(<Answer answer={{ ...answer, actions: [{ kind: 'proposal', id: '1' }] }}
    onRetry={retry} />)
  expect(screen.queryByRole('button', { name: 'Try again' })).toBeNull()
})
