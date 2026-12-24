import { ArrowRight } from 'lucide-react'
import { useAPI } from '../../hooks/useAPI'
import { gradeBadge, gradeURL, LETTER_STYLES, reviewHref } from '../../lib/review'
import { formatTime } from '../../lib/time'
import { ledgerHref } from '../actions/actionFocus'
import { aliasProblem } from './databaseAlias'

const muted = { color: 'var(--text-secondary)' }
const link = 'inline-flex gap-1 items-center underline underline-offset-4 text-sm'

function missingGrade({ data, error, loading }, database) {
  if (loading) return 'Loading grade…'
  if (error || data?.latest === undefined) return 'Grade unavailable. Check the review.'
  if (data.latest === null) return data.running ? 'First grade running.' : 'No grade yet.'
  if (data.latest.database !== database) {
    return 'Grade withheld. It identifies a different database.'
  }
  if (!data.latest.grade) return 'Grade unavailable. Check the review.'
  return null
}

function Coverage({ grade, partial }) {
  const { known_dimensions: known, coverage_pct: coverage } = grade
  const valid = Number.isFinite(coverage) && coverage >= 0 && coverage <= 100
  const areas = Number.isInteger(known) && known >= 0 && known <= 8
    ? `${known} of 8 areas graded${known < 4 ? ', 4 needed' : ''} · ` : ''
  return (
    <p>
      {areas}{valid ? `${coverage}% coverage.` : 'Coverage unavailable.'}
      {partial && ' Partial review.'}
      {(partial || (valid && coverage < 100)) && ' Missing checks score zero.'}
    </p>
  )
}

// One grade request supplies the letter and its context. Opening this page
// never runs a review or acknowledges a review on behalf of the reader.
export function DatabaseGrade({ database }) {
  const target = !aliasProblem(database)
  const query = useAPI(target ? gradeURL(database) : null, 60000)
  if (!target) return <p role="status">Choose a database to open its review and ledger.</p>
  const message = missingGrade(query, database)
  const latest = !message && query.data.latest
  const badge = latest && gradeBadge(latest.grade.overall, latest.grade.overall_score)
  const letter = badge && (badge.unknown ? 'Unknown' : badge.letter)
  return (
    <div className="min-w-0">
      <div className="flex flex-wrap items-center gap-x-3 sm:gap-x-4">
        <a href={reviewHref(database)} data-testid={badge ? 'grade-chip' : undefined}
          aria-label={`${letter ? 'Grade ' + letter + ', ' : ''}open review for ${database}`}
          className="inline-flex flex-wrap items-center min-h-11 gap-x-2 sm:gap-x-3">
          {badge && <strong className="rounded px-2 text-sm sm:text-base"
            style={LETTER_STYLES[badge.letter] || LETTER_STYLES.unknown}>Grade: {letter}</strong>}
          <span className={link} style={{ color: 'var(--accent)' }}>
            <span className="hidden sm:inline">Open</span> Review
            <ArrowRight className="hidden sm:inline" size={15} aria-hidden="true" />
          </span>
        </a>
        <a href={ledgerHref(database)} className={link + ' min-h-11'}
          aria-label={'Open ledger for ' + database} style={{ color: 'var(--accent)' }}>
          <span className="hidden sm:inline">Open</span> Ledger
          <ArrowRight className="hidden sm:inline" size={15} aria-hidden="true" />
        </a>
      </div>
      {message ? <p className="text-sm" style={muted}>{message}</p> : (
        <div className="space-y-1 text-sm" data-testid="grade-context">
          <p>Broader checks include security and recovery.</p>
          <Coverage grade={latest.grade} partial={latest.status === 'partial'} />
          <p className="text-xs" style={muted}>
            Graded {formatTime(latest.finished_at)}
            {query.data.running && ' · New grade running'}
          </p>
          <UngradedAreas rows={latest.grade.dimensions} />
        </div>
      )}
    </div>
  )
}

function UngradedAreas({ rows }) {
  if (!Array.isArray(rows)) return null
  const titles = rows.filter(row => row?.letter === null && typeof row.title === 'string')
    .map(row => row.title).filter(Boolean)
  if (!titles.length) return null
  return (
    <details>
      <summary className="cursor-pointer text-xs py-1" style={muted}>Ungraded areas</summary>
      <ul className="list-disc pl-5 text-sm">
        {titles.map(title => <li key={title}>{title}</li>)}
      </ul>
    </details>
  )
}
