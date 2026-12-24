import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { EmergencyStopControl } from './EmergencyStopControl'

// UI-08: after a stop the page says what is true, never "may already be
// stopped": it reads the flags again when the answer was lost.

const at = '2026-12-18T22:03:00.000001Z'
const db = (name, id, stopped = false) => ({ name, id, database_id: id,
  registration_key: 'live-' + name, emergency_stopped: stopped,
  ...(stopped ? { emergency_stopped_at: at, emergency_stopped_by: 'maria', stop_key: 'k' + id }
    : {}) })
const ack = { status: 'stopped', stopped: 1, cancelled_actions: {}, cancel_failures: {} }
const inventory = (rows, fleet = false) => ({ databases: rows,
  summary: { fleet_stopped: fleet, emergency_stopped: rows.some(r => r.emergency_stopped) } })
const hang = signal => new Promise((_, reject) =>
  signal.addEventListener('abort', () => reject(signal.reason)))

let answers
beforeEach(() => {
  vi.useFakeTimers()
  answers = { stop: () => Response.json(ack), resume: () => Response.json({}),
    view: () => Response.json(inventory([db('shop', 1)])) }
  vi.stubGlobal('fetch', vi.fn(async (url, init = {}) => {
    const path = String(url)
    if (path.startsWith('/api/v1/emergency-stop')) return answers.stop(init.signal)
    if (path.startsWith('/api/v1/resume')) return answers.resume(init.signal)
    return answers.view(init.signal)
  }))
})
afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals() })

const calls = () => fetch.mock.calls.map(([url, o]) => (o?.method || 'GET') + ' ' + url)
const wait = ms => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
function show(props) {
  const onChanged = vi.fn(async () => {})
  const all = { user: { id: 7, role: 'operator' }, databases: [db('shop', 1)],
    selectedDB: 'shop', fleetStop: {}, onChanged, ...props }
  const ui = render(<EmergencyStopControl {...all} />)
  return { onChanged, update: p => ui.rerender(<EmergencyStopControl {...all} {...p} />) }
}
async function press(action) {
  fireEvent.click(screen.getByTestId('header-emergency-' + action))
  fireEvent.click(screen.getByTestId(`header-emergency-${action}-confirm`))
}
const page = () => screen.getByTestId('header-emergency-controls')

describe('the answer of a stop', () => {
  it('sends the request 50 ms after it asked for room', async () => {
    show()
    await press('stop')
    expect(within(screen.getByRole('alertdialog')).getByText('Stopping…')).toBeVisible()
    await wait(49)
    expect(calls()).toEqual([])
    await wait(1)
    expect(calls()).toEqual(['POST /api/v1/emergency-stop?database=shop'])
  })

  it.each([
    [{}, 'All changes are stopped.'],
    [{ shop: [4] }, 'All changes are stopped. 1 running change was stopped.'],
    [{ shop: [4, 5] }, 'All changes are stopped. 2 running changes were stopped.'],
  ])('confirms and counts %o', async (cancelled, text) => {
    answers.stop = () => Response.json({ ...ack, cancelled_actions: cancelled })
    show()
    await press('stop')
    await wait(100)
    expect(screen.getByText(text)).toBeVisible()
    expect(page()).not.toHaveTextContent(/undo/i)
  })

  it('names the database when others keep running', async () => {
    show({ databases: [db('shop', 1), db('billing', 2)] })
    await press('stop')
    await wait(100)
    expect(calls()).toEqual(['POST /api/v1/emergency-stop?database=shop'])
    expect(screen.getByText('All changes on shop are stopped.')).toBeVisible()
  })

  it('says which running change could not be confirmed, with a link', async () => {
    answers.stop = () => Response.json({ ...ack, cancel_failures: { shop: 'secret' } })
    show()
    await press('stop')
    await wait(100)
    expect(screen.getByRole('alert')).toHaveTextContent('The stop is saved. pg_sage could not '
      + 'confirm that the running change on shop ended.')
    expect(screen.getByRole('link', { name: 'Look at it' }))
      .toHaveAttribute('href', '#/changes?database=shop')
    expect(page()).not.toHaveTextContent('secret')
  })
})

