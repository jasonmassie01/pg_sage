import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { OldSettings } from './OldSettings'

vi.mock('../../hooks/useAPI', () => ({
  useAPI: () => ({
    data: { old_settings: [{ Key: 'trust.tier3_high_risk', Text: 'Remove this line.' }] },
  }),
}))

describe('old settings', () => {
  it('brings back a reminder after the dismissal expires', () => {
    localStorage.setItem('pg_sage:old-settings', JSON.stringify({
      names: 'trust.tier3_high_risk', until: Date.now() - 1000,
    }))
    render(<OldSettings />)
    expect(screen.getByRole('region', { name: 'Settings to review' })).toBeVisible()
  })

  it('lists only the setting name and advice, and hides this list for now', () => {
    localStorage.clear()
    render(<OldSettings />)
    fireEvent.click(screen.getByText('Show the list'))
    expect(screen.getByText('trust.tier3_high_risk')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Not now' }))
    expect(screen.queryByText('trust.tier3_high_risk')).toBeNull()
  })
})
