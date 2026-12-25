import { VerifyLog } from '../components/AccountReview'
import { useState } from 'react'
import { useAPI } from '../hooks/useAPI'
import { QueryState } from '../components/QueryState'
import { LiveTimeAgo } from '../components/TimeAgo'
import { ROLLBACK_LABELS as ROLLBACK, VERDICT_LABELS as VERDICTS } from '../lib/outcomes'
import { ValuePage } from './ValuePage'
import { ExternalAgentRequests } from './mcptokens/ExternalAgentRequests'
import { ledgerHref, outcomeLinks } from './actions/actionFocus'
import { ledgerTest, planHref } from './actions/plans'
import { hasMeasurement, ledgerRequest, ledgerRows } from './ledger/receipt'

// LedgerPage (ux-02a): what pg_sage changed in a window, one row per
// change from GET /api/v1/outcomes. The API computes every number (effect
// percent, the measured share); this page only words and formats them.
// #/ledger?evidence=<id> shows the changes that evidence id cites, over
// the whole retention. ux-11: Value is the ledger's summary (#/value
// redirects to section=value) and every external agent request is kept here
// (section=agents); each section mounts, and reads, only once open.

const pollMs = 60000
const WINDOWS = [['24h', 'Last 24 hours'], ['168h', 'Last 7 days'], ['720h', 'Last 30 days']]

const ORIGINS = {
  plan: 'Plan step', approved: 'Approved by a person', agent: 'Agent under its grant',
  autonomous: 'Autonomous under policy',
}

const muted = { color: 'var(--text-secondary)' }
const wrap = { overflowWrap: 'anywhere' }

function currentStatus(row) {
  const state = row.rollback_state
  const active = state === 'available' || state === 'not_reversible'
  if (!active) {
    if (state === 'rolled_back') {
      return { active, verdict: 'Undone', rollback: 'The change is no longer in place.' }
    }
    return { active, verdict: 'Needs a look', rollback: 'Check the recovery history.' }
  }
  const rollback = state === 'available' ? 'Open the change to check Undo.' :
    'This change has no automatic undo.'
  const unproven = row.result_state === 'helped' &&
    (row.verdict !== 'improved' || !hasMeasurement(row))
  const conflict = row.result_state === 'undone' ||
    (row.verdict === 'regressed' && row.result_state !== 'undo_failed')
  return { active, rollback, verdict: unproven || conflict ? 'Needs a look' : row.label }
}

// Recovery is the current status. Earlier measurements describe the period
// before a reversal and cannot certify how the database is doing now.
function statusOf(row) {
  if (row.run_state && row.result_state && typeof row.label === 'string' && row.label) {
    return currentStatus(row)
  }
  const state = row.rollback_state
  const active = state === 'available' || state === 'not_reversible'
  const rollback = state === 'rolled_back' || state === 'rollback_failed' || active
    ? ROLLBACK[state] : 'Recovery unconfirmed'
  const known = Object.hasOwn(VERDICTS, row.verdict)
  const unproven = row.verdict === 'improved' && !hasMeasurement(row)
  const verdict = known && !unproven ? VERDICTS[row.verdict] : 'Result unconfirmed'
  return { active, rollback, verdict: active || row.verdict === 'regressed'
    ? verdict : 'See recovery status' }
}

function pct(effect) {
  const v = effect.change_pct
  return `${v > 0 ? '+' : ''}${v}%`
}

function Measured({ row }) {
  if (!hasMeasurement(row)) {
    return <span>Not measured: {row.measured_reason || 'no measurement'}</span>
  }
  const expected = Number.isFinite(row.expected?.change_pct) &&
    row.expected.metric === row.measured.metric
  return (
    <span>
      {pct(row.measured)} {row.measured.metric}
      {expected && (
        <span className="ml-1 text-xs" style={{ color: 'var(--text-secondary)' }}>
          (expected {pct(row.expected)})
        </span>
      )}
    </span>
  )
}

