import { exactTime } from '../../lib/inboxActivity'
import { formatTime } from '../../lib/time'

const muted = { color: 'var(--text-secondary)' }
const metricUnits = {
  mean_exec_time: ' ms', blocks_per_call: ' blocks/call', shared_blks_per_call: ' blocks/call',
  index_bytes: ' bytes', dead_tuples: ' dead rows', rows_deleted: ' rows',
}

function calls(value) {
  if (typeof value !== 'string' || !/^[1-9]\d{0,18}$/.test(value)) return null
  if (BigInt(value) > 9223372036854775807n) return null
  return BigInt(value).toLocaleString(undefined) + (value === '1' ? ' call' : ' calls')
}

function Reading({ name, value, unit, count }) {
  return <span>
    <span style={muted}>{name} </span>
    <strong>{value.toLocaleString(undefined, { maximumSignificantDigits: 6 })}{unit}</strong>
    {count && <span style={muted}> · {count}</span>}
  </span>
}

function EvidenceTime({ before, after, label }) {
  const left = exactTime(before)
  const right = exactTime(after)
  if (left === null || right === null || left > right) return null
  return <span style={muted}>
    {label} <time dateTime={before}>{formatTime(before)}</time> to{' '}
    <time dateTime={after}>{formatTime(after)}</time>
  </span>
}

export function Measurement({ row }) {
  const pair = row?.measurement
  const pct = row?.measured?.change_pct
  if (!pair || !Number.isFinite(pct) || pair.metric !== row.measured.metric) return null
  const { before, after, metric, window_start, window_end } = pair
  if (typeof metric !== 'string' || !Number.isFinite(before) || before <= 0 ||
    !Number.isFinite(after) || after < 0 ||
    Math.abs(100 * (after - before) / before - pct) > 0.051) {
    return null
  }
  const unit = Object.hasOwn(metricUnits, metric) ? metricUnits[metric] : ''
  const b = calls(pair.before_calls)
  const a = calls(pair.after_calls)
  const samples = metric === 'mean_exec_time' && b && a
  if ((pair.before_calls != null || pair.after_calls != null) && !samples) return null
  return <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm tabular-nums">
    <Reading name="Before" value={before} unit={unit} count={samples && b} />
    <Reading name="After" value={after} unit={unit} count={samples && a} />
    <EvidenceTime before={window_start} after={window_end} label="Verification window" />
  </div>
}

export function WatchTimes({ watch }) {
  if (!watch || !['pending', 'extended', 'overdue'].includes(watch.state)) return null
  const next = exactTime(watch.next)
  const end = exactTime(watch.deadline)
  if (next === null || end === null || next > end) return null
  return <p className="text-sm tabular-nums" style={muted}>
    {watch.state !== 'overdue' && <>Next check{' '}
      <time dateTime={watch.next}>{formatTime(watch.next)}</time> · </>}
    Deadline <time dateTime={watch.deadline}>{formatTime(watch.deadline)}</time>
  </p>
}
