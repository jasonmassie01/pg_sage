import { formatMeasure, isSignalStage } from '../../lib/review'
import { formatTime } from '../../lib/time'

function result(c) {
  const at = Date.parse(c.observed_at)
  const history = Date.parse(c.history_at)
  if (!Number.isFinite(at) || !Number.isFinite(history) || at <= history ||
    at - history > 48 * 3600000 || typeof c.automatic !== 'boolean' ||
    !Number.isSafeInteger(c.dead_rows) || c.dead_rows < 0 ||
    !Number.isFinite(c.threshold) || c.threshold < 0) return ''
  if (c.active === true) {
    if (c.state === 'blocked' && c.waiting_for_lock === true) return 'Vacuum waiting for a lock'
    if (c.state === 'active' && c.waiting_for_lock !== true) return 'Vacuum in progress'
    return ''
  }
  if (c.waiting_for_lock === true) return ''
  // PostgreSQL compares these counters as float4, including near the trigger.
  if (Math.fround(c.dead_rows) > Math.fround(c.threshold)) {
    return c.state === 'current_pressure' ? 'Above the trigger' : ''
  }
  if (c.state === 'below_threshold') return 'At or below the trigger · cleanup unconfirmed'
  const vacuum = Date.parse(c.last_vacuum_at)
  if (c.state === 'resolved_since' && vacuum > history && vacuum <= at) {
    return 'Later vacuum recorded · estimate back within the trigger'
  }
  return ''
}

function Unconfirmed({ check }) {
  const causes = {
    changed_identity: 'The table changed. Start a fresh history for this table.',
    changed_epoch: 'Statistics restarted. Compare only samples after the reset.',
  }
  const fallback = 'Check the table identity and fresh statistics before acting on the old trend.'
  const reason = Object.hasOwn(causes, check.state) && causes[check.state]
  const detail = check.state === 'unknown' && typeof check.detail === 'string' && check.detail
  return <p>Cleanup unconfirmed. {reason || detail || fallback}</p>
}

export function Maintenance({ stages }) {
  const s = stages?.find(item => isSignalStage(item) && item.name === 'vacuum_debt')?.output
  const c = s?.current
  if (!c || s.state !== 'rising' || s.source !== 'autovacuum.json' ||
    typeof s.evidence !== 'string' || !/^table\/av\/[^.]+\.[^.]+$/.test(s.evidence)) return null
  const name = s.evidence.slice('table/av/'.length)
  const label = result(c)
  return <section className="rounded border px-3 py-2" aria-label="Table maintenance"
    style={{ borderColor: 'var(--border)' }}>
    <h3 className="font-semibold">Table maintenance · <code>{name}</code></h3>
    {!label ? <Unconfirmed check={c} /> : <>
      <p><strong>{label}</strong> at {formatTime(c.observed_at)}</p>
      <p>{formatMeasure(c.dead_rows)} estimated dead rows · trigger {formatMeasure(c.threshold)}
        {!c.automatic && ' · Routine autovacuum disabled'}</p>
      {s.next && <p>{s.next}</p>}
      <details>
        <summary className="cursor-pointer">Why this table was checked</summary>
        <p>Its dead-row estimate rose over three days through {formatTime(c.history_at)}.
          The follow-up covers this table only. Inserts and freezing use separate triggers.</p>
        {c.last_vacuum_at && <p>Last recorded vacuum · {formatTime(c.last_vacuum_at)}</p>}
        <p>Table activity may have changed since the check.</p>
      </details>
    </>}
  </section>
}
