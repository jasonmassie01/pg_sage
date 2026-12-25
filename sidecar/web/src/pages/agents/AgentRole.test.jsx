import { describe, it, expect, vi, afterEach } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { AgentRole } from './AgentRole'

describe('agent login review', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('never applies a review for a previous database', async () => {
    const fetch = vi.fn().mockResolvedValue({
      ok: true, json: async () => ({ principal_id: 'a', database: 'shop', target: 'app',
        ready: true, revision: 'a'.repeat(64) }),
    })
    vi.stubGlobal('fetch', fetch)
    render(<AgentRole agent={{ id: 'a', name: 'Reader' }} databases={['shop', 'ops']} />)
    fireEvent.click(screen.getByRole('button', { name: 'Check login' }))
    expect(await screen.findByRole('button', { name: 'Prepare login' })).toBeTruthy()
    fireEvent.change(screen.getByLabelText('Login database'), { target: { value: 'ops' } })
    expect(screen.queryByRole('button', { name: 'Prepare login' })).toBeNull()
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(JSON.parse(fetch.mock.calls[0][1].body)).toMatchObject({
      database: 'shop', decision: 'review',
    })
  })
})
