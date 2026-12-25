import { expect, it } from 'vitest'
import { render, screen } from '@testing-library/react'
import { MessageHealth } from './MessageHealth'

it('shows the missing route until delivery resumes', () => {
  const { rerender } = render(<MessageHealth state={{ code: 'no_route', count: 2 }} />)
  expect(screen.getByText(/2 databases/)).toBeVisible()
  expect(screen.getByRole('link')).toHaveAttribute('href', '#/messages')
  rerender(<MessageHealth state={{ code: 'delivery_failed', count: 1 }} />)
  expect(screen.getByRole('alert')).toHaveTextContent(/last delivery failed/i)
  rerender(<MessageHealth state={null} />)
  expect(screen.queryByRole('alert')).toBeNull()
})
