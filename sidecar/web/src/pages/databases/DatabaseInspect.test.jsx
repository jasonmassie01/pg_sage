import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { DatabasePage } from '../DatabasePage'
import { DatabaseSummary } from './DatabaseSummary'
import { stubFetch } from '../../test/fetchStub'
import { gradePayload, gradedRun } from '../../test/reviewFixtures'
import { setTimeZoneMode, timeZoneMode } from '../../lib/time'
import { reviewHref } from '../../lib/review'

// Use the real polling hook and browser fetch boundary. Playwright follows Fleet and Issues.
// The server's score is authoritative. Never infer a grade, permissions or missing counts.
const timeZone = timeZoneMode()
beforeEach(() => setTimeZoneMode('utc'))
afterEach(() => {
  setTimeZoneMode(timeZone)
  vi.unstubAllGlobals()
})
const base = '/api/v1/databases/orders'
const gradePath = base + '/review/grade'
const packPath = base + '/workload-packs'
const drillPath = base + '/restore-drills'
const snapshotPath = '/api/v1/snapshots/latest'
const aliasPath = '/api/v1/fleet/lookalikes'
const chartPath = '/api/v1/fleet/health'
const user = { id: 8, role: 'admin' }
const runtime = {
  name: 'orders', database_id: 1, registration_key: 'initial', emergency_stopped: false,
  status: {
    connected: true, collection_freshness: 'fresh', health_score: 85,
    health_reasons: ['3 warnings'], trust_level: 'advisory', findings_open: 4,
    findings_critical: 0, findings_warning: 3,
  },
}
const pack = {
  content_sha256: 'a'.repeat(64), built_by: 'prior owner', built_at: '2026-12-21T04:25:00Z',
}
const asQuery = (...databases) => ({ data: { databases }, loading: false, error: null })
const ready = asQuery(runtime)
const reply = json => ({ json })
const withGrade = extras => reply(gradePayload({
  latest: gradedRun(12, { grade: { ...gradedRun().grade, ...extras } }),
}))

function setup(overrides = {}) {
  return stubFetch({
    [gradePath]: withGrade({ overall: 'F', overall_score: 50, known_dimensions: 5,
      coverage_pct: 62.5 }),
    [drillPath]: reply({ database: 'orders', status: 'unknown', reason: 'clone.provider is none',
      advice: 'Configure clone.provider and grant access.' }),
    [packPath]: reply({ database: 'orders', packs: [pack] }),
    [snapshotPath]: reply({ database: 'orders', snapshot: { source: 'orders-retired' } }),
    [chartPath]: reply({ databases: {} }),
    [aliasPath]: reply({ database: 'orders', lookalikes: [] }),
    '/api/v1/policy': reply({}),
    '/api/v1/policy-exceptions': reply({ exceptions: [] }),
    ...overrides,
  })
}