describe('no answer within 10 seconds', () => {
  beforeEach(() => { answers.stop = hang })

  it('says stopped when the flag is set', async () => {
    answers.view = () => Response.json(inventory([db('shop', 1, true)], true))
    const { onChanged } = show()
    await press('stop')
    await wait(10_049)
    expect(onChanged).not.toHaveBeenCalled()
    await wait(100)
    expect(calls()).toEqual(['POST /api/v1/emergency-stop?database=shop', 'GET /api/v1/databases'])
    expect(screen.getByText('All changes are stopped.')).toBeVisible()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('says not stopped when it is not, and tries again on one press', async () => {
    show()
    await press('stop')
    await wait(10_200)
    expect(screen.getByRole('alert')).toHaveTextContent(/^Not stopped\.$/)
    expect(page()).toHaveTextContent('Changes can still run.')
    expect(page()).not.toHaveTextContent(/may already/i)
    answers.stop = () => Response.json(ack)
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    await wait(100)
    expect(screen.getByText('All changes are stopped.')).toBeVisible()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('a stop of all that reached one database is not a stop', async () => {
    const rows = [db('shop', 1, true), db('billing', 2)]
    answers.view = () => Response.json(inventory(rows))
    show({ databases: [db('shop', 1), db('billing', 2)], selectedDB: 'all' })
    await press('stop')
    await wait(10_200)
    expect(screen.getByRole('alert')).toHaveTextContent('Not stopped.')
    expect(page()).toHaveTextContent('Changes can still run on billing.')
  })

  it.each([
    ['silent', hang],
    ['down', () => Promise.reject(new TypeError('Failed to fetch'))],
    ['a proxy page', () => new Response('<html>', { status: 502 })],
    ['no list', () => Response.json({ databases: null })],
  ])('gives the way through the database when pg_sage is %s', async (_, view) => {
    answers.view = view
    const { onChanged } = show()
    await press('stop')
    await wait(14_100)
    expect(screen.getByRole('alert')).toHaveTextContent('Not confirmed.')
    expect(page()).toHaveTextContent('pg_sage does not answer. You can stop it in the database:')
    expect(page()).toHaveTextContent("SELECT sage.emergency_stop(true, 'your name');")
    expect(page()).toHaveTextContent('Run it in each database. pg_sage then starts nothing '
      + 'new, and ends a running change after about 10 seconds.')
    expect(screen.getByRole('button', { name: 'Copy' })).toBeEnabled()
    expect(onChanged).toHaveBeenCalledOnce()
  })
})

describe('an answer that is no confirmation', () => {
  it('keeps the reason of the server and adds what is true', async () => {
    answers.stop = () => Response.json({ error: 'Your role changed' }, { status: 403 })
    show()
    await press('stop')
    await wait(200)
    expect(screen.getByRole('alert')).toHaveTextContent('Not stopped. Your role changed')
  })

  it('a stop that holds only in memory is not reported as saved', async () => {
    answers.stop = () => Response.json({ error: 'failed to persist emergency stop' },
      { status: 500 })
    answers.view = () => Response.json(inventory([db('shop', 1, true)], true))
    show()
    await press('stop')
    await wait(200)
    expect(screen.getByRole('alert')).toHaveTextContent('failed to persist emergency stop')
    expect(page()).toHaveTextContent('Changes are stopped now, but the stop is not saved: '
      + 'after a restart they can run again.')
    expect(screen.getByRole('button', { name: 'Try again' })).toBeEnabled()
  })
})

describe('resume without an answer', () => {
  beforeEach(() => { answers.resume = hang })
  const stopped = { databases: [db('shop', 1, true)],
    fleetStop: { fleet_stopped: true, fleet_stopped_at: at, fleet_stopped_by: 'maria' } }

  it.each([
    ['released', () => Response.json(inventory([db('shop', 1)])), 'status',
      'Resume recorded. Each database follows its execution policy.'],
    ['still stopped', () => Response.json(inventory([db('shop', 1, true)], true)), 'alert',
      'Not resumed.'],
    ['silent', hang, 'alert', 'Not confirmed.'],
    ['missing row', () => Response.json(inventory([])), 'alert', 'Not confirmed.'],
    ['missing flag', () => Response.json(inventory([{ name: 'shop' }])),
      'alert', 'Not confirmed.'],
    ['other instance', () => Response.json(inventory([db('shop', 2)])),
      'alert', 'Not confirmed.'],
    ['new registration', () => Response.json(inventory([{ ...db('shop', 1),
      registration_key: 'new' }])), 'alert', 'Not confirmed.'],
    ['duplicated row', () => Response.json(inventory([db('shop', 1), db('shop', 1)])),
      'alert', 'Not confirmed.'],
  ])('reads the flag: %s', async (_, view, role, text) => {
    answers.view = view
    show(stopped)
    await press('resume')
    await wait(14_200)
    expect(within(page()).getAllByRole(role).at(-1)).toHaveTextContent(text)
  })
})

describe('one database is the whole fleet (WEB-02)', () => {
  const stopped = { databases: [db('shop', 1, true)],
    fleetStop: { fleet_stopped: true, fleet_stopped_at: at, fleet_stopped_by: 'maria' } }

  it('lifts a stop of all without a detour', async () => {
    answers.resume = () => Response.json({ status: 'resumed', resumed: 1 })
    show(stopped)
    expect(page()).not.toHaveTextContent(/All Databases/)
    expect(screen.getByTestId('header-emergency-resume')).toHaveTextContent('Resume changes')
    await press('resume')
    await wait(100)
    expect(calls()).toEqual(['POST /api/v1/resume'])
    expect(JSON.parse(fetch.mock.calls[0][1].body)).toMatchObject({ scope: 'all',
      fleet_stopped_at: at, targets: [{ name: 'shop', stopped_at: at, stop_key: 'k1' }] })
    expect(screen.getByText(/^Resume recorded/)).toBeVisible()
  })

  it('keeps asking for all databases when there are two', () => {
    show({ ...stopped, databases: [db('shop', 1, true), db('billing', 2, true)] })
    expect(screen.queryByTestId('header-emergency-resume')).toBeNull()
    expect(page()).toHaveTextContent('Select All Databases to review a fleet resume.')
  })

  it('a person who sees one of three gets no button that must fail', () => {
    show({ ...stopped, fleetStop: { ...stopped.fleetStop, partial: true } })
    expect(screen.queryByTestId('header-emergency-resume')).toBeNull()
    expect(screen.queryByRole('button', { name: /All Databases/ })).toBeNull()
    expect(page()).toHaveTextContent(
      'All changes are stopped. Ask an admin to resume them.')
  })

  it('that person stops and resumes only the database on screen', async () => {
    const { update } = show({ fleetStop: { partial: true } })
    await press('stop')
    await wait(100)
    expect(calls()).toEqual(['POST /api/v1/emergency-stop?database=shop'])
    update({ databases: [db('shop', 1, true)], fleetStop: { partial: true } })
    expect(screen.getByTestId('header-emergency-resume')).toBeEnabled()
  })

  it('a partial list never offers a decision for all', () => {
    show({ databases: [db('shop', 1), db('billing', 2, true)], selectedDB: 'all',
      fleetStop: { partial: true } })
    expect(screen.queryByTestId('header-emergency-stop')).toBeNull()
    expect(screen.queryByTestId('header-emergency-resume')).toBeNull()
    expect(page()).toHaveTextContent('Choose one database to stop or resume its changes.')
  })
})
