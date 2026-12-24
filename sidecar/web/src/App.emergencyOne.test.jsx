import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import App from './App'

// WEB-02 through App, with the server's own shapes: the stored scope is
// resolved to the only database, and the stop of all must still be lifted.

vi.mock('./pages/InboxPage', () => ({ InboxPage: () => <div data-testid="page" /> }))
vi.mock('./components/onboarding/OnboardingPanel', () => ({ OnboardingPanel: () => null }))
vi.mock('./components/onboarding/FirstLookPanel', () => ({ FirstLookPanel: () => null }))

const at = '2026-12-22T14:01:02.000003Z'
let state
const row = (name, id) => ({ name, id, database_id: id, registration_key: 'live-' + name,
  tags: [], status: { trust_level: 'advisory' }, emergency_stopped: state.stopped,
  ...(state.stopped ? { emergency_stopped_at: at, emergency_stopped_by: 'maria',
    stop_key: 'k' + id } : {}) })
const answer = (path, init) => {
  if (path === '/api/v1/auth/mode') return { mode: 'session' }
  if (path === '/api/v1/auth/me') return { id: 7, email: 'op@example.com', role: 'operator' }
  if (path.startsWith('/api/v1/databases')) {
    return { mode: 'standalone', databases: state.names.map((n, i) => row(n, i)),
      summary: { emergency_stopped: state.stopped, fleet_stopped: state.stopped,
        ...(state.stopped ? { fleet_stopped_at: at, fleet_stopped_by: 'maria' } : {}),
        ...(state.partial ? { partial: true } : {}) } }
  }
  if (path.startsWith('/api/v1/resume')) {
    state.writes.push([path, JSON.parse(init.body)])
    state.stopped = false
    return { status: 'resumed', resumed: 1 }
  }
  return {}
}

beforeEach(() => {
  state = { stopped: true, partial: false, names: ['shop'], writes: [] }
  localStorage.clear()
  window.location.hash = '#/'
  vi.stubGlobal('fetch', vi.fn(async (url, init) => Response.json(answer(String(url), init))))
})
afterEach(() => { window.location.hash = ''; vi.unstubAllGlobals() })

async function open(stored) {
  if (stored) localStorage.setItem('pg_sage_db', stored)
  render(<App />)
  await screen.findByTestId('emergency-stop-badge')
}

describe('a stop of all with one database', () => {
  it.each([null, 'all', 'shop'])('is lifted from stored scope %s', async stored => {
    await open(stored)
    const picker = screen.getByTestId('database-picker')
    expect([...picker.options].map(o => o.value)).toEqual(['shop'])
    fireEvent.click(screen.getByTestId('header-emergency-resume'))
    await act(async () => {
      fireEvent.click(screen.getByTestId('header-emergency-resume-confirm'))
    })
    await waitFor(() => expect(screen.queryByTestId('emergency-stop-badge')).toBeNull())
    expect(state.writes).toHaveLength(1)
    const [path, body] = state.writes[0]
    expect(path).toBe('/api/v1/resume')
    expect(body).toMatchObject({ scope: 'all', fleet_stopped_at: at,
      targets: [{ name: 'shop', stop_key: 'k0' }] })
  })

  it('with two databases and one selected still asks for all', async () => {
    state.names = ['shop', 'billing']
    await open('shop')
    expect(screen.queryByTestId('header-emergency-resume')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Choose All Databases' }))
    expect(await screen.findByTestId('header-emergency-resume')).toBeEnabled()
    expect(state.writes).toEqual([])
  })

  it('a person who sees one of several is sent to an admin', async () => {
    state.partial = true
    await open()
    expect(screen.queryByTestId('header-emergency-resume')).toBeNull()
    expect(screen.getByText('All changes are stopped. Ask an admin to resume them.'))
      .toBeVisible()
  })
})
