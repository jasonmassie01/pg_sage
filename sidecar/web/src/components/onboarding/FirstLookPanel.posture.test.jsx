import { fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { FLEET_SUMMARY_FROM } from '../../lib/fleetScope'
import { FirstLookPanel } from './FirstLookPanel'

// Each report is rendered independently. The multi-database test exercises simultaneous
// reports. The browser check covers re-checking and the next read through the real hooks.
const api = vi.hoisted(() => vi.fn())
vi.mock('../../hooks/useAPI', () => ({ useAPI: (...args) => api(...args) }))

const section = 'agent_posture'
const ok = { section, rule: 'AP-01', status: 'ok' }
const failure = { section, rule: 'AP-03', status: 'degraded', note: 'statement timeout' }
const rowLimit = { section, rule: 'AP-06', status: 'ok',
  note: 'relations: first 50,000 rows read, later rows not checked' }
const capped = { section, rule: 'AP-17', status: 'finding', truncated: true,
  note: '2 more not shown' }
const exposed = { section, rule: 'AP-17', object: 'app', severity: 'critical',
  title: 'An agent can act as the table owner', suggested_sql: 'CREATE ROLE reviewer;' }

function entry(database, checks, items = []) {
  return { database, report: { database, relations: 4, duration_ms: 6, checks, items } }
}

function respond(...databases) {
  api.mockImplementation(url => url?.startsWith('/api/v1/first-look')
    ? { data: { databases } } : { data: null })
}

function posture() {
  return screen.getByRole('region', { name: 'Agent posture' })
}

describe('First look agent access checks', () => {
  beforeEach(() => api.mockReset())

  it('does not infer safety from zero completed checks and names each cause', () => {
    respond(entry('orders', [failure, { ...failure, rule: 'AP-02', note: 'access denied' }]))
    render(<FirstLookPanel database="orders" user={{ role: 'operator' }} />)
    expect(posture()).not.toHaveTextContent('No agent posture problems found')
    expect(posture()).toHaveTextContent(/no checks completed/i)
    expect(posture()).toHaveTextContent('orders')
    expect(posture()).toHaveTextContent('Re-check')
    expect(posture()).toHaveTextContent('2 could not run')
    const rows = within(posture()).getAllByRole('listitem')
    expect(rows).toHaveLength(2)
    expect(rows[0]).toHaveTextContent(/AP-03.*statement timeout/)
    expect(rows[1]).toHaveTextContent(/AP-02.*access denied/)
    expect(screen.queryByRole('region', { name: 'Catalog checks' })).toBeNull()
  })

  it('bounds a partial result and tells a viewer who can re-check', () => {
    respond(entry('orders', [ok, failure]))
    render(<FirstLookPanel database="orders" user={{ role: 'viewer' }} />)
    expect(posture()).toHaveTextContent(/incomplete/i)
    expect(posture()).toHaveTextContent(/1 completed check\b/)
    expect(posture()).not.toHaveTextContent('No agent posture problems found.')
    expect(posture()).toHaveTextContent(/operator or admin/i)
    expect(screen.queryByRole('button', { name: 'Re-check' })).toBeNull()
  })

  it('names completed checks separately from missing ones with an explicit database label', () => {
    const second = { ...ok, rule: 'AP-08' }
    respond(entry('primary', [ok, rowLimit, second, failure]))
    render(<FirstLookPanel database="primary" user={{ role: 'viewer' }} />)
    expect(posture()).toHaveTextContent('database primary')
    const completed = within(posture()).getByText(/2 completed checks/)
    expect(completed).toHaveTextContent('AP-01, AP-08')
    expect(completed).not.toHaveTextContent(/AP-06|AP-03/)
    expect(within(posture()).getAllByRole('listitem')).toHaveLength(2)
  })

  it('identifies completed checks without claiming a known exposure is clean', () => {
    const check = { ...ok, rule: exposed.rule, status: 'finding' }
    respond(entry('api', [check, ok, failure], [exposed]))
    render(<FirstLookPanel database="api" />)
    expect(within(posture()).getByText(/2 completed checks/)).toHaveTextContent('AP-17, AP-01')
    expect(posture()).not.toHaveTextContent('No agent posture problems found')
    expect(posture()).toHaveTextContent(exposed.title)
  })

  it('does not invent a completed ID from a missing rule', () => {
    respond(entry('primary', [{ ...ok, rule: null }, failure]))
    render(<FirstLookPanel database="primary" user={{ role: 'operator' }} />)
    expect(posture()).toHaveTextContent(/identifier unavailable/i)
    expect(posture()).not.toHaveTextContent(/No agent posture problems found|AP-01/)
    expect(posture()).toHaveTextContent(failure.note)
  })

  it.each([
    [rowLimit, 'later rows not checked'],
    [{ ...ok, truncated: true, note: 'Table list cut short' }, 'Table list cut short'],
    [{ ...ok, status: 'unrecognized' }, 'unknown'],
    [{ ...ok, status: null }, 'unknown'],
    [{ ...ok, note: { details: 'unexpected type' } }, 'unknown'],
    [{ ...ok, status: 'finding' }, 'details missing'],
  ])('withholds a clean result when the check has a gap %j', (check, reason) => {
    respond(entry('orders', [check]))
    render(<FirstLookPanel database="orders" user={{ role: 'admin' }} />)
    expect(posture()).toHaveTextContent(/incomplete/i)
    expect(posture()).not.toHaveTextContent('No agent posture problems found')
    expect(posture()).toHaveTextContent(check.rule)
    expect(posture()).toHaveTextContent(reason)
  })

  it('keeps a known exposure alongside failed and capped checks', () => {
    const other = { rule: 'sequence_runway', status: 'degraded', note: 'sequences unreadable' }
    respond(entry('orders', [other, failure, capped, ok], [exposed]))
    render(<FirstLookPanel database="orders" user={{ role: 'admin' }} />)
    expect(posture()).toHaveTextContent('3 checks, 1 with findings')
    expect(posture()).toHaveTextContent('2 more not shown')
    expect(posture()).toHaveTextContent(failure.note)
    expect(posture()).toHaveTextContent(exposed.title)
    expect(posture()).toHaveTextContent(exposed.suggested_sql)
    expect(posture()).toHaveTextContent('pg_sage never runs it')
    expect(posture()).not.toHaveTextContent(other.note)
    const catalog = screen.getByRole('region', { name: 'Catalog checks' })
    expect(catalog).toHaveTextContent(other.note)
    expect(catalog).not.toHaveTextContent('AP-03')
  })

  it('does not describe missing finding details as a failed check or a clean subset', () => {
    respond(entry('sales', [ok, { ...failure, status: 'finding', note: '' }]))
    render(<FirstLookPanel database="sales" user={{ role: 'operator' }} />)
    expect(posture()).toHaveTextContent('1 with findings')
    expect(posture()).toHaveTextContent('details missing')
    expect(posture()).not.toHaveTextContent(/No agent posture problems found|could not run/)
  })

  it('keeps the issue and a recovery path when the failure note is malformed', () => {
    respond(entry('sales', [{ ...failure, note: { message: 'unexpected object' } }]))
    render(<FirstLookPanel database="sales" user={{ role: 'operator' }} />)
    expect(posture()).toHaveTextContent('AP-03')
    expect(posture()).toHaveTextContent('Re-check')
    expect(posture()).not.toHaveTextContent(/No agent posture|unexpected object/)
  })

  it('clears a resolved gap without classifying optional version notes as failures', () => {
    const props = { database: 'app', user: { role: 'admin' } }
    respond(entry('app', [{ ...failure, note: null }]))
    const view = render(<FirstLookPanel {...props} />)
    expect(posture()).toHaveTextContent('AP-03')
    expect(posture()).toHaveTextContent(/no checks completed/i)
    respond(entry('app', [{ ...ok, retried: true, note: 'first attempt timed out' },
      { ...rowLimit, note: 'arm security_invoker skipped: needs PostgreSQL 15+' }]))
    view.rerender(<FirstLookPanel {...props} />)
    expect(posture()).toHaveTextContent('No agent posture problems found.')
    expect(posture()).not.toHaveTextContent(/incomplete|AP-03|could not run/)
    respond(entry('app', []))
    view.rerender(<FirstLookPanel {...props} />)
    expect(screen.queryByRole('region', { name: 'Agent posture' })).toBeNull()
  })

  it('keeps the scope of two concurrent reports separate', () => {
    respond(entry('one', [failure]), entry('two', [ok]))
    render(<FirstLookPanel database="all" user={{ role: 'viewer' }} />)
    const [first, second] = screen.getAllByRole('region', { name: 'Agent posture' })
    expect(first).toHaveTextContent('one')
    expect(first).not.toHaveTextContent(/No agent posture|two/)
    expect(second).not.toHaveTextContent(failure.note)
    expect(second).toHaveTextContent('No agent posture problems found.')
  })

  it.each([
    { ...ok, truncated: true, note: 'The detector reached its limit.' },
    rowLimit,
    failure,
  ])('withholds a cached all-clear on an incomplete report %j', check => {
    const db = entry('orders', [check])
    db.report.summary = 'All agent access looks healthy.'
    respond(db)
    render(<FirstLookPanel database="orders" />)
    expect(screen.queryByText(db.report.summary)).toBeNull()
    expect(posture()).toHaveTextContent(check.rule)
    expect(posture()).toHaveTextContent(check.note)
  })

  it('keeps a completed retry even when its first error quoted a limit', () => {
    const db = entry('orders', [{ ...ok, retried: true, note: 'first attempt: ' + rowLimit.note }])
    db.report.summary = 'The scan completed.'
    respond(db)
    render(<FirstLookPanel database="orders" />)
    expect(screen.getByText(db.report.summary)).toBeInTheDocument()
    expect(posture()).toHaveTextContent('No agent posture problems found.')
  })

  it('does not label a truncated catalog check with no findings as clean', () => {
    const limited = { rule: 'invalid_index', status: 'ok', truncated: true,
      note: 'Only the first 100 indexes were read.' }
    const db = entry('app', [limited])
    respond(db)
    const view = render(<FirstLookPanel database="app" />)
    expect(screen.queryByText('No problems found in the catalog.')).toBeNull()
    expect(screen.getByRole('region', { name: 'Catalog checks' })).toHaveTextContent(limited.note)
    respond(db, ...Array.from({ length: FLEET_SUMMARY_FROM }, (_, i) => entry('db' + i, [ok])))
    view.rerender(<FirstLookPanel database="all" />)
    expect(screen.getByTestId('first-look-summary')).toHaveTextContent('Partial checks: 1')
    expect(screen.getByTestId('first-look-worst-row')).toHaveTextContent('app')
  })

  it('handles a null item list, zero relations and a catalog failure with no note', () => {
    const db = entry('empty', [failure, { rule: 'invalid_index', status: 'degraded' }], null)
    db.report.relations = 0
    respond(db)
    render(<FirstLookPanel database="empty" />)
    expect(screen.getByText(/empty: 0 relations/)).toBeInTheDocument()
    expect(posture()).toHaveTextContent('No checks completed')
    expect(screen.getByRole('region', { name: 'Catalog checks' }))
      .toHaveTextContent('invalid_index')
    expect(posture()).not.toHaveTextContent('invalid_index')
  })

  it('keeps a finding with an unfamiliar severity and separates it from a failed read', () => {
    const check = { ...ok, rule: exposed.rule, status: 'finding' }
    respond(entry('archive', [check, failure], [{ ...exposed, severity: 'notice' }]))
    render(<FirstLookPanel database="archive" />)
    const card = within(posture()).getByRole('article')
    expect(card).toHaveTextContent(exposed.title)
    expect(card).toHaveTextContent('notice')
    expect(card).not.toHaveTextContent(failure.note)
    expect(posture()).toHaveTextContent(failure.note)
  })

  it('keeps partial entries visible in a fleet containing null report lists', () => {
    const reports = Array.from({ length: FLEET_SUMMARY_FROM }, (_, i) =>
      entry('db' + i, null, null))
    respond(...reports, entry('partial', [rowLimit], null))
    render(<FirstLookPanel database="all" />)
    const summary = screen.getByTestId('first-look-summary')
    expect(summary).toHaveTextContent('Partial checks: 1')
    expect(within(summary).getByRole('button', { name: 'partial' })).toBeInTheDocument()
    expect(summary).not.toHaveTextContent('No database needs attention')
  })

  it('exposes partial fleet reports below existing severity priorities and opens the right one',
    () => {
      const select = vi.fn()
      const clean = Array.from({ length: FLEET_SUMMARY_FROM }, (_, i) => entry('db' + i, [ok]))
      respond(...clean, entry('partial', [rowLimit]), entry('failed', [failure]),
        entry('unknown', [{ ...ok, status: 'new-status' }]), entry('critical', [capped], [exposed]))
      render(<FirstLookPanel database="all" onSelectDatabase={select} />)
      const summary = screen.getByTestId('first-look-summary')
      expect(summary).toHaveTextContent('Clean: ' + clean.length)
      expect(summary).toHaveTextContent('Partial checks: 2')
      expect(summary).toHaveTextContent('Checks could not run: 1')
      const rows = within(summary).getAllByTestId('first-look-worst-row')
      expect(rows.map(row => row.dataset.database))
        .toEqual(['critical', 'failed', 'partial', 'unknown'])
      fireEvent.click(within(summary).getByRole('button', { name: 'partial' }))
      expect(select).toHaveBeenCalledWith('partial')
    })
})
