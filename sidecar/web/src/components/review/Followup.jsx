import { formatTime } from '../../lib/time'
import { QueryIDLink } from './QueryIDLink'
import { coverage, limits, shift } from './reviewFollowup'
import { difference } from './handoffText'

function Peers({ peers: p, database }) {
  if (!p) return null
  if (!p.matched) return <p>No matching peers among {p.observed} other queries observed.</p>
  const s = p.slowest
  return <div>
    <p>{coverage(p)} · Net work {difference(p.time_change_ms)} at later volume</p>
    {s && <p>Largest added time among peers at least 2× slower ·{' '}
      <QueryIDLink database={database} id={s.query_id} /> · {shift(s)} ·{' '}
      {difference(s.time_change_ms)} over {s.after_calls} calls</p>}
  </div>
}

function Window({ w, database, title }) {
  const t = w.target
  return <div className="mt-2">
    <h4 className="font-semibold">{title} · {formatTime(w.from)} – {formatTime(w.to)}</h4>
    {t && <p>Target <strong>{shift(t)}</strong> · {t.before_calls} → {t.after_calls} calls
      {' '}· {t.before_samples} → {t.after_samples} active minutes</p>}
    {w.target_gap && <p>Target unavailable · {w.target_gap}</p>}
    <Peers peers={w.peers} database={database} />
    <p>{w.detail}</p>
  </div>
}

export function Followup({ report: r, database }) {
  if (!r) return null
  const w = r.observation
  return <section className="handoff-clue" aria-label="After the change">
    <h3 className="font-semibold text-base">Workload after the change</h3>
    {r.problem ? <p>{r.problem}</p> : <>
      <p>Baseline · {formatTime(w.baseline_from)} – {formatTime(w.baseline_to)} · {limits}</p>
      {r.recovery &&
        <Window w={r.recovery} database={database} title="After reversal" />}
      <Window w={w} database={database} title="After execution" />
      <details className="mt-2">
        <summary className="cursor-pointer font-semibold">How the comparison works</summary>
        <p>Both checks use the 30 minutes before execution as the baseline. Each query
          needs 30 calls in at least 15 active minutes per window with stable counters.
          We exclude samples affected by resets, missing endpoints or long gaps.</p>
        <p>Peer time is the difference in mean times multiplied by later calls.
          A faster query can hide a slower one in the net total. A doubled peer with
          at least 30 seconds of extra work in half an hour prompts inspection after
          a clean watch result. The plan watch and its recovery rules remain separate.</p>
      </details>
    </>}
  </section>
}
