import { formatMeasure } from '../../lib/review'

function IndexAdvice({ change }) {
  return <dl className="space-y-1">
    <dt className="font-semibold">Target</dt><dd>{change.target}</dd>
    <dt>Suggested operation</dt>
    <dd><pre className="whitespace-pre-wrap break-all">{change.sql}</pre></dd>
    <dt>Expected effect</dt><dd>{change.expected_effect}</dd>
    <dt>Before proceeding</dt><dd>{change.prerequisites}</dd>
    <dt>Verification</dt><dd>{change.verification}</dd>
    <dt>When to stop</dt><dd>{change.abort}</dd>
    <dt>Recovery limits</dt><dd>{change.recovery}</dd>
    <dt>Conditional recovery</dt>
    <dd><pre className="whitespace-pre-wrap break-all">{change.rollback_sql}</pre></dd>
  </dl>
}

export function RegressionDecision({ pilot, linked }) {
  if (!pilot) return null
  if (!pilot.advisory_only || !['observe', 'proposed'].includes(pilot.status) ||
      (pilot.status === 'proposed' && !pilot.proposal)) {
    return <p>Regression decision unavailable</p>
  }
  return <section className="space-y-2">
    <h3 className="font-semibold">Query regression{!linked && ' · advisory only'}</h3>
    <p>{pilot.decision}</p>
    {!linked && <p>No changes submitted.</p>}
    {pilot.status === 'proposed' && <IndexAdvice change={pilot.proposal} />}
    <h4 className="font-semibold">Other explanations and limits</h4>
    <ul>{[...(pilot.alternatives || []), ...(pilot.limitations || [])].map((s, i) =>
      <li key={i}>{s}</li>)}</ul>
    <details>
      <summary>Decision evidence</summary>
      {(pilot.evidence_ids || []).map(id => <code key={id} className="block">{id}</code>)}
      <p className="break-all">Revision {pilot.revision}</p>
    </details>
  </section>
}

function Hour({ name, ms, calls, samples }) {
  return <p>{name} · {formatMeasure(ms / calls)} ms per call · {formatMeasure(ms)} ms over{' '}
    {formatMeasure(calls)} calls · {samples} samples</p>
}

export function ComparisonDetails({ data: d }) {
  if (!d.query_id || !(d.prior_calls > 0 && d.calls > 0) ||
      !Number.isFinite(d.prior_exec_ms) || !Number.isFinite(d.recent_exec_ms)) return null
  return <details>
    <summary>How the mean changed</summary>
    <Hour name="Prior hour" ms={d.prior_exec_ms} calls={d.prior_calls}
      samples={d.prior_pairs} />
    <Hour name="Recent hour" ms={d.recent_exec_ms} calls={d.calls} samples={d.recent_pairs} />
    {d.source && <p>Source · <code>{d.source}</code></p>}
  </details>
}