describe('First screen', () => {
  it('reconciles the signals using a single grade read and no extra runtime poll', async () => {
    const fetch = setup()
    render(<DatabasePage database="orders" user={user} fleetQuery={ready} />)
    const card = within(screen.getByTestId('db-summary'))
    const context = await card.findByTestId('grade-context')
    expect(context).toHaveTextContent(/62.5%/)
    expect(context).toHaveTextContent(/5 of 8/)
    expect(context).toHaveTextContent(/missing.+zero/i)
    expect(context).toHaveTextContent('2026-11-16 09:00 UTC')
    expect(context).toHaveTextContent(/security|recovery/i)
    expect(card.getByTestId('summary-health')).toHaveTextContent('85')
    expect(card.getByTestId('summary-health')).toHaveTextContent('3 warnings')
    expect(card.getByText(/connection.+freshness/i)).toBeVisible()
    expect(card.getByText(/4 open/)).toHaveTextContent(/0 critical/)
    expect(card.getByRole('link', { name: /issues/i }))
      .toHaveAttribute('href', '#/issues?database=orders')
    expect(card.getByRole('link', { name: /review/i }))
      .toHaveAttribute('href', '#/review?db=orders')
    expect(fetch.mock.calls.filter(([url]) => url === gradePath)).toHaveLength(1)
    expect(fetch.mock.calls.some(([url]) => url === '/api/v1/databases')).toBe(false)
    expect(fetch.mock.calls.filter(([, init]) => (init?.method || 'GET') !== 'GET')).toEqual([])
  })

  it('shows a stop and refreshed trust, counts and stale evidence', async () => {
    setup()
    const { rerender } = render(<DatabaseSummary database="orders" fleetQuery={ready} />)
    await screen.findByTestId('grade-chip')
    const paused = { ...runtime, emergency_stopped: true, emergency_stopped_by: 'ops',
      status: { ...runtime.status, trust_level: 'observation', health_score: 25,
        collection_freshness: 'stale', health_reasons: ['collector stale 20m'],
        findings_open: 1, findings_critical: 1 } }
    rerender(<DatabaseSummary database="orders" fleetQuery={asQuery(paused)} />)
    expect(screen.getByTestId('summary-stop')).toHaveTextContent('stopped by ops')
    expect(screen.getByTestId('summary-health')).toHaveTextContent('collector stale 20m')
    expect(screen.getByTestId('summary-trust')).toHaveTextContent('observation')
    expect(screen.getByText(/1 open issue\b/)).toHaveTextContent('1 critical')
    expect(screen.queryByText(/4 open/)).toBeNull()
    expect(screen.getByText(/last known/i)).toBeVisible()
  })

  it.each([[-1, 0], [0, -2], [4, 9], [3.2, '1'], [null, null]])(
    'does not claim clean counts when open=%s, critical=%s', async (open, critical) => {
      setup()
      const status = { findings_open: open, findings_critical: critical, health_score: -1 }
      render(<DatabaseSummary database="orders" fleetQuery={asQuery({ ...runtime, status })} />)
      await screen.findByTestId('grade-chip')
      expect(screen.getByText(/issue counts unavailable/i)).toBeVisible()
      expect(screen.getByTestId('summary-health')).not.toHaveTextContent('-1')
      expect(screen.getByRole('link', { name: /issues/i }))
        .toHaveAttribute('href', '#/issues?database=orders')
    })

  it('keeps missing coverage distinct from perfect coverage and unknown grades', async () => {
    setup({ [gradePath]: [
      withGrade({ overall: null, known_dimensions: 3, coverage_pct: 32 }),
      withGrade({ coverage_pct: null, known_dimensions: undefined }),
      withGrade({ coverage_pct: 100, known_dimensions: 8 }),
    ] })
    const summary = <DatabaseSummary database="orders" fleetQuery={ready} />
    const first = render(summary)
    expect(await screen.findByTestId('grade-context')).toHaveTextContent(/3 of 8.+4 needed/i)
    expect(screen.getByTestId('grade-chip')).toHaveTextContent('Unknown')
    first.unmount()
    const second = render(summary)
    expect(await screen.findByTestId('grade-context')).toHaveTextContent(/coverage unavailable/i)
    expect(screen.getByTestId('grade-context')).not.toHaveTextContent('0%')
    second.unmount()
    render(summary)
    const complete = await screen.findByTestId('grade-context')
    expect(complete).toHaveTextContent('100%')
    expect(complete).not.toHaveTextContent(/missing/i)
  })

  it.each([
    [reply({ latest: null }), /no grade yet/i],
    [reply({ latest: null, running: { id: 2 } }), /grade.+running/i],
    [reply(gradePayload({ latest: gradedRun(2, { database: 'foreign' }) })), /different database/i],
    [{ status: 502, json: { error: 'route offline' } }, /grade unavailable/i],
    [reply({}), /grade unavailable/i],
  ])('keeps an absent or invalid grade actionable %#', async (response, reason) => {
    setup({ [gradePath]: response })
    render(<DatabaseSummary database="orders" fleetQuery={ready} />)
    expect(await screen.findByText(reason)).toBeVisible()
    expect(screen.queryByTestId('grade-chip')).toBeNull()
    expect(screen.getByRole('link', { name: /review/i }))
      .toHaveAttribute('href', '#/review?db=orders')
  })
})

