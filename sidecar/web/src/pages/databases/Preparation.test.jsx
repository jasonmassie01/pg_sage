import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { SingleDatabase } from './Preparation'
import { connectionLabel } from './runtimeStatus'

it('gives a single database owner a complete path to adding another', () => {
  render(<SingleDatabase />)
  expect(screen.getByRole('link')).toHaveAttribute('href', expect.stringContaining('docs/fleet.md'))
  expect(screen.getByText('SAGE_META_DB')).toBeInTheDocument()
  expect(screen.getByText(/data volume/)).toBeInTheDocument()
})

it('reports progress instead of treating a pending database as disconnected', () => {
  const status = { connected: false, phase: 'preparing', step: 94, steps: 226 }
  expect(connectionLabel({ status })).toBe('preparing · 94 of 226')
  expect(connectionLabel({ status: { phase: 'preparing' } })).toBe('preparing')
  expect(connectionLabel({ status: { phase: 'waiting' } })).toBe('waiting to retry')
})
