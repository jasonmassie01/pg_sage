import { useEffect, useRef, useState } from 'react'
import { useAPI } from '../hooks/useAPI'
import { useLiveRefetch } from '../hooks/useLiveEvents'
import { apiSend } from '../lib/api'
import { gradeURL, reviewHref, reviewParams, reviewRunID, viewedURL } from '../lib/review'
import { gateRow, inboxHref } from '../lib/scorecard'
import { scorecardMatches } from '../components/review/scorecardScope'
import { formatTime } from '../lib/time'
import { CheckupPage } from './CheckupPage'
import { EmptyState } from '../components/EmptyState'
import { ErrorBanner } from '../components/ErrorBanner'
import { QueryState } from '../components/QueryState'
import { Activation } from '../components/review/Activation'
import { DeepReview } from '../components/review/DeepReview'
import { GradeCard } from '../components/review/GradeCard'
import { DimensionTable } from '../components/review/DimensionTable'
import { ReviewDelta } from '../components/review/ReviewDelta'
import { ReviewReport } from '../components/review/ReviewReport'
import { ReviewScorecard } from '../components/review/ReviewScorecard'
import { useReviewScorecard } from '../hooks/useReviewScorecard'

// ReviewPage (review-01b) is one database's Sage Review: the latest grade,
// its dimensions, what changed since the previous grade and the report.
// The database comes from ?db= (the grade chips link there), else the
// picker. While a run is in progress the page polls every 5 s and shows a
// banner; the next poll after it finishes shows the new report. Under the
// report is the scorecard and the model gate (review-05b), read on its own.
//
// Opening a finished review sends its read receipt once (POST
// .../review/runs/{id}/viewed), unless the server says this person already
// opened it. A failed receipt is retried once and never blocks the page.

const RUNNING_POLL_MS = 5000
const IDLE_POLL_MS = 60000
const VIEW_RETRY_MS = 1000