describe('Scope and in-flight responses', () => {
  it('never starts scoped work or shows actions against an unresolved or stale inventory', () => {
    const fetch = setup()
    for (const query of [
      { loading: true }, asQuery(), asQuery(runtime, runtime),
      { ...ready, error: 'inventory outage', stale: true },
      asQuery({ ...runtime, database_id: 9 }),
    ]) {
      const view = render(<DatabasePage database="orders" databaseId={1}
        user={user} fleetQuery={query} />)
      expect(screen.queryByTestId('pack-build')).toBeNull()
      expect(screen.queryByRole('link')).toBeNull()
      expect(screen.queryByText(/4 open/)).toBeNull()
      view.unmount()
    }
    expect(fetch).not.toHaveBeenCalled()
  })

  it('forgets evidence when a registration or account changes', async () => {
    let pass = false
    const blocked = () => (pass ? new Promise(() => {}) : reply({ packs: [pack] }))
    setup({ [packPath]: blocked })
    const { rerender } = render(<DatabasePage database="orders" user={user} fleetQuery={ready} />)
    await screen.findByText(/prior owner/)
    const raw = await screen.findByTestId('raw-snapshot')
    fireEvent.click(within(raw).getByText('Raw snapshot'))
    expect(raw.open).toBe(true)
    pass = true
    const next = asQuery({ ...runtime, registration_key: 'second' })
    rerender(<DatabasePage database="orders" user={user} fleetQuery={next} />)
    expect(screen.queryByText(/prior owner/)).toBeNull()
    expect(screen.queryByText(/orders-retired/)).toBeNull()
    expect((await screen.findByTestId('raw-snapshot')).open).toBe(false)
    const viewer = { id: 9, role: 'viewer' }
    rerender(<DatabasePage database="orders" user={viewer} fleetQuery={next} />)
    expect(screen.queryByTestId('pack-build')).toBeNull()
    expect(screen.queryByTestId('raw-snapshot')).toBeNull()
    await screen.findByTestId('governed-by')
    expect(screen.queryByText(/prior owner/)).toBeNull()
  })

  it('ignores old in-flight responses after a database switch', async () => {
    let finish
    setup({
      [packPath]: () => new Promise(resolve => { finish = resolve }),
      '/api/v1/databases/day/workload-packs': reply({ database: 'day', packs: [] }),
    })
    const { rerender } = render(<DatabasePage database="orders" fleetQuery={ready} />)
    await screen.findByTestId('grade-chip')
    const day = { ...runtime, name: 'day' }
    rerender(<DatabasePage database="day" fleetQuery={asQuery(day)} />)
    expect(screen.queryByTestId('grade-chip')).toBeNull()
    await screen.findByTestId('packs-empty')
    await act(async () => finish(reply({ packs: [pack] })))
    expect(screen.queryByText(/prior owner/)).toBeNull()
    expect(screen.queryByText(/orders-retired/)).toBeNull()
    expect(screen.getByRole('link', { name: /issues/i }))
      .toHaveAttribute('href', '#/issues?database=day')
  })

  it('escapes alias separators and excludes unselected history', async () => {
    const db = 'orders + archive&database=other?test#9'
    const encoded = encodeURIComponent(db)
    const fetch = setup({ [chartPath]: reply({
      databases: { other: [{ t: '2026-12-20T00:00:00Z', health: 45 }] },
    }) })
    render(<DatabasePage database={db} fleetQuery={asQuery({ ...runtime, name: db })} />)
    await waitFor(() => expect(fetch.mock.calls.some(([url]) => url.startsWith(chartPath)))
      .toBe(true))
    for (const [url] of fetch.mock.calls) {
      const params = new URL(url, 'https://example.invalid').searchParams
      if (params.has('database')) expect(params.getAll('database')).toEqual([db])
    }
    expect(await screen.findByTestId('fleet-health-chart-empty')).toBeVisible()
    expect(screen.getByRole('link', { name: /issues/i }))
      .toHaveAttribute('href', '#/issues?database=' + encoded)
    // Encoding must stay exact even though the alias cannot be registered.
    expect(reviewHref(db)).toBe('#/review?db=' + encoded)
    expect(screen.queryByRole('link', { name: /open review|open ledger/i })).toBeNull()
    expect(fetch.mock.calls.some(([url]) => url.includes('/review/grade'))).toBe(false)
  })
})


