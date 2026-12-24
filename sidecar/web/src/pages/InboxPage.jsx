import { useMemo, useState } from 'react'
import { useAPI } from '../hooks/useAPI'
import { dbParam, useInboxVisit } from '../hooks/useInboxVisit'
import { QueryState } from '../components/QueryState'
import { LoadingSpinner } from '../components/LoadingSpinner'
import { WhyNotButton } from '../components/WhyNotPanel'
import { usePendingActionsRefetch } from '../components/Layout'
import { clearOutcomes, goalSentence, sinceLabel, sourceErrorText } from '../lib/inbox'
import { requestQueue } from '../lib/inboxTriage'
import { RequestList } from './inbox/RequestList'
import { Lead } from './inbox/Lead'
import { PeriodicVisits } from './inbox/PeriodicVisits'
import { visitSource, visitSummary } from './inbox/visitSummary'
import { SinceLastVisit } from './inbox/SinceLastVisit'
import { ExternalAgentRequests } from './mcptokens/ExternalAgentRequests'

const muted = { color: 'var(--text-secondary)' }

function windowLabel({ seen, win, openedAt }) {
  if (seen.failed) return 'Could not read when you were last here: changes in the last 24 hours.'
  if (win.firstVisit) return 'First visit: changes in the last 24 hours.'
  return 'Changes ' + sinceLabel(win.from, openedAt) + '.'
}

function hours(n) {
  return Number(n).toLocaleString(undefined, { maximumFractionDigits: 1 }) + ' h'
}

function ValueLine({ query, database }) {
  const counts = query.data?.change_counts?.this_month
  if (counts && !query.error && !query.stale && !query.data?.partial) {
    return <p className="text-sm" data-testid="inbox-value" style={muted}>
      {counts.done ? `This month, ${counts.done} changes. ${counts.helped} helped, ` +
        `${counts.undone} undone. ` : 'No changes this month. '}
      <a href={'#/ledger?section=value' + dbParam(database, '&')} className="underline"
        style={{ color: 'var(--accent)' }}>Review results</a>
    </p>
  }
  if (counts) return null
  const saved = query.data?.dba_hours_saved
  if (query.error || query.stale ||
    ![saved?.this_week, saved?.all_time].every(Number.isFinite)) return null
  return <p className="text-sm" data-testid="inbox-value" style={muted}>
    Verified DBA hours saved: {hours(saved.this_week)} this week, {hours(saved.all_time)} all
    time. <a href={'#/ledger?section=value' + dbParam(database, '&')}
      className="underline" style={{ color: 'var(--accent)' }}>
      Open Value</a>
  </p>
}

function Summary({ visit, gap, database, user }) {
  const { win, changes, openedAt, outstanding } = visit
  const when = win.firstVisit ? 'in the last 24 hours' : sinceLabel(win.from, openedAt)
  const clear = clearOutcomes(changes)
  if (outstanding.length && clear) {
    const earlier = outstanding.length === 1 ? '1 earlier change needs' :
      outstanding.length + ' earlier changes need'
    const latest = changes.length === 1 ? '1 change' : changes.length + ' changes'
    return <p data-testid="inbox-summary" className="text-sm" style={muted}>
      {earlier} recovery review. {gap && 'Coverage incomplete. '}
      {gap ? 'At least ' : ''}{latest} {when}.
    </p>
  }
  const summary = goalSentence(changes, when, !!gap)
  const quiet = !gap && clear
  return <>
    <p data-testid={quiet ? 'inbox-goal' : 'inbox-summary'} className="text-sm" style={muted}>
      {summary}
    </p>
    {quiet && database && database !== 'all' && <WhyNotButton user={user} database={database}
      label="Nothing proposed? See why" />}
  </>
}

function NeedsSection({ data, onDecided, ...summary }) {
  const items = data.items
  const total = Number.isInteger(data.total) ? Math.max(data.total, items.length) : items.length
  const failed = sourceErrorText(data.errors)
  const assigned = items.length && !data.partial && items.every(item => item.actionable)
  const label = assigned ? 'Needs you' : 'Open requests'
  return <section className="space-y-2" aria-label={label}>
    {failed && <p role="status" data-testid="inbox-source-errors" className="text-sm"
      style={{ color: 'var(--yellow)' }}>{failed}</p>}
    {items.length > 0 && <>
      <h2 className="text-lg font-semibold" style={{ color: 'var(--text-primary)' }}>
        {label} ({total}{data.lower_bound ? '+' : ''})</h2>
      {total > items.length && <p data-testid="inbox-truncated" className="text-xs" style={muted}>
        Showing the first {items.length} of {total}. Open each page for the rest.</p>}
      <RequestList items={items} onDecided={onDecided} />
    </>}
    {!items.length && (failed
      ? <p className="text-sm" style={muted}>Nothing waits in the sources that answered.</p>
      : <Summary {...summary} />)}
  </section>
}

