import { useMemo, useState, useSyncExternalStore } from 'react'
import { useAPI } from '../hooks/useAPI'
import { QueryState } from '../components/QueryState'
import { StackedAreaChart } from '../components/StackedAreaChart'
import { queryStale } from '../lib/queryState'
import { queryDetailHref } from '../lib/workload'
import { CoverageNotice } from './QueriesCoverageNotice'

// QueriesPage: the workload explorer (market-01). The top table ranks the
// window's statements from the query store by load (execution seconds per
// wall-clock second), and the chart stacks the active sessions by wait
// class the collector samples each cycle. Each row opens the statement's
// query page.

const ORDERS = [
  { id: 'load', label: 'Load' }, { id: 'calls', label: 'Calls' },
  { id: 'mean', label: 'Mean time' }, { id: 'rows', label: 'Rows' },
]
const number = new Intl.NumberFormat('en-US', { maximumFractionDigits: 1 })
const PROVIDER_LABELS = {
  performance_insights: 'Performance Insights', lakebase: 'Lakebase wait counters',
}

const card = { background: 'var(--bg-card)', border: '1px solid var(--border)' }
const topInterval = 60_000
const isoEnd = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$/

// A hung refresh can keep the last good table visible. Give its notices one
// shared deadline, based on the server's window end rather than arrival time.
function slowdownWindow(until) {
  let fresh = false
  function subscribe(notify) {
    const end = typeof until === 'string' && isoEnd.test(until) ? Date.parse(until) : NaN
    const age = Date.now() - end
    // Tolerate minor clock skew without extending a notice beyond one minute.
    fresh = age >= -5000 && age < topInterval
    notify()
    if (!fresh) return () => {}
    const timer = setTimeout(() => {
      fresh = false
      notify()
    }, topInterval - Math.max(0, age))
    return () => clearTimeout(timer)
  }
  return { subscribe, snapshot: () => fresh }
}

function RecentSlowdown({ sample }) {
  if (!sample || sample.stale || Array.isArray(sample)) return null
  const { calls, prior_calls: prior, mean_ms: mean, baseline_ms: baseline } = sample
  if (!Number.isSafeInteger(calls) || calls <= 0 ||
      !Number.isSafeInteger(prior) || prior <= 0 ||
      !Number.isFinite(mean) || !Number.isFinite(baseline) ||
      baseline <= 0 || mean <= baseline) return null

  // Avoid rounding a short baseline to zero or hiding a real increase.
  const rounded = number.format(baseline)
  const ms = rounded === '0' || rounded === number.format(mean) ? String : number.format
  const summary = (value, count) =>
    `${ms(value)} ms (${number.format(count)} ${count === 1 ? 'call' : 'calls'})`
  return (
    <p role="note" aria-label="Recent slowdown" className="mt-1 font-sans break-normal leading-5"
      style={{ color: 'var(--text-primary)' }}>
      <strong>Recent slowdown.</strong>{' '}
      Recent mean {summary(mean, calls)}, prior mean {summary(baseline, prior)}.{' '}
      Check for wider inputs, temp files or a plan change.
    </p>
  )
}

function TopRow({ row, scope, responseDatabase, stale }) {
  const fleet = scope === 'all'
  const db = row.database === undefined && !fleet ? responseDatabase : row.database
  const matches = (fleet || scope === db) &&
    (responseDatabase === undefined || responseDatabase === scope)
  const href = matches && queryDetailHref(row.queryid, db)
  const label = String(row.queryid ?? '')
  return (
    <tr data-testid="top-query-row" className="border-t"
      style={{ borderColor: 'var(--border)' }}>
      {fleet && <td className="py-1 pr-3">{row.database}</td>}
      <td className="py-1 pr-3 font-mono">
        {href
          ? <a href={href} className="underline" style={{ color: 'var(--accent)' }}>{label}</a>
          : label}
      </td>
      <td className="py-1 pr-3 font-mono text-xs break-all max-w-md">
        {row.query || <span style={{ color: 'var(--text-secondary)' }}>
          {row.text_unavailable || 'no statement text'}</span>}
        {href && !stale && !row.stale && <RecentSlowdown sample={row.recent_slowdown} />}
      </td>
      <td className="py-1 pr-3 text-right">{row.load.toFixed(3)}</td>
      <td className="py-1 pr-3 text-right">{number.format(row.calls)}</td>
      <td className="py-1 pr-3 text-right">{number.format(row.mean_time_ms)} ms</td>
      <td className="py-1 text-right">{number.format(row.rows)}</td>
    </tr>
  )
}