describe('Recovery and evidence', () => {
  it('explains uncertainty without leading with configuration syntax or starting a drill',
    async () => {
      const fetch = setup()
      render(<DatabasePage database="orders" fleetQuery={ready} user={user} />)
      const panel = within(screen.getByTestId('recoverability'))
      const setupText = await panel.findByTestId('recoverability-unknown')
      expect(setupText).not.toBeVisible()
      expect(panel.getByText(/cannot confirm.+restor/i)).toBeVisible()
      expect(panel.getByText(/test.+separate copy|separate copy.+test/i)).toBeVisible()
      expect(panel.getByTestId('recoverability-isolation')).toHaveTextContent(/backup/i)
      expect(panel.queryByRole('button')).toBeNull()
      fireEvent.click(panel.getByText(/setup details/i))
      expect(setupText).toBeVisible()
      expect(setupText).toHaveTextContent('clone.provider is none')
      expect(setupText).toHaveTextContent('Configure clone.provider and grant access.')
      expect(fetch.mock.calls.filter(([, init]) => (init?.method || 'GET') !== 'GET')).toEqual([])
    })

  it('keeps a later failure prominent even when an earlier pass still counts', async () => {
    const drill = { passed: true, database: 'orders', finished_at: '2026-12-19T03:30:00Z' }
    setup({ [drillPath]: reply({
      database: 'orders', status: 'passed', window_days: 35, last_pass: drill,
      latest: { ...drill, passed: false, finished_at: '2026-12-20T03:30:00Z',
        failure: 'missing rows' },
    }) })
    render(<DatabasePage database="orders" fleetQuery={ready} />)
    const panel = within(screen.getByTestId('recoverability'))
    const failure = await panel.findByTestId('recoverability-failure')
    expect(failure).toHaveTextContent('missing rows')
    expect(failure).toBeVisible()
    expect(panel.getByTestId('recoverability-last')).toHaveTextContent(/last pass/i)
    expect(panel.getByTestId('recoverability-last')).not.toHaveTextContent(/last drill/i)
    expect(panel.getByText(/35.days?/i)).toBeVisible()
  })

  it('uses the dashboard clock for a build and says when the timestamp is invalid', async () => {
    setup({ [packPath]: reply({ packs: [pack,
      { ...pack, built_at: 'n/a', content_sha256: 'b'.repeat(64) },
    ] }) })
    render(<DatabasePage database="orders" fleetQuery={ready} />)
    const first = await screen.findByTestId('pack-aaaaaaaaaaaa')
    expect(first).toHaveTextContent('2026-12-21 04:25 UTC')
    expect(screen.getByTestId('pack-bbbbbbbbbbbb')).toHaveTextContent('unknown time')
  })

  it('discards misdirected snapshots, packs, drill results, and similar databases', async () => {
    const wrong = { database: 'someone-else' }
    setup({
      [packPath]: reply({ ...wrong, packs: [pack] }),
      [drillPath]: reply({ ...wrong, status: 'passed' }),
      [snapshotPath]: reply({ ...wrong, snapshot: { foreign: 'out-of-scope-row' } }),
      [aliasPath]: reply({ ...wrong, lookalikes: [{ database: 'nearby', similarity: 1 }] }),
    })
    render(<DatabasePage database="orders" fleetQuery={ready} user={user} />)
    expect(await screen.findByTestId('packs-error')).toHaveTextContent(/different database/i)
    expect(await screen.findByTestId('lookalikes-error')).toHaveTextContent(/invalid/i)
    expect(screen.getByTestId('recoverability')).toHaveTextContent(/different database/i)
    expect(screen.getByTestId('snapshot-error')).toHaveTextContent(/different database/i)
    expect(screen.queryByText(/prior owner|out-of-scope-row|nearby|passed/i)).toBeNull()
    expect(screen.queryByTestId('pack-export-aaaaaaaaaaaa')).toBeNull()
  })
})

it('rejects a foreign restore test even in a correctly named report', async () => {
  setup({ [drillPath]: reply({
    database: 'orders', status: 'failed',
    latest: { database: 'other', passed: false, failure: 'private row names' },
  }) })
  render(<DatabasePage database="orders" fleetQuery={ready} />)
  const panel = within(screen.getByTestId('recoverability'))
  expect(await panel.findByText(/different database/i)).toBeVisible()
  expect(panel.queryByText(/private row names/i)).toBeNull()
})

