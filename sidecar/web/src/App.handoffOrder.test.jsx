import { render, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import App from './App'
import { stubFetch } from './test/fetchStub'

// A single read-only render. Exercise loading order with real polling hooks.
// PostgreSQL effects and viewport position are checked in the disposable orders demo.
const href = '#/actions?tab=plans&plan=1&database=orders'
const plan = { kind: 'plan_approval', database: 'orders', title: 'Check the region index',
  actionable: true, why: 'the plan waits for approval', source: 'sage.plan', risk: 'moderate',
  id: '1', href, created_at: '2026-12-23T06:17:00Z' }

function openInbox(urgency, code = 'no_route') {
  window.history.replaceState(null, '', '#/')
  localStorage.clear()
  const cards = ['first', 'second', 'third', 'fourth'].map(id =>
    ({ id, title: `Issue ${id}`, urgency, database: 'orders' }))
  const databases = [{ name: 'orders', id: 1, state: 'watching',
    status: { trust_level: 'observation' } }]
  stubFetch({
    '/api/v1/auth/mode': { json: { mode: 'session' } },
    '/api/v1/auth/me': { json: { role: 'admin', id: 3 } },
    '/api/v1/users': { json: { users: [] } },
    '/api/v1/databases': { json: { summary: { total_databases: 1 },
      databases, home: { databases } } },
    '/api/v1/trust': { json: {} },
    '/api/v1/onboarding': { json: { databases: [], message_health: { code } } },
    '/api/v1/home': { json: { cards, state: 'watching', total_issues: 4, session_reviews: [] } },
    '/api/v1/inbox': { json: { items: [plan], total: 1, errors: [], truncated: false } },
    '/api/v1/inbox/count': { json: { total: 1 } },
    '/api/v1/inbox/seen': { json: { seen_at: null } },
    '/api/v1/outcomes': { json: { rows: [], errors: [], truncated: false } },
    '/api/v1/value': { json: {} },
    '/api/v1/first-look': { json: { databases: [] } },
    '/api/v1/briefings/latest': { status: 404, json: { error: 'No briefing' } },
    '/api/v1/llm/status': { json: {} },
  })
  render(<App />)
}

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
})

function precedes(first, second) {
  expect(first.compareDocumentPosition(second) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
}

it.each(['plan', 'tidy', ''])('puts a pending decision ahead of %s work and setup', async urgency => {
  openInbox(urgency)
  const lead = await screen.findByTestId('inbox-lead')
  const link = await within(lead).findByRole('link', { name: 'Open request' })
  expect(link).toHaveAttribute('href', href)
  expect(lead).toHaveTextContent('This proposal has made no change.')
  precedes(link, await screen.findByText('Issue first'))
  precedes(link, await screen.findByText(/no way to reach you/))
  expect(screen.getAllByText(/^Issue (first|second|third|fourth)$/)).toHaveLength(4)
})

it('keeps time-critical issues and failed delivery ahead of an approval', async () => {
  openInbox('now', 'delivery_failed')
  const link = await screen.findByRole('link', { name: 'Open request' })
  precedes(await screen.findByText('Issue first'), link)
  precedes(await screen.findByText(/last delivery failed/), link)
})

it('keeps a failed priority read visible ahead of the pending plan', async () => {
  openInbox('invalid')
  const link = await screen.findByRole('link', { name: 'Open request' })
  precedes(await screen.findByText(/Could not confirm which issues/), link)
  expect(screen.queryByText('Issue first')).toBeNull()
})