function Links({ row, stage = false }) {
  const { action, issue } = outcomeLinks(row)
  const cls = stage ? 'flex min-h-11 items-center underline' : 'underline'
  return (
    <span className="flex flex-col gap-1" style={wrap}>
      {action && <a className={cls} href={action}
        aria-label={`Open action ${row.action_id} on ${row.database}`}>Action #{row.action_id}</a>}
      {issue && <a className={cls} href={issue}
        aria-label={`Open issue ${row.finding_id} on ${row.database}`}>Issue</a>}
      {row.evidence_id && <span className="text-xs" style={muted}>
        Decision evidence <span className="font-mono">{row.evidence_id}</span>
      </span>}
    </span>
  )
}

function StageReceipt({ row }) {
  const { active, rollback, verdict } = statusOf(row)
  return (
    <article data-testid={`ledger-row-${row.database}-${row.action_id}`}
      className="min-w-0 space-y-3 rounded border p-4 text-sm"
      style={{ ...wrap, borderColor: 'var(--border)' }}>
      <div>
        <p style={muted}>{row.database} · Executed <LiveTimeAgo timestamp={row.executed_at} /></p>
        <h2 className="text-lg font-semibold">{row.what}</h2>
        {row.why && <p style={muted}>{row.why}</p>}
      </div>
      <div>
        <p className="font-semibold">{active ? verdict : rollback}</p>
        {active && <Measured row={row} />}
        {!active && row.verdict === 'regressed' && <p>A regression was recorded.</p>}
        {!active && <p style={muted}>Check the action record for the recovery history.</p>}
      </div>
      {active && <p style={muted}>{row.rollback_state === 'available'
        ? 'Undo instructions are on file. The action record shows current eligibility.'
        : rollback}</p>}
      <Links row={row} stage />
    </article>
  )
}

function LedgerRow({ row }) {
  const { active, rollback, verdict } = statusOf(row)
  const tier = ledgerTest(row)
  return (
    <tr data-testid={`ledger-row-${row.database}-${row.action_id}`}
      style={{ borderTop: '1px solid var(--border)' }}>
      <td className="p-2 whitespace-nowrap"><LiveTimeAgo timestamp={row.executed_at} /></td>
      <td className="p-2">{row.database}</td>
      <td className="p-2">
        <div className="font-medium">{row.what}</div>
        {row.why && <div className="text-xs" style={{ color: 'var(--text-secondary)' }}>
          {row.why}</div>}
        <div className="text-xs" style={{ color: 'var(--text-secondary)' }}>
          {Object.hasOwn(ORIGINS, row.origin) ? ORIGINS[row.origin] : 'Unknown origin'}</div>
      </td>
      <td className="p-2">
        {verdict}
        {tier && (
          <div data-testid={`ledger-tier-${row.database}-${row.action_id}`}
            className="text-xs" style={{ color: 'var(--text-secondary)' }}>
            {tier}
          </div>
        )}
      </td>
      <td className="p-2">{active ? <Measured row={row} /> : 'Before recovery only'}</td>
      <td className="p-2">{rollback}</td>
      <td className="p-2"><Links row={row} /></td>
    </tr>
  )
}

function Summary({ summary: s, incomplete }) {
  const measured = s.measured_share === null || s.measured_share === undefined
    ? 'nothing to measure'
    : `${s.measured} of ${s.changes} with a measured effect`
  return (
    <p data-testid="ledger-summary" className="text-sm">
      {incomplete && 'Available records only · '}
      {s.changes} changes · {s.verified ?? '—'} verified · {s.reverted ?? '—'} reverted ·{' '}
      {s.inconclusive ?? '—'} inconclusive · {s.pending ?? '—'} not judged yet · {measured}
      {s.verified > 0 && <span className="block text-xs" style={muted}>
        Verified changes can include regressions.</span>}
    </p>
  )
}

function ReadErrors({ errors }) {
  if (!errors?.length) return null
  return (
    <div role="alert" className="rounded border p-3 text-sm"
      style={{ borderColor: 'var(--yellow)' }}>
      Results are incomplete because some databases could not be read.
      <ul className="mt-1 list-disc pl-5">
        {errors.map(e => <li key={e.database}>{e.error}</li>)}
      </ul>
    </div>
  )
}

function LedgerTable({ rows, incomplete }) {
  if (!rows?.length) {
    return <p role="status" className="text-sm">No changes in this window{
      incomplete ? ' could be confirmed.' : '.'}</p>
  }
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-sm">
        <thead>
          <tr className="text-left" style={{ color: 'var(--text-secondary)' }}>
            {['When', 'Database', 'Change', 'Verdict', 'Measured', 'Rollback', 'Links']
              .map(h => <th key={h} scope="col" className="p-2 font-medium">{h}</th>)}
          </tr>
        </thead>
        <tbody>{rows.map((r, i) =>
          <LedgerRow key={`${r.database}-${r.action_id || 'unknown-' + i}`} row={r} />)}
        </tbody>
      </table>
    </div>
  )
}

// Section is a collapsed part of the page that mounts its content only once
// open.
function Section({ testId, title, initiallyOpen, children }) {
  const [open, setOpen] = useState(initiallyOpen)
  return (
    <details data-testid={testId} open={open} className="rounded border p-3"
      style={{ borderColor: 'var(--border)' }}
      onToggle={e => setOpen(e.currentTarget.open)}>
      <summary className="cursor-pointer text-sm font-semibold">{title}</summary>
      {open && <div className="mt-3">{children}</div>}
    </details>
  )
}

