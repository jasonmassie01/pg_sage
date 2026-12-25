import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { ChangeCounts } from './ChangeCounts'

it('reports real changes without estimates and distinguishes a partial read', () => {
  const total = { done: 3, helped: 1, undone: 1, by_person: 2, by_pg_sage: 1 }
  const { rerender, container } = render(<ChangeCounts counts={{ total }} />)
  expect(screen.getByText('Changes made')).toBeTruthy()
  expect(container.textContent).toContain('A person approved')
  expect(container.textContent).not.toMatch(/hours saved/i)
  rerender(<ChangeCounts counts={{ total: { done: 0 } }} />)
  expect(container.textContent).toContain('No changes yet.')
  rerender(<ChangeCounts />)
  expect(container.textContent).not.toContain('No changes yet.')
})
