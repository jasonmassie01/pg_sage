import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { Inventory } from './Inventory'
import { findRoute } from '../../routes'

const data = { databases: [{ name: 'shop', status: { connected: false } },
  { name: 'sales', status: { connected: true } }], home: { databases: [
    { name: 'shop', state: 'unreachable', sentence: 'Cannot reach shop.' }] } }

describe('shared inventory', () => {
  it('opens public inventory without exposing admin registration endpoints', () => {
    expect(findRoute('#/databases')?.id).toBe('inventory')
    render(<Inventory fleet={{ data }} />)
    expect(screen.getByText('Cannot reach shop.')).toBeInTheDocument()
    expect(screen.queryByText('Manage registrations')).toBeNull()
    fireEvent.change(screen.getByLabelText('Find a database'), { target: { value: 'Shop' } })
    expect(screen.getByRole('link', { name: 'shop' })).toHaveAttribute('href',
      '#/database?database=shop')
    expect(screen.queryByRole('link', { name: 'sales' })).toBeNull()
  })

  it('withholds malformed or stale scopes and provides a real refresh', () => {
    const refetch = vi.fn()
    const view = render(<Inventory fleet={{ data, stale: true, refetch }} />)
    expect(screen.getByRole('alert')).toHaveTextContent('cannot confirm')
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    expect(refetch).toHaveBeenCalledTimes(1)
    view.rerender(<Inventory fleet={{ data: { databases: [{ name: 'all' }] } }} />)
    expect(screen.queryByRole('link', { name: 'all' })).toBeNull()
    expect(screen.getByRole('alert')).toHaveTextContent('cannot confirm')
  })
})