function WaitingAgentRequests({ data, canReview }) {
  const waiting = data.items.filter(it => it.kind === 'change_approval' && !it.recovery)
    .map(it => ({ database: it.database, id: it.id }))
  if (!canReview || waiting.length === 0) return null
  return <ExternalAgentRequests mode="waiting" waiting={waiting} />
}

function inventoryReady(query, database) {
  if (!query) return true
  if (query.error || query.stale || query.loading) return false
  const rows = query.data?.databases
  const n = query.data?.summary?.total_databases
  if (!Array.isArray(rows) || !rows.length || n !== rows.length) return false
  return database === 'all' || rows.some(r => r?.name === database)
}

function missing(ready, queue, visit) {
  if (!ready) return { source: 'inventory',
    detail: 'Database inventory incomplete. Refresh to check the current scope.' }
  if (queue.partial) return queue.errors[0] || { source: 'inbox',
    detail: queue.truncated ? 'Only part of the request list was returned.' : undefined }
  if (!visit.seen.ready || visit.seen.failed) return { source: 'visit history' }
  if (visit.gaps.partial) return {
    source: 'activity', database: visit.query.data?.errors?.[0]?.database,
    detail: visit.gaps.cut ? 'Activity is truncated. Check the outcome ledger.' : undefined,
  }
  return null
}

function InboxSession({ database = 'all', user, inventory, children, refresh, panel, unresolved,
  blockQuiet, afterLead }) {
  const refetchBadge = usePendingActionsRefetch()
  const inbox = useAPI('/api/v1/inbox?attention=true' + dbParam(database, '&'), 30000)
  const ready = inventoryReady(inventory, database)
  const queue = requestQueue(ready ? inbox : { ...inbox, stale: true }, database, user?.role)
  const visit = useInboxVisit(database, ready && !queue.partial && !unresolved)
  const gap = missing(ready, queue, visit)
  const value = useAPI('/api/v1/value' + dbParam(database, '?'), 60000)
  const canReview = ready && (user?.role === 'admin' || user?.role === 'operator')
  const onDecided = () => {
    inbox.refetch?.()
    visit.query.refetch?.()
    refetchBadge()
  }
  const loading = ready && !queue.items.length && (inbox.loading || !visit.seen.ready ||
    visit.query.loading) && !queue.errors.length
  const quiet = !gap && !queue.items.length && !visit.outstanding.length &&
    clearOutcomes(visit.changes)
  const home = inventory?.data?.home?.databases
  const health = Array.isArray(home)
    ? home.find(row => database === 'all' || row.name === database)?.state : ''
  const needsAttention = blockQuiet || health && health !== 'watching'
  const showRuntime = !loading && !(quiet && (unresolved || needsAttention))
  return (
    <div className="space-y-4" data-testid="inbox-page">
      {showRuntime && <Lead items={queue.items} visit={visit} database={database}
        role={user?.role} gap={gap} refresh={refresh} />}
      {afterLead}
      {panel}
      {ready && <a className="inline-flex underline min-h-11 items-center"
        href={'#/issues?view=priorities' + dbParam(database, '&')}>Review issues by priority</a>}
      {loading && <LoadingSpinner />}
      <QueryState query={inbox} skeleton={null}>
        {showRuntime && <NeedsSection data={queue} visit={visit} gap={gap}
          onDecided={onDecided} database={database} user={user} />}
      </QueryState>
      {visit.seen.ready && <SinceLastVisit database={database} query={visit.query}
        changes={visit.changes} outstanding={visit.outstanding} canUndo={canReview && !gap}
        gaps={visit.gaps} label={windowLabel(visit)} />}
      {visit.markError && <p role="status" className="text-xs" style={muted}>{visit.markError}</p>}
      <WaitingAgentRequests data={queue} canReview={canReview} />
      <ValueLine query={value} database={database} />
      {children}
    </div>
  )
}

// Share the same handoff across setup and the singleton Inbox. Never mount
// runtime queries or decisions just to review a read-only registration.
function ScopedInbox(props) {
  const source = visitSource(props)
  const query = useAPI(source, 15 * 60 * 1000)
  const mode = props.inventory?.data?.mode
  const { data, loading, error, errorStatus, refetch } = query
  const state = useMemo(() => source && visitSummary({ data, loading, error, errorStatus }, mode),
    [source, data, loading, error, errorStatus, mode])
  const runtime = props.visitsOnly ? null : props.database
  const panel = state && <PeriodicVisits state={state} retry={refetch} runtime={runtime} />
  if (props.visitsOnly) return panel
  return <InboxSession {...props} panel={panel} unresolved={state?.unresolved} />
}

export function InboxPage(props) {
  const [revision, setRevision] = useState(0)
  const { database, user, inventory } = props
  const key = JSON.stringify([database, user?.id, user?.role, user?.email, user?.user, revision])
  function refresh() {
    inventory?.refetch?.()
    setRevision(n => n + 1)
  }
  return <ScopedInbox key={key} {...props} refresh={refresh} />
}
