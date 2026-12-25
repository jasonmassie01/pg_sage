import { formatTime } from '../../lib/time'

const muted = { color: 'var(--text-secondary)' }
const accent = { color: 'var(--accent)' }
const destination = '#/manage-databases?tab=discovered'

function count({ truncated, review, count }) {
  const total = review || count
  const number = (truncated ? 'At least ' : '') + total
  return review ? number + ' to review' : number + (total === 1 ? ' database' : ' databases')
}

function Evidence({ row }) {
  if (row.next_action === 'review_ttl') {
    if (!row.expires_at) return <p style={muted}>No expiry is set.</p>
    return <p style={muted}>{row.ttl_state === 'expired' ? 'Expired ' : 'Expires '}
      <time dateTime={row.expires_at}>{formatTime(row.expires_at)}</time>
    </p>
  }
  if (row.status !== 'ok') return null
  const n = row.exposure_findings
  return <p style={muted}>
    {n > 0 && (n === 1 ? '1 access issue · ' : n + ' access issues · ')}
    Last visit <time dateTime={row.swept_at}>{formatTime(row.swept_at)}</time>
  </p>
}

const topics = {
  review_ttl: 'Review retention', review_exposure: 'Review exposed access',
  restore_access: 'Restore read access', verify_identity: 'Verify registration',
  check_coverage: 'Incomplete checks', inspect_sweep: 'Check the missed visit',
}

function NextVisit({ row }) {
  return <div className="flex flex-wrap items-center gap-x-2" style={muted}>
    Next
    <a className="py-2 underline underline-offset-4" style={accent}
      href={destination + '&registration_id=' + row.registration_id}>
      <span className="sr-only">Open visit for registration {row.registration_id}, </span>
      <bdi>{row.name}</bdi>
    </a>
    <span>· {topics[row.next_action]}</span>
  </div>
}

function Visit({ state, runtime }) {
  const { first, advice, partial, interval } = state
  const minutes = Number.isSafeInteger(interval) && interval > 0 ? interval / 60 : null
  const href = destination + '&registration_id=' + first.registration_id
  return <>
    <div className="flex flex-wrap items-center gap-x-3">
      <h2 className="font-semibold text-base">Periodic visits · Fleet</h2>
      <span className="font-medium" style={{ color: state.unresolved ? 'var(--yellow)' : '' }}>
        {count(state)}
      </span>
    </div>
    <p className="text-base">
      {first.urgency === 'high' && <strong style={{ color: 'var(--yellow)' }}>
        High priority ·{' '}
      </strong>}
      <strong><bdi>{first.name}</bdi></strong> · {advice}
    </p>
    <Evidence row={first} />
    <p style={muted}>Read-only access checks{minutes && ` about every ${minutes} minutes`}.
      {' '}No automatic changes.
      {runtime && <> These visits are separate from <bdi>{runtime}</bdi> controls.</>}
      {partial && ' Visit evidence is incomplete.'}
    </p>
    <div className="flex gap-x-5 flex-wrap font-medium underline-offset-4" style={accent}>
      <a className="py-2 underline" href={href}>
        Open visit for registration {first.registration_id}
        <span className="sr-only">, <bdi>{first.name}</bdi></span>
      </a>
      {(state.count > 1 || state.truncated) && <a className="py-2 underline" href={destination}>
        View all visits
      </a>}
    </div>
    {state.next && <NextVisit row={state.next} />}
  </>
}

export function PeriodicVisits({ state, retry, runtime }) {
  const color = state.unresolved ? 'var(--yellow)' : 'var(--border)'
  return <section data-testid="periodic-visits" aria-label="Fleet periodic visits"
    className="rounded-xl border border-l-4 px-4 pt-3 pb-2 text-sm space-y-1
      [overflow-wrap:anywhere]"
    style={{ borderColor: 'var(--border)', borderLeftColor: color,
      background: 'var(--bg-card)', color: 'var(--text-primary)' }}>
    {state.loading ? <p role="status">Checking periodic visits…</p>
      : state.unavailable ? <div className="flex flex-wrap items-center gap-x-4">
        <p role="status">Periodic visits unavailable. Fleet coverage is unconfirmed.</p>
        <button type="button" style={accent} className="underline py-2" onClick={retry}>
          Retry visits
        </button>
      </div> : <Visit state={state} runtime={runtime} />}
  </section>
}
