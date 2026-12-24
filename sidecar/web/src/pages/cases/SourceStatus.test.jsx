import { describe, expect, it } from 'vitest'
import { render, screen } from '@testing-library/react'
import { SourceStatus } from './SourceStatus'

describe('empty issue lists', () => {
  it('requires positive evidence from every relevant source', () => {
    const { rerender } = render(<SourceStatus states={[]} />)
    expect(screen.queryByText('No open issues.')).toBeNull()
    const ok = { source: 'migration', state: 'on' }
    const off = { source: 'incident', state: 'off', text: 'Incident checks are off.' }
    rerender(<SourceStatus states={[ok, off]} />)
    expect(screen.getByText(off.text)).toBeVisible()
    expect(screen.queryByText('No open issues.')).toBeNull()
    rerender(<SourceStatus states={[ok]} />)
    expect(screen.getByText('No open issues.')).toBeVisible()
  })
})
