import { fireEvent, render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { GradeCard } from './GradeCard'
import { LetterBadge } from './LetterBadge'
import { gradedRun } from '../../test/reviewFixtures'

// review-01b: the overall letter, its coverage and the rubric version.
// No concurrent access tests: a pure render of its props.

describe('GradeCard', () => {
  it('shows the overall letter, coverage and rubric version', () => {
    render(<GradeCard run={gradedRun()} />)
    const card = screen.getByTestId('grade-card')
    expect(within(card).getByTestId('letter-badge')).toHaveTextContent('B')
    expect(card).toHaveTextContent('Coverage 95.2%')
    expect(card).toHaveTextContent('Rubric pg_sage-rubric/1')
    expect(card).not.toHaveTextContent('Partial')
  })

  it('says unknown with the reason when the overall has no letter', () => {
    const run = gradedRun()
    run.grade = { ...run.grade, overall: null, known_dimensions: 3 }
    render(<GradeCard run={run} />)
    const badge = screen.getByTestId('letter-badge')
    expect(badge).toHaveTextContent('Unknown: 3 of 8 dimensions known, 4 needed')
    expect(badge).not.toHaveTextContent(/^[A-F]$/)
  })

  it('refuses an invalid overall letter or score', () => {
    const run = gradedRun()
    run.grade = { ...run.grade, overall: 'Z' }
    const { unmount } = render(<GradeCard run={run} />)
    expect(screen.getByTestId('letter-badge')).toHaveTextContent('Unknown: invalid grade')
    unmount()
    run.grade = { ...run.grade, overall: 'A', overall_score: 140 }
    render(<GradeCard run={run} />)
    expect(screen.getByTestId('letter-badge')).toHaveTextContent('Unknown: invalid grade')
  })

  // W-13: an F at 58% coverage beside dimensions that read Unknown needs the rule.
  it('explains that unrun checks lower a lettered grade at low coverage', () => {
    const run = gradedRun()
    run.grade = { ...run.grade, overall: 'F', overall_score: 41.5, coverage_pct: 58.46 }
    const { unmount } = render(<GradeCard run={run} />)
    const note = screen.getByTestId('coverage-note')
    expect(note).toHaveTextContent('Checks that could not run count as zero')
    expect(note).toHaveTextContent('under 60% coverage shows Unknown')
    unmount()
    render(<GradeCard run={gradedRun()} />)
    expect(screen.queryByTestId('coverage-note')).toBeNull()
  })

  it('leaves the coverage note to the badge when the overall is unknown', () => {
    const run = gradedRun()
    run.grade = { ...run.grade, overall: null, coverage_pct: 40, known_dimensions: 2 }
    render(<GradeCard run={run} />)
    expect(screen.queryByTestId('coverage-note')).toBeNull()
  })

  it('names a partial run, where a producer could not be read', () => {
    render(<GradeCard run={gradedRun(12, { status: 'partial' })} />)
    expect(screen.getByTestId('grade-card')).toHaveTextContent('Partial')
  })
})

// Trigger display is a pure render. ReviewPage covers polling and request failures.
it.each([
  ['enrollment', { hours_covered: 301 }, 'Database enrollment', '301 hours'],
  ['pre_upgrade', { target_major: 18 }, 'Upgrade readiness', 'PostgreSQL 18'],
  ['unresolved_regression', { reason: 'no verified action' }, 'Unresolved regression',
    'no verified action'],
  ['cost_growth_anomaly', { growth_bytes: 536870912 }, 'Unusual database growth', '512 MiB'],
  ['large_migration', { tables: [{ table: 'public.ledger' }] }, 'Large migration', '1 table'],
  ['instance_change', { from_vcpus: 4, to_vcpus: 8 }, 'Instance change', '4 to 8 vCPUs'],
  ['calendar', { calendar_days: 30 }, 'Scheduled review', '30 days'],
  ['fleet_outlier', { reason: 'Score declined' }, 'Fleet outlier', 'Score declined'],
])('summarizes %s without dumping private payload fields', (kind, detail, label, value) => {
  const trigger = { kind, key: 'hidden-key', detail: { ...detail, password: 'hidden-field' } }
  render(<GradeCard run={gradedRun()} whyNow={[trigger]} />)
  const row = screen.getByRole('listitem')
  expect(row).toHaveTextContent(label)
  expect(row).toHaveTextContent(value)
  expect(row).not.toHaveTextContent(/hidden-|public.ledger/)
})

it('ignores invalid, pending and out-of-scope entries without losing a valid trigger', () => {
  const whyNow = [null, {}, 'bad', { kind: ['calendar'] }, { kind: 'constructor' },
    { kind: 'calendar', database: 'other' }, { kind: 'calendar', run_id: 11 },
    { kind: 'calendar', state: 'claimed' }, { kind: 'instance_change', detail: null }]
  render(<GradeCard run={gradedRun()} whyNow={whyNow} />)
  expect(screen.getByRole('listitem')).toHaveTextContent('Instance change')
  expect(screen.getByTestId('grade-card')).not.toHaveTextContent(/Scheduled|undefined|null/)
})

it.each([null, 'calendar', {}, [], [null]].map(value => [value]))(
  'omits the entire trigger section for unusable input %j', whyNow => {
    render(<GradeCard run={gradedRun()} whyNow={whyNow} />)
    expect(screen.getByTestId('grade-card')).toHaveTextContent('Coverage 95.2%')
    expect(screen.queryByRole('heading', { name: /why/i })).toBeNull()
    expect(screen.queryByRole('list')).toBeNull()
  })

it('bounds untrusted text, avoids markup and rejects malformed detail values', () => {
  const reason = '<button>Approve</button>' + 'x'.repeat(300) + 'tail'
  const whyNow = [
    { kind: 'fleet_outlier', detail: { reason } },
    { kind: 'calendar', detail: { calendar_days: 0 } },
    { kind: 'unresolved_regression', detail: { reason: { value: 'untrusted' } } },
  ]
  render(<GradeCard run={gradedRun()} whyNow={whyNow} />)
  const rows = screen.getAllByRole('listitem')
  expect(rows[0]).toHaveTextContent(/<button>Approve<\/button>.*…/)
  expect(rows[0].outerHTML).not.toContain('tail')
  expect(screen.queryByRole('button')).toBeNull()
  expect(rows[1]).toHaveTextContent(/^Scheduled review$/)
  expect(rows[2]).toHaveTextContent(/^Unresolved regression$/)
  expect(screen.queryByText(/more trigger/)).toBeNull()
})

it('keeps the first three reasons visible and lets the operator expand the rest', () => {
  const whyNow = [1, 2, 3, 4, 5].map(id =>
    ({ id, kind: 'fleet_outlier', detail: { reason: 'Event ' + id } }))
  render(<GradeCard run={gradedRun()} whyNow={whyNow} />)
  expect(screen.getByText(/Event 3/)).toBeVisible()
  expect(screen.getByText(/Event 4/)).not.toBeVisible()
  fireEvent.click(screen.getByText('2 more triggers'))
  expect(screen.getByText(/Event 4/)).toBeVisible()
  expect(screen.getByText(/Event 5/)).toBeVisible()
})

it('preserves the grade and labels without fabricating measurements or trigger times', () => {
  const run = gradedRun()
  delete run.grade.rubric_version
  const whyNow = [
    { kind: 'pre_upgrade', fired_at: 0, detail: { target_major: -1 } },
    { kind: 'large_migration', detail: { tables: 'unknown' } },
    { kind: 'instance_change', detail: { from_vcpus: 4, to_vcpus: 4 } },
    { kind: 'cost_growth_anomaly', detail: { growth_bytes: '0' } },
  ]
  render(<GradeCard run={run} whyNow={whyNow} />)
  expect(screen.getByTestId('grade-card')).toHaveTextContent('Rubric pg_sage-rubric/1')
  fireEvent.click(screen.getByText('1 more trigger'))
  expect(screen.getAllByRole('listitem').map(row => row.textContent)).toEqual([
    'Upgrade readiness', 'Large migration', 'Instance change', 'Unusual database growth',
  ])
})

describe('LetterBadge', () => {
  it('pairs each letter with text, never colour alone', () => {
    for (const letter of ['A', 'B', 'C', 'D', 'F']) {
      const { unmount } = render(<LetterBadge letter={letter} score={50} />)
      const badge = screen.getByTestId('letter-badge')
      expect(badge).toHaveTextContent(letter)
      expect(badge).toHaveAttribute('aria-label', `Grade ${letter}`)
      unmount()
    }
  })

  it('renders unknown as words, not a grey letter or an empty cell', () => {
    render(<LetterBadge letter={null} reason="coverage 10%, below 60%" />)
    const badge = screen.getByTestId('letter-badge')
    expect(badge).toHaveTextContent('Unknown: coverage 10%, below 60%')
    expect(badge.textContent.trim()).not.toBe('')
  })

  it('names unknown even with no reason given', () => {
    render(<LetterBadge letter={null} />)
    expect(screen.getByTestId('letter-badge')).toHaveTextContent('Unknown: no reason given')
  })
})
