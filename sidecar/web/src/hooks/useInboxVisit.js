import { useEffect, useRef, useState } from 'react'
import { useAPI } from './useAPI'
import { apiGet } from '../lib/api'
import { sinceWindow } from '../lib/inbox'
import { activityView, visitResponse } from '../lib/inboxActivity'

const SEEN_AFTER_MS = 5000
export const dbParam = (db, sep) => (db && db !== 'all'
  ? sep + 'database=' + encodeURIComponent(db) : '')

function useSeen(url, database) {
  const [seen, setSeen] = useState({ ready: false, seenAt: null, canMark: false })
  useEffect(() => {
    let live = true
    apiGet(url)
      .then(data => {
        if (live) setSeen(visitResponse(data, database, Date.now()))
      })
      .catch(err => {
        if (live) setSeen({ ready: true, seenAt: null, failed: err?.status !== 404,
          canMark: false })
      })
    return () => { live = false }
  }, [url, database])
  return seen
}

async function postSeen(url, through, scopeID) {
  const res = await fetch(url, {
    method: 'POST', credentials: 'include',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ seen_at: through, scope_id: scopeID }),
  })
  if (!res.ok) throw new Error(`Could not record this visit (${res.status}). Refresh to retry.`)
}

// Write the first fully displayed server horizon at most once per visit.
// A failed read, scope change or hidden tab cancels the full countdown.
function useMark(url, cursor, scopeID) {
  const [error, setError] = useState(null)
  const done = useRef(false)
  useEffect(() => {
    if (!cursor || done.current) return
    let timer
    const arm = () => {
      clearTimeout(timer)
      if (done.current || document.visibilityState !== 'visible') return
      timer = setTimeout(() => {
        if (document.visibilityState !== 'visible') return
        done.current = true
        postSeen(url, cursor, scopeID).catch(err => setError(err.message))
      }, SEEN_AFTER_MS)
    }
    arm()
    document.addEventListener('visibilitychange', arm)
    return () => {
      clearTimeout(timer)
      document.removeEventListener('visibilitychange', arm)
    }
  }, [url, cursor, scopeID])
  return error
}

export function useInboxVisit(database, complete) {
  const [openedAt] = useState(() => Date.now())
  const url = '/api/v1/inbox/seen' + dbParam(database, '?')
  const seen = useSeen(url, database)
  const win = sinceWindow(seen.seenAt, openedAt)
  const filter = win.firstVisit ? 'since=24h' : 'after=' + encodeURIComponent(seen.seenAt)
  const target = '/api/v1/outcomes?view=activity&' + filter + dbParam(database, '&')
  const query = useAPI(seen.ready ? target : null, 30000)
  const horizon = Math.max(openedAt, query.updatedAt || 0)
  const view = activityView(query, database, win, seen.seenAt, horizon)
  const cursor = complete && seen.canMark ? view.cursor : null
  const markError = useMark(url, cursor, seen.scopeID)
  return { ...view, query, seen, win, openedAt, markError }
}