export function ReviewPage({ route, database, user, inventoryPending = false,
  inventoryError = null, onRetryInventory }) {
  const db = reviewParams(route, database)
  const params = new URLSearchParams(String(route || '').split('?')[1] || '')
  const linked = [...params.getAll('database'), ...params.getAll('db')].some(Boolean)
  const legacy = String(route || '').replace(/^#/, '').split('?')[0] === '/review'
  const report = legacy || params.get('section') === 'report'
  // The shell scopes a linked database only once the inventory answers.
  if (linked && inventoryPending) {
    return <InventoryWait error={inventoryError} onRetry={onRetryInventory} />
  }
  if (!params.has('run')) {
    return <ReviewHome key={user?.id} db={db} user={user} report={report} />
  }
  const id = reviewRunID({ run_id: params.get('run') })
  const names = [...params.getAll('database'), ...params.getAll('db')]
  if (!id || !db || names.length !== 1 || names[0] !== db || params.getAll('run').length !== 1) {
    return <p role="alert">Invalid investigation link. Open the review for this database.</p>
  }
  return <ReviewRecord key={db + '/' + id} db={db} id={id} role={user?.role} />
}

// A database switch closes the old report but must preserve in-flight writes
// for this user. Switching accounts clears the receipt cache.
function ReviewHome({ db, user, report }) {
  const receipts = useRef(new Map())
  return (
    <CheckupPage database={db} user={user}>
      {db && <LatestReview key={JSON.stringify([db, report])} db={db} user={user}
        report={report} receipts={receipts} />}
    </CheckupPage>
  )
}

function InventoryWait({ error, onRetry }) {
  if (!error) return <p role="status">Loading the database list…</p>
  const message = error instanceof Error ? error.message : String(error)
  return <ErrorBanner message={`The database list could not be read: ${message}`}
    onRetry={onRetry} />
}

// A linked record is read-only. Keep it separate from grade polling and read receipts.
function ReviewRecord({ db, id, role }) {
  const path = '/api/v1/databases/' + encodeURIComponent(db) + '/review/runs/' + id
  const query = useAPI(path, IDLE_POLL_MS)
  useLiveRefetch(['review'], query.refetch, { database: db })
  return <div className="space-y-3">
    <a className="underline text-sm" style={{ color: 'var(--accent)' }}
      href={reviewHref(db)}>Latest review</a>
    <QueryState query={query}>
      {run => reviewRunID(run) === id
        ? <DeepReview run={run} database={db} role={role} />
        : <p role="alert">The response identifies a different investigation.</p>}
    </QueryState>
  </div>
}

function LatestReview({ db, user, report, receipts }) {
  const [expanded, disclose] = useState(report)
  const [interval, setPollInterval] = useState(IDLE_POLL_MS)
  const scorecard = useReviewScorecard(db)
  const query = useAPI(db ? gradeURL(db) : null, interval)
  useLiveRefetch(['review'], db ? query.refetch : null, { database: db })
  // Adjusted during render (not in an effect): the next poll uses it.
  const active = query.data?.running
    || ['investigating', 'queued'].includes(query.data?.investigation?.state)
  const wanted = active ? RUNNING_POLL_MS : IDLE_POLL_MS
  if (wanted !== interval) setPollInterval(wanted)
  useReadReceipt(receipts, db, !expanded || query.error || query.loading ? null : query.data)
  if (!db) return <EmptyState message="Select a database to see its review." />
  return (
    <QueryState query={query}>
      {data => <ReviewBody data={data} database={db} user={user} scorecard={scorecard}
        expanded={expanded} disclose={disclose}
        stale={Boolean(query.error)} refresh={query.refetch} />}
    </QueryState>
  )
}

function PendingReview({ scorecard, database, user }) {
  const data = scorecard?.data
  if (user?.role !== 'admin' || scorecard?.loading || scorecard?.stale || scorecard?.error ||
    !scorecardMatches(data, database) || data.scorecard.truncated || data.pending_unavailable ||
    gateRow(data.gate, 'G-M1')?.verdict !== 'pending_approval') return null
  return <p className="text-sm">
    A change to AI permissions for {database} needs review.{' '}
    <a className="underline inline-flex min-h-11 items-center" href={inboxHref(database)}>
      Approve in the Inbox
    </a>
  </p>
}

function ReviewBody({ data, database, user, scorecard, refresh, stale, expanded, disclose }) {
  const latest = data?.latest
  const id = gradeID(database, latest, data?.latest_id_text)
  if (latest && !id) {
    const issue = latest.database !== database
      ? 'It identifies a different database.'
      : 'Its finished run could not be verified.'
    return <section aria-label="Senior DBA">
      <ErrorBanner message={'Refresh the grade. ' + issue} onRetry={refresh} />
    </section>
  }
  return (
    <div className="space-y-4">
      {data?.running && (
        <p role="status" data-testid="review-running" className="rounded px-3 py-2 text-sm"
          style={{ border: '1px solid var(--accent)' }}>
          A grade is running. Senior DBA started at {formatTime(data.running.started_at)}.
          This page updates when it finishes.
        </p>
      )}
      {data?.investigation_error && <p role="alert">{data.investigation_error}</p>}
      {stale && data?.investigation && <p role="status">
        Refresh before changing this investigation. Its last known state is shown below.
      </p>}
      {data?.investigation && <DeepReview database={database} run={data.investigation}
        admin={!stale && user?.role === 'admin'} role={user?.role} refresh={refresh} permalink
        key={database + '/' + reviewRunID(data.investigation)} />}
      <Activation data={data?.activation} database={database} refresh={refresh}
        admin={user?.role === 'admin'} stale={stale || Boolean(data?.investigation_error) ||
          Boolean(data?.investigation && data?.activation?.state === 'ready')} />
      {!latest && !data?.running && !data?.investigation && !data?.activation && (
        <EmptyState message="First grade runs after the first look." />
      )}
      {latest && (
        <>
          {!expanded && !stale &&
            <PendingReview scorecard={scorecard} database={database} user={user} />}
          <details open={expanded} onToggle={e => disclose(e.currentTarget.open)}
            className="mt-4 rounded-lg border p-3" style={{ borderColor: 'var(--border)' }}>
          <summary className="cursor-pointer">Previous scoring and detailed evidence</summary>
          <GradeCard run={latest} whyNow={data.why_now} id={id} />
          <DimensionTable dimensions={latest.grade?.dimensions} />
          <GradeEvidence data={data} database={database} id={id} />
          {expanded && <ReviewScorecard query={scorecard} database={database} user={user} />}
          </details>
        </>
      )}
    </div>
  )
}

// A broken reference should hide only the section it cannot substantiate.
// The database grade, its history and any plan are separate claims.
function GradeEvidence({ data, database, id }) {
  const { previous, delta, report } = data
  const priorID = gradeID(database, previous, data.previous_id_text)
  const sameHistory = previous
    ? priorID && priorID !== id && delta?.first_run === false
    : delta?.first_run === true && data.previous_id_text === undefined
  const sameReport = id && reviewRunID(report) === id &&
    (report.database === undefined || report.database === database)
  return <>
    {delta && (sameHistory
      ? <ReviewDelta delta={delta} previous={previous} />
      : <p role="alert">
        Refresh the comparison. The previous grade could not be verified for this database.
      </p>)}
    {report && (sameReport
      ? <ReviewReport report={report} database={database} />
      : <p role="alert">Refresh the report. It does not match this grade.</p>)}
  </>
}

// Never round a PostgreSQL bigint into the identity of another grade.
function gradeID(db, run, exact) {
  if (!run || run.database !== db || !['done', 'partial'].includes(run.status)) return null
  const id = reviewRunID({ run_id: run.id, run_id_text: exact })
  return id && Number(id) === run.id ? id : null
}

// Share pending writes across selection changes. Cache only successful receipts,
// so a failed request from a previous view cannot suppress a later visit.
function postReceipt(receipts, key, url) {
  if (!receipts.has(key)) {
    const write = apiSend('POST', url, {}).then(() => true, error => {
      receipts.delete(key)
      throw error
    })
    receipts.set(key, write)
  }
  return receipts.get(key)
}

// This component is keyed to the current user. A hidden view may be replaced
// by a newer grade before it is actually displayed.
function useReadReceipt(receipts, db, data) {
  const runID = gradeID(db, data?.latest, data?.latest_id_text)
  const viewed = Boolean(data?.viewed_at)
  useEffect(() => {
    if (!db || !runID || viewed) return undefined
    const key = JSON.stringify([db, runID])
    let timer = null
    let cancelled = false
    let ready = true
    let retry = false
    const acknowledge = () => {
      if (!ready || document.visibilityState !== 'visible') return
      ready = false
      postReceipt(receipts.current, key, viewedURL(db, runID)).catch(error => {
        if (cancelled) return
        if (retry) {
          console.warn('Could not record the review read receipt after retry', error.status)
          return
        }
        timer = setTimeout(() => {
          ready = true
          retry = true
          acknowledge()
        }, VIEW_RETRY_MS)
      })
    }
    document.addEventListener('visibilitychange', acknowledge)
    acknowledge()
    return () => {
      cancelled = true
      document.removeEventListener('visibilitychange', acknowledge)
      clearTimeout(timer)
    }
  }, [receipts, db, runID, viewed])
}
