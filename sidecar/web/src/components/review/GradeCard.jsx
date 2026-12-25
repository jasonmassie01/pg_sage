import { LetterBadge } from './LetterBadge'
import { gradeBadge, overallUnknownReason, shortReason } from '../../lib/review'
import { formatTime } from '../../lib/time'

const card = { background: 'var(--bg-card)', border: '1px solid var(--border)' }
const muted = { color: 'var(--text-secondary)' }

// lettered: the overall shows a valid letter (the badge explains an unknown one).
const lettered = grade => !gradeBadge(grade.overall, grade.overall_score, '').unknown

// why_now belongs to this grade, even when the page also shows an older investigation.
export function GradeCard({ run, whyNow, id }) {
  const grade = run?.grade || {}
  return (
    <section data-testid="grade-card" className="rounded p-4 space-y-2" style={card}
      aria-labelledby="grade-card-heading">
      <h2 id="grade-card-heading" className="text-sm font-medium" style={muted}>
        Overall grade
      </h2>
      <LetterBadge large letter={grade.overall} score={grade.overall_score}
        reason={overallUnknownReason(grade)} />
      <p className="text-sm">
        Coverage {Number(grade.coverage_pct || 0)}% · Rubric {grade.rubric_version
          || run?.rubric_version}
      </p>
      {lettered(grade) && Number(grade.coverage_pct || 0) < 90 &&
        <p data-testid="coverage-note" className="text-xs" style={muted}>
          Checks that could not run count as zero, so missing coverage lowers this grade.
          A dimension under 60% coverage shows Unknown, but its score still counts here.
        </p>}
      <p className="text-xs" style={muted}>
        {id && <>Run #{id} · </>}Graded {formatTime(run?.finished_at)}
        {run?.status === 'partial'
          ? ' · Partial: a producer could not be read, so some checks are unknown.' : ''}
      </p>
      <GradeTriggers run={run} triggers={whyNow} />
    </section>
  )
}

const triggerLabels = {
  enrollment: 'Database enrollment',
  pre_upgrade: 'Upgrade readiness',
  unresolved_regression: 'Unresolved regression',
  cost_growth_anomaly: 'Unusual database growth',
  large_migration: 'Large migration',
  instance_change: 'Instance change',
  calendar: 'Scheduled review',
  fleet_outlier: 'Fleet outlier',
}

const positive = value => Number.isSafeInteger(value) && value > 0
const count = (n, unit) => positive(n) ? `${n} ${unit}${n === 1 ? '' : 's'}` : ''

// Only display known fields. The trigger key and arbitrary detail payload are internal.
function triggerDetail({ kind, detail: d }) {
  if (!d) return ''
  switch (kind) {
    case 'enrollment':
      return count(d.hours_covered, 'hour')
    case 'pre_upgrade':
      return positive(d.target_major) ? `PostgreSQL ${d.target_major}` : ''
    case 'calendar':
      return count(d.calendar_days, 'day')
    case 'large_migration':
      return Array.isArray(d.tables) ? count(d.tables.length, 'table') : ''
    case 'cost_growth_anomaly':
      return positive(d.growth_bytes) ? `${Math.round(d.growth_bytes / 1048576)} MiB` : ''
    case 'instance_change':
      return positive(d.from_vcpus) && positive(d.to_vcpus) && d.from_vcpus !== d.to_vcpus
        ? `${d.from_vcpus} to ${d.to_vcpus} vCPUs` : ''
    case 'unresolved_regression':
    case 'fleet_outlier':
      return typeof d.reason === 'string' ? shortReason(d.reason.trim()).text : ''
  }
}

function TriggerList({ triggers }) {
  return <ul className="list-disc pl-5" style={{ overflowWrap: 'anywhere' }}>
    {triggers.map((t, index) => {
      const detail = triggerDetail(t)
      return <li key={index}>
        {triggerLabels[t.kind]}{detail && <> · <bdi>{detail}</bdi></>}
        {t.state === 'coalesced' && <span style={muted}> · grouped with this run</span>}
        {typeof t.fired_at === 'string' && t.fired_at.trim() &&
          <span style={muted}> · {formatTime(t.fired_at)}</span>}
      </li>
    })}
  </ul>
}

export function GradeTriggers({ run, triggers, title = 'Why the latest grade ran' }) {
  if (!run || !Array.isArray(triggers)) return null
  const rows = triggers.filter(t =>
    typeof t?.kind === 'string' && Object.hasOwn(triggerLabels, t.kind)
    && (t.database == null || t.database === run.database)
    && (t.run_id == null || t.run_id === run.id)
    && (t.state == null || t.state === 'consumed' || t.state === 'coalesced'))
  if (!rows.length) return null
  const more = rows.slice(3)
  return <div className="space-y-1 text-sm">
    <h3 className="font-medium">{title}</h3>
    <TriggerList triggers={rows.slice(0, 3)} />
    {more.length > 0 && <details key={run.id}>
      <summary className="cursor-pointer" style={{ color: 'var(--accent)' }}>
        {count(more.length, 'more trigger')}
      </summary>
      <TriggerList triggers={more} />
    </details>}
  </div>
}