describe('Inspection follow-through', () => {
  it('can retry stale inventory without loading options for the old registration', () => {
    const fetch = setup()
    const refetch = vi.fn()
    const query = { ...ready, error: 'reset', refetch }
    render(<DatabasePage database="orders" fleetQuery={query} user={user} />)
    const retry = screen.getByRole('button', { name: 'Retry' })
    expect(screen.getByRole('status')).toHaveTextContent('Cannot verify orders')
    fireEvent.click(retry)
    expect(refetch).toHaveBeenCalledTimes(1)
    expect(fetch).not.toHaveBeenCalled()
  })

  it('does not attribute a foreign preview to a correctly named pack list', async () => {
    setup({ [packPath + '/' + pack.content_sha256]: reply({
      manifest: { database: 'wrong' }, sections: { 'sensitive.json': { size: 3 } },
    }) })
    render(<DatabasePage database="orders" fleetQuery={ready} />)
    fireEvent.click(await screen.findByText('What would leave'))
    expect(await screen.findByTestId('model-tier-error')).toHaveTextContent('different database')
    expect(screen.queryByText('sensitive.json')).toBeNull()
  })

  it('reports why a runtime is unavailable without claiming it is stopped', async () => {
    setup({ '/api/v1/databases': { status: 500, json: { error: 'metadata offline' } } })
    render(<DatabaseSummary database="orders" />)
    expect(await screen.findByTestId('summary-runtime-error')).toHaveTextContent('metadata offline')
    expect(screen.queryByTestId('summary-stop')).toBeNull()
    expect(screen.queryByRole('link', { name: /issues/i })).toBeNull()
  })

  async function openCopy(clipboard) {
    vi.stubGlobal('navigator', Object.create(navigator, { clipboard: { value: clipboard } }))
    const snapshot = { samples: '0'.repeat(500000) }
    setup({ [snapshotPath]: reply({ database: 'orders', snapshot }) })
    render(<DatabasePage database="orders" fleetQuery={ready} />)
    fireEvent.click(await screen.findByText('Raw snapshot'))
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Copy raw response' }))
    })
    return JSON.stringify(snapshot)
  }

  it('waits for the clipboard and blocks a second overlapping request', async () => {
    let finish
    const writeText = vi.fn(() => new Promise(resolve => { finish = resolve }))
    const expected = await openCopy({ writeText })
    expect(writeText).toHaveBeenCalledWith(expected)
    expect(screen.queryByText(/copied/i)).toBeNull()
    const copying = screen.getByRole('button', { name: 'Copy raw response' })
    expect(copying).toBeDisabled()
    fireEvent.click(copying)
    expect(writeText).toHaveBeenCalledTimes(1)
    await act(async () => finish())
    expect(screen.getByRole('status')).toHaveTextContent('Copied')
  })

  it.each(['unavailable', 'denied'])('offers manual copy when clipboard is %s', async reason => {
    const denied = Promise.reject(new DOMException('Not allowed', 'NotAllowedError'))
    await expect(denied).rejects.toHaveProperty('name', 'NotAllowedError')
    const value = await openCopy(reason === 'denied' ? { writeText: () => denied } : undefined)
    const fallback = await screen.findByLabelText(/copy raw response manually/i)
    expect(fallback).toHaveValue(value)
    expect(fallback).toHaveAttribute('readonly')
    expect(screen.queryByText(/copied/i)).toBeNull()
  })
})

describe('What the evidence shows', () => {
  it('names the missing areas and informational count only when supplied', async () => {
    const dimensions = gradedRun().grade.dimensions.map((dim, i) =>
      i > 4 ? { ...dim, letter: null } : dim)
    setup({ [gradePath]: withGrade({ dimensions, coverage_pct: 72, known_dimensions: 5 }) })
    const status = { ...runtime.status, findings_info: 1 }
    render(<DatabasePage database="orders" fleetQuery={asQuery({ ...runtime, status })} />)
    const panel = within(screen.getByTestId('db-summary'))
    const disclosure = await panel.findByText(/ungraded areas/i)
    expect(panel.getByText(/1 informational/i)).toBeVisible()
    fireEvent.click(disclosure)
    const list = within(disclosure.parentElement)
    for (const title of ['Security and access', 'Configuration', 'Lifecycle']) {
      expect(list.getByText(title)).toBeVisible()
    }
    expect(list.queryByText('Recoverability')).toBeNull()
    const recovery = within(screen.getByTestId('recoverability'))
    expect(await recovery.findByText(/no .+ configured/i)).toBeVisible()
  })

  it.each([
    { tier: 'local' },
    { tier: 'model', pack: { content_sha256: 'f'.repeat(64) } },
    { tier: 'model', manifest: { tier: 'export' } },
  ])('withholds the wrong preview or source %#', async response => {
    setup({ [packPath + '/' + pack.content_sha256]: reply({
      ...response, sections: { 'private.json': { title: 'unsafe' } },
    }) })
    render(<DatabasePage database="orders" fleetQuery={ready} user={user} />)
    fireEvent.click(await screen.findByText('What would leave'))
    const error = await screen.findByTestId('model-tier-error')
    expect(error).toHaveTextContent(/model tier is not available/i)
    expect(screen.queryByText('private.json')).toBeNull()
  })
})