function TopTable({ data, scope, stale }) {
  const fleet = scope === 'all'
  const until = !stale && !data.stale && data.queries?.some(row => row.recent_slowdown)
    ? data.until : null
  const clock = useMemo(() => slowdownWindow(until), [until])
  const fresh = useSyncExternalStore(clock.subscribe, clock.snapshot, () => false)
  if (!data.queries?.length) {
    const why = data.coverage === 'not_measurable'
      ? 'No query has two samples in one statistics epoch in this window yet.'
      : 'No query samples in this window yet.'
    return <p data-testid="top-queries-empty" className="text-sm"
      style={{ color: 'var(--text-secondary)' }}>{why}</p>
  }
  return (
    <table data-testid="top-queries" className="w-full text-sm">
      <thead style={{ color: 'var(--text-secondary)' }}>
        <tr className="text-left">
          {fleet && <th scope="col" className="pr-3">Database</th>}
          <th scope="col" className="pr-3">Query ID</th>
          <th scope="col" className="pr-3">Statement</th>
          <th scope="col" className="pr-3 text-right" title="Execution seconds per second">Load</th>
          <th scope="col" className="pr-3 text-right">Calls</th>
          <th scope="col" className="pr-3 text-right">Mean</th>
          <th scope="col" className="text-right">Rows</th>
        </tr>
      </thead>
      <tbody>
        {data.queries.map(row => (
          <TopRow key={`${row.database}:${row.queryid}`} row={row}
            scope={scope} responseDatabase={data.database} stale={!fresh} />
        ))}
      </tbody>
    </table>
  )
}

function ProviderWaits({ provider }) {
  const label = PROVIDER_LABELS[provider.source] || provider.source
  const entries = Object.entries(provider.load_by_wait || {}).sort((a, b) => b[1] - a[1])
  return (
    <p data-testid="wait-provider" className="text-xs mb-2"
      style={{ color: 'var(--text-secondary)' }}>
      Preferred source: {label} (current load by wait class:{' '}
      {entries.map(([cls, v]) => `${cls} ${v.toFixed(2)}`).join(', ')}).
      {provider.unit_confirmed === false &&
        ` Wait time unit not yet confirmed (assumed ${provider.wait_event_time_unit}).`}
    </p>
  )
}

function WaitLoad({ database }) {
  const pick = !database || database === 'all'
  const wait = useAPI(pick ? null
    : `/api/v1/wait-load?database=${encodeURIComponent(database)}`, 60000)
  if (pick) {
    return <p data-testid="wait-load-pick" className="text-sm"
      style={{ color: 'var(--text-secondary)' }}>
      Select a database to see its wait-class load.</p>
  }
  return (
    <QueryState query={wait}>
      {data => (
        <div data-testid="wait-load">
          <p className="text-xs mb-2" style={{ color: 'var(--text-secondary)' }}>
            Active sessions by wait class, {data.sampling || 'sampled each collector cycle'}
            {' '}from {data.source}.
          </p>
          {data.provider && <ProviderWaits provider={data.provider} />}
          <StackedAreaChart series={data.series || []} classes={data.classes || []} />
        </div>
      )}
    </QueryState>
  )
}

export function QueriesPage({ database }) {
  const [order, setOrder] = useState('load')
  const scope = database || 'all'
  const top = useAPI(`/api/v1/queries/top?database=${encodeURIComponent(scope)}`
    + `&order=${order}`, topInterval)
  return (
    <div className="space-y-6">
      <section className="rounded p-4" style={card}>
        <h2 className="text-sm font-semibold mb-3" style={{ color: 'var(--text-primary)' }}>
          Wait-class load
        </h2>
        <WaitLoad database={database} />
      </section>
      <section className="rounded p-4" style={card}>
        <div className="flex flex-wrap items-center gap-2 mb-3">
          <h2 className="text-sm font-semibold flex-1" style={{ color: 'var(--text-primary)' }}>
            Top statements, last hour
          </h2>
          {ORDERS.map(o => (
            <button key={o.id} type="button" onClick={() => setOrder(o.id)}
              aria-pressed={order === o.id} className="px-2 py-1 rounded text-xs"
              style={{ border: '1px solid var(--border)',
                color: order === o.id ? 'var(--accent)' : 'var(--text-secondary)' }}>
              {o.label}
            </button>
          ))}
        </div>
        <CoverageNotice database={scope} />
        <QueryState query={top}>
          {data => <TopTable data={data} scope={scope} stale={queryStale(top)} />}
        </QueryState>
      </section>
    </div>
  )
}