function LedgerHeader({ request, since, setSince }) {
  const { evidence, database, stage, plan } = request
  if (stage) return (
    <div className="space-y-1 text-sm" style={wrap}>
      <div className="flex flex-wrap items-center justify-between gap-x-4">
        <a className="inline-flex min-h-11 items-center underline" href={planHref(plan, database)}>
          Back to plan #{plan}
        </a>
        <a className="inline-flex min-h-11 items-center underline" href={ledgerHref(database)}>
          Show all
        </a>
      </div>
      <p data-testid="ledger-evidence-filter" style={muted}>
        Stage evidence <span className="font-mono">{evidence}</span>
      </p>
    </div>
  )
  return (
    <div className="flex flex-wrap items-end justify-between gap-3 text-sm">
      <p style={muted}>
        What pg_sage changed or recorded for an agent. Compare expected and measured results.
      </p>
      {evidence ? (
        <p data-testid="ledger-evidence-filter" style={wrap}>
          Changes citing evidence <span className="font-mono">{evidence}</span>{' '}
          <a className="underline" href={ledgerHref(database)}>Show all</a>
        </p>
      ) : (
        <label>
          <span className="mr-2">Window</span>
          <select value={since} onChange={e => setSince(e.target.value)}
            className="rounded px-2 py-1" style={{ background: 'var(--bg-card)' }}>
            {WINDOWS.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
          </select>
        </label>
      )}
    </div>
  )
}

function ledgerProblem({ stage, database }, { data, stale, error }) {
  if (!stage) {
    return 'We could not confirm the requested records. Check your database selection and retry.'
  }
  // Recognize only unreadOutcomes' fixed, single-database disconnection.
  // Never display diagnostic text, partial records or an earlier failure.
  const reason = Array.isArray(data?.errors) && data.errors.length === 1 && data.errors[0]
  if (!stale && !error && reason?.database === database &&
    reason.error === `read outcomes: ${database}: not connected` &&
    data.truncated === false && !data.partial && data.since === '' &&
    Array.isArray(data.rows) && data.rows.length === 0 && data.summary?.changes === 0) {
    return `pg_sage is disconnected from ${database}. ` +
      'Retry when it reconnects to confirm the result.'
  }
  return 'We could not confirm this action. Check the originating plan or retry the lookup.'
}

function LedgerAnswer({ request, ledger }) {
  const data = ledger.data
  const rows = !ledger.error && !ledger.stale && ledgerRows(data, request)
  if (!rows) return (
    <div role="alert" className="rounded border p-3 text-sm"
      style={{ borderColor: 'var(--yellow)' }}>
      <p style={wrap}>{ledgerProblem(request, ledger)}</p>
      <button type="button" className="min-h-11 underline" onClick={() => ledger.refetch()}>
        Retry
      </button>
    </div>
  )
  if (request.stage) return <StageReceipt row={rows[0]} />
  const incomplete = Boolean(data.partial || data.truncated || data.errors.length)
  return (
    <>
      <ReadErrors errors={data.errors} />
      {(data.partial || data.truncated) && <p role="status" className="text-sm">
        Results are incomplete. Counts cover only the records returned by the databases.
      </p>}
      <Summary summary={data.summary} incomplete={incomplete} />
      {data.summary.changes > rows.length && <p className="text-sm" style={muted}>
        Showing {rows.length} of {data.summary.changes} changes. Narrow the database or time window
        to see fewer results.
      </p>}
      <LedgerTable rows={rows} incomplete={incomplete} />
    </>
  )
}

export function LedgerPage({ database, user, route }) {
  const [since, setSince] = useState('24h')
  const request = ledgerRequest(route ?? window.location.hash, database, since)
  const ledger = useAPI(request?.url ?? null, pollMs)
  if (!request) return (
    <div data-testid="ledger-page" className="space-y-2 text-sm">
      <p role="alert">This link is incomplete or its database is unavailable.
        Open a fresh link from the plan or choose a database.</p>
      <a className="inline-flex min-h-11 items-center underline" href={ledgerHref(database)}>
        Open ledger
      </a>
    </div>
  )
  const { section, stage } = request
  const canReview = user?.role === 'admin' || user?.role === 'operator'
  return (
    <div className="min-w-0 space-y-4" data-testid="ledger-page">
      <LedgerHeader request={request} since={since} setSince={setSince} />
      {!stage && user?.role === 'admin' && <VerifyLog database={database} key={database} />}
      {!stage && <Section testId="ledger-value" title="Value and change results"
        initiallyOpen={section === 'value'}>
        <ValuePage database={database} user={user} embedded />
      </Section>}
      {ledger.loading ? <QueryState query={ledger} /> :
        <LedgerAnswer request={request} ledger={ledger} />}
      {!stage && canReview && (
        <Section testId="ledger-agent-requests" title="External agent requests"
          initiallyOpen={section === 'agents'}>
          <ExternalAgentRequests />
        </Section>
      )}
    </div>
  )
}
