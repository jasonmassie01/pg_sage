import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { StandingPolicy } from './StandingPolicy'

// policy-07: Settings shows the standing policy the gate decides under,
// read-only: the current document and its ratified history, with a link
// to the gate's reference (docs/policy-gate.md).

const current = { id: 5, version: 4, profile: 'staffed', updated_by: 'admin@example.com',
  updated_at: '2026-11-09T12:00:00Z',
  document: { profile: 'staffed', execution_mode: 'approval' } }
const responses = {}
const failures = {}
const requested = []
vi.mock('../../hooks/useAPI', () => ({
  useAPI: url => {
    requested.push(url)
    const key = url.split('?')[0]
    const failed = failures[key]
    return { data: failed ? null : responses[key], loading: false,
      error: failed?.error ?? null, errorStatus: failed?.status ?? null, refetch: vi.fn() }
  },
}))

beforeEach(() => {
  responses['/api/v1/policy'] = current
  responses['/api/v1/policy/history'] = { policies: [current,
    { ...current, id: 4, version: 3, updated_by: 'system-bootstrap' }] }
  for (const key of Object.keys(failures)) delete failures[key]
  requested.length = 0
})

describe('StandingPolicy', () => {
  it('shows the current document and the history, read-only', () => {
    render(<StandingPolicy />)
    expect(screen.getByTestId('standing-policy-current')).toHaveTextContent('Version 4')
    expect(screen.getByTestId('standing-policy-current')).toHaveTextContent('staffed')
    expect(screen.getByTestId('standing-policy-document')).toHaveTextContent(
      '"execution_mode": "approval"')
    const history = screen.getAllByTestId('standing-policy-version')
    expect(history).toHaveLength(2)
    expect(history[1]).toHaveTextContent('system-bootstrap')
    expect(screen.queryByRole('button')).toBeNull()
    expect(screen.getByRole('link', { name: /policy check reference/i }).getAttribute('href'))
      .toContain('docs/policy-gate.md')
  })

  it('scopes both reads to the database when one is given', () => {
    render(<StandingPolicy databaseId={12} />)
    expect(requested).toContain('/api/v1/policy?database_id=12')
    expect(requested).toContain('/api/v1/policy/history?database_id=12&limit=20')
  })

  it('says when no policy has been ratified', () => {
    responses['/api/v1/policy'] = null
    responses['/api/v1/policy/history'] = { policies: [] }
    render(<StandingPolicy />)
    expect(screen.getByTestId('standing-policy-current')).toHaveTextContent(/no standing policy/i)
  })

  // A metadata fleet has no global-scope policy: the API answers 404, which
  // is the empty state, not an error banner.
  it('reads a 404 for the global scope as no global policy', () => {
    failures['/api/v1/policy'] = { error: 'policy not found (404)', status: 404 }
    responses['/api/v1/policy/history'] = { policies: [] }
    render(<StandingPolicy />)
    const box = screen.getByTestId('standing-policy-current')
    expect(screen.getByTestId('standing-policy-none')).toHaveTextContent(
      'No standing policy at the global scope')
    expect(box).not.toHaveTextContent('404')
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('reads a 404 for a database as none ratified', () => {
    failures['/api/v1/policy'] = { error: 'policy not found (404)', status: 404 }
    render(<StandingPolicy databaseId={12} />)
    expect(screen.getByTestId('standing-policy-current')).toHaveTextContent(
      'No standing policy has been ratified yet.')
    expect(screen.queryByTestId('standing-policy-none')).toBeNull()
  })

  it('still shows any other failure as an error', () => {
    failures['/api/v1/policy'] = { error: 'request failed (500)', status: 500 }
    render(<StandingPolicy />)
    expect(screen.getByTestId('standing-policy-current')).toHaveTextContent('request failed (500)')
    expect(screen.queryByTestId('standing-policy-none')).toBeNull()
  })

  // fleetpol-01c: a database's tab names the policy set it resolves to.
  it('names the set a database resolves to, and nothing for the global scope', () => {
    responses['/api/v1/policy'] = { ...current, set: 'prod' }
    responses['/api/v1/policy-exceptions'] = { exceptions: [] }
    const { unmount } = render(<StandingPolicy databaseId={12} />)
    expect(screen.getByTestId('governed-by')).toHaveTextContent('Governed by: prod')
    expect(requested).toContain('/api/v1/policy-exceptions')
    unmount()
    render(<StandingPolicy />)
    expect(screen.queryByTestId('governed-by')).toBeNull()
  })
})
