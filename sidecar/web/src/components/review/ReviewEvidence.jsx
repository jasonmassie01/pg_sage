import { formatMeasure, isSignalStage, planHref } from '../../lib/review'
import { exactTime } from '../../lib/inboxActivity'
import { formatTime } from '../../lib/time'
import { PLAN_STATUS, stageStatus } from '../../pages/actions/plans'

const muted = { color: 'var(--text-secondary)' }
const label = s => s.replaceAll('_', ' ')

function recoveryStatus(plan) {
  if (!plan.action_id) return ''
  const outcome = plan.action_outcome
  if (outcome === 'reverted' || outcome === 'rolled_back') {
    const at = plan.rolled_back_at
    return 'Reversal recorded' + (at ? ' · ' + formatTime(at) : '')
  }
  if (outcome === 'rolling_back') return 'Reversal in progress'
  if (outcome === 'rollback_failed') return 'Reversal failed'
  return ''
}

export function ReviewPlan({ plan, pilot, database, brief }) {
  if (!plan) return null
  if (brief && !brief.plan_id) return null
  if ((!brief && !Number.isSafeInteger(plan.plan_id)) || plan.plan_id < 1 || !plan.plan_hash ||
      !pilot?.revision || pilot.revision !== plan.revision || !database) {
    return <p role="alert">Plan link unavailable. Refresh the review and check the revision.</p>
  }
  const recovery = recoveryStatus(plan)
  const pending = plan.status === 'proposed'
  const expired = pending && (plan.expired || brief?.task === 'refresh')
  const operatorDecision = ['rejected', 'cancelled'].includes(plan.status)
  const closed = operatorDecision || plan.status === 'voided'
  // A stage that never started says nothing once the plan closed or expired.
  const stage = (closed || expired) && plan.step_state === 'pending' ? null : plan.step_state
  // The plan page's words, so both pages name the same state the same way.
  return <section className="space-y-1 rounded border p-3"
    style={{ borderColor: 'var(--border)' }}>
    {recovery && <p className="font-semibold">{recovery} · Check the latest action log</p>}
    {!brief && <a href={planHref(plan.plan_id, database)} className="underline font-semibold">
      View plan #{plan.plan_id}</a>}
    <p>{recovery && 'Original plan · '}
      {expired ? 'Change expired' : PLAN_STATUS[plan.status] || plan.status}
      {stage && <> · {stageStatus({ state: stage })}</>}</p>
    {pending && !expired && exactTime(plan.expires_at) !== null && <p>
      Evidence expires <time dateTime={plan.expires_at}>{formatTime(plan.expires_at)}</time>
      {' '}at the latest. Approval can close sooner if the issue clears.</p>}
    {plan.reason && <p style={{ overflowWrap: 'anywhere' }}>
      {operatorDecision ? plan.reason : label(plan.reason)}</p>}
    {plan.detail && <p>{plan.detail}</p>}
    {plan.queue_id && <p>Queue #{brief?.queue_id ?? plan.queue_id}</p>}
    {plan.action_id && <p>Action #{brief?.action_id ?? plan.action_id}</p>}
    {plan.verdict && <p>{recovery ? 'Earlier watch' : 'Watch result'} · {label(plan.verdict)}</p>}
    {plan.recovery && <p>{recovery ? 'Original recovery policy' : 'Recovery'} · {plan.recovery}</p>}
    <details>
      <summary>Approval and measurement details</summary>
      <code className="break-all">{plan.plan_hash}</code>
      {plan.measurement && <Measurement data={plan.measurement} />}
    </details>
  </section>
}

// Identity fields (ids, ordinals, query ids) are shown exactly as recorded.
const isIdentity = key => /(^|_)(id|ordinal|queryid)$/.test(key)

// Measurement is the verifier's detail: one labelled row per field.
function Measurement({ data }) {
  if (data === null || typeof data !== 'object' || Array.isArray(data)) {
    return <p>{JSON.stringify(data)}</p>
  }
  return Object.entries(data).map(([key, value]) => <p key={key}>{label(key)} ·{' '}
    {value !== null && typeof value === 'object' ? JSON.stringify(value)
      : isIdentity(key) ? String(value) : formatMeasure(value)}</p>)
}

function Signal({ data }) {
  return <details>
    <summary>{label(data.topic)} · {label(data.state || 'unknown')}</summary>
    <p>{data.source} {data.evidence}</p>
    <p>{data.formula}</p>
    {Object.entries(data.values || {}).map(([key, value]) =>
      <p key={key}>{label(key)} · {formatMeasure(value)}</p>)}
    <p>{data.alternative}</p>
    <p>{data.next}</p>
  </details>
}

function Estimate({ name, data }) {
  if (!data) return null
  return <p>{name} · estimated {data.estimated_rows} · observed {data.actual_rows} rows</p>
}

function receipt(data) {
  const id = data.receipt_id
  const text = data.receipt_id_text
  if (typeof text === 'string' && /^[1-9]\d{0,18}$/.test(text) && Number(text) === id) {
    return 'Clone receipt #' + text
  }
  if (Number.isSafeInteger(id) && id > 0 && !text) return 'Clone receipt #' + id
  return 'Exact receipt number unavailable'
}

function Experiment({ data }) {
  const idle = data.clone_state === 'not_started' && !data.cleaned && !data.receipt_id
  const cleaned = data.cleaned === true && (!data.clone_state || data.clone_state === 'cleaned')
  const status = idle ? 'not started' : cleaned ? 'cleaned up' : 'cleanup unconfirmed'
  const p = cleaned && data.proposal
  return <details>
    <summary>Clone experiment · {status}</summary>
    <p>{data.reason}</p>
    <Estimate name="Before" data={data.before} />
    <Estimate name="Refresh alone" data={data.control} />
    <Estimate name="Higher target" data={data.after} />
    {!idle && <p>{data.cost?.priced
      ? <>Clone estimate · {data.cost.currency} {data.cost.amount ?? 0}</>
      : 'Clone cost unknown'}</p>}
    {(data.receipt_id || data.receipt_id_text) && <p>{receipt(data)}</p>}
    {p && <>
      <h3 className="font-semibold">Statistics advice · separate approval required</h3>
      <p>{p.alternative}</p>
      <p>{p.prerequisites}</p>
      <pre className="whitespace-pre-wrap">{p.set?.sql}</pre>
      <pre className="whitespace-pre-wrap">{p.refresh?.sql}</pre>
      <p>{p.verification}</p>
      <p>{p.recovery_limit}</p>
      <pre className="whitespace-pre-wrap">{p.restore_setting}</pre>
    </>}
    <code className="break-all">{data.digest}</code>
  </details>
}

const entries = value => Array.isArray(value) ? value : []
const text = value => typeof value === 'string' ? value.trim() : ''

// Durable citations are candidate keys or evidence paths. Model aliases alone
// cannot identify a source outside the original run.
const cited = id => typeof id === 'string' && /^(?:cand:\S+|[a-z][a-z_]*\/[^/\s].*)$/.test(id)

function ModelObservations({ claims, target }) {
  const items = entries(claims).filter(c => text(c?.text) &&
    entries(c.evidence_ids).length > 0 && c.evidence_ids.every(cited))
  if (!items.length) return null
  return <details aria-label={`Model observations for ${target}`}
    style={{ overflowWrap: 'anywhere' }}>
    <summary className="cursor-pointer">Advisory model observations · {items.length}</summary>
    <ul className="mt-1 list-disc space-y-2 pl-5">
      {items.map((item, i) => <li key={i}>
        <p>{item.text}</p>
        <div className="flex flex-wrap gap-x-2" style={muted}>
          <span>Evidence</span>
          {item.evidence_ids.map((id, j) => <code key={j}>{id}</code>)}
        </div>
      </li>)}
    </ul>
  </details>
}

function ModelEvidence({ run }) {
  const dropped = entries(run.report?.analysis?.dropped).filter(d => text(d?.candidate_id))
  const calls = (run.stages || []).filter(s =>
    s.name.startsWith('model_request_') && Array.isArray(s.output?.prompt_sha256))
  return <>
    {dropped.length > 0 && <section className="space-y-1">
      <h3 className="font-semibold">Issues outside the model ranking · {dropped.length}</h3>
      <p style={muted}>These checks remain visible for independent review.</p>
      {dropped.map(d => <div key={`${run.run_id}-${d.candidate_id}`}>
        <p>{label(text(d.kind)) || d.candidate_id} · {text(d.target)}</p>
        <p style={muted}>{text(d.reason)}</p>
        <p>{entries(d.evidence_ids).filter(cited).join(', ')}</p>
        <ModelObservations claims={d.claims} target={text(d.target) || d.candidate_id} />
      </div>)}
    </section>}
    {calls.map(({ name, output: o }) => <details key={name}>
      <summary>{o.model} · {o.role} · {o.status}</summary>
      <p>{o.prompt_version} · {o.tool_policy} · {o.protocol}</p>
      <p>Limits · {o.max_steps} steps · {o.max_calls} calls · {o.max_tokens} tokens</p>
      {o.prompt_sha256.map((digest, i) =>
        <code key={i} className="block break-all">Request {i + 1} · {digest}</code>)}
    </details>)}
  </>
}

// Require both observations. A measured zero is valid in either window.
const countPair = (prior, recent) =>
  Number.isSafeInteger(prior) && prior >= 0 && Number.isSafeInteger(recent) && recent >= 0

export function ReviewEvidence({ run }) {
  const usage = run.usage
  const c = run.discovery?.contrast
  const signals = (run.stages || []).filter(isSignalStage)
  const exp = run.stages?.find(s => s.name === 'experiment' && s.state !== 'skipped')?.output
  return <div className="space-y-2">
    {c && <div>
      <p>Query plan {text(c.plan) || 'unknown'}
        {countPair(c.prior_rows, c.recent_rows) && <> · rows {c.prior_rows} → {c.recent_rows}</>}
      </p>
      {countPair(c.prior_temp_blocks_written, c.recent_temp_blocks_written) &&
        <p>Temporary blocks written ·{' '}
          {c.prior_temp_blocks_written} → {c.recent_temp_blocks_written}</p>}
      {countPair(c.prior_shared_reads, c.recent_shared_reads) &&
        <p>Shared blocks read ·{' '}
          {c.prior_shared_reads} → {c.recent_shared_reads}</p>}
    </div>}
    {signals.map(s => <Signal key={s.name} data={s.output} />)}
    {exp && <Experiment data={exp} />}
    <ModelEvidence run={run} />
    {usage?.runs > 0 && <p style={muted}>Model runs · {usage.runs} · {usage.input_tokens} input
      {' '}tokens · {usage.output_tokens} output tokens ·{' '}
      {usage.priced_runs === usage.runs && Number.isFinite(usage.cost_usd)
        ? <>USD {usage.cost_usd}</> : 'cost unknown'}</p>}
  </div>
}
