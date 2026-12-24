import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { CasesPage } from './CasesPage'

const incident = {
  id: 'c-inc', source_type: 'incident', source_ids: ['inc-1'], database_name: 'shop west',
  title: 'Lock storm', severity: 'critical', state: 'open', why_now: 'queue',
}
const path = '/api/v1/incidents/inc-1?database=shop%20west'
let requested = []
let narration
vi.mock('../hooks/useAPI', () => ({
  useAPI: url => {
    requested.push(url)
    const data = url === path ? { narration } : { cases: [incident] }
    return { data, loading: false, error: null, refetch: vi.fn() }
  },
}))
vi.mock('../components/Toast', () => ({
  useToast: () => ({ success: vi.fn(), error: vi.fn() }),
}))

afterEach(() => {
  narration = undefined
  requested = []
})

function openDetails() {
  render(<CasesPage database="all" user={{ role: 'operator' }} />)
  expect(requested).not.toContain(path)
  const details = screen.getByTestId('case-technical-details')
  details.open = true
  fireEvent(details, new Event('toggle'))
  expect(requested).toContain(path)
}

it('shows the model summary with its original evidence references only in incident details', () => {
  narration = { source: 'llm', text: 'A writer is waiting.', citations: ['E1', 'P2'] }
  openDetails()
  expect(screen.getByRole('heading', { name: 'AI incident summary' })).toBeVisible()
  expect(screen.getByText('A writer is waiting.')).toBeVisible()
  expect(screen.getByText(/E1, P2/)).toBeVisible()
  expect(screen.getByText(/may have changed/i)).toBeVisible()
})

it.each([null, {}, { text: 'No citations' }, { source: 'llm', text: {}, citations: [] }])(
  'keeps the original case usable if there is no valid summary (%o)', value => {
    narration = value
    openDetails()
    expect(screen.queryByText('AI incident summary')).toBeNull()
    expect(screen.getByText('Lock storm')).toBeVisible()
  })
