import { useCallback, useEffect, useRef, useState } from 'react'
import { exactTime } from '../../lib/inboxActivity'
import { inventory, validCoverage, validSources } from './observeInventory'

const base = '/api/v1/databases/discovered'
const uncertain = 'Change unconfirmed. Refresh to verify the registration before acting again.'
const changed = 'Registration changed or disappeared. Refresh and check its identity.'
const messages = { adopt: 'Database adopted.', ignore: 'Candidate ignored.' }
const states = { adopt: 'adopted', ignore: 'ignored' }

async function get(url, signal) {
  const response = await fetch(url, { signal, credentials: 'include', cache: 'no-store' })
  return { status: response.status, data: response.ok ? await response.json() : null }
}

async function read(id, signal) {
  const visitURL = base + '?view=coverage' + (id ? '&registration_id=' + id : '')
  const [first, second] = await Promise.allSettled([
    get(visitURL, signal), !id && get(base, signal),
  ])
  const visit = first.value
  const listing = second.value
  if (!id && visit?.status === 404 && listing?.status === 404) return { unavailable: true }
  const feed = validCoverage(visit?.data, id) ? visit.data : null
  const list = validSources(listing?.data) ? listing.data : null
  const issues = []
  if (!feed) {
    issues.push(id && visit?.status === 404
      ? 'Registration no longer available. Check the link with the fleet owner.'
      : 'Visit information unavailable. Refresh to verify the registration.')
  }
  if (!id && !list) issues.push('Discovery sources unavailable. Refresh to verify the list.')
  return {
    rows: inventory(list, feed, Boolean(id)), sources: list?.sources, feed,
    error: issues.join(' '), incomplete: feed?.truncated || feed?.partial,
  }
}

async function rejection(response) {
  if ([409, 404].includes(response.status)) return changed
  if (response.status === 403) return 'An administrator must make this change.'
  if (response.status === 401) return 'Sign in again and refresh before making changes.'
  if (response.status === 400) {
    const body = await response.json()
    return body?.error === 'needs enrolled'
      ? 'Registration needs enrolled status. Refresh to verify.'
      : 'Request rejected. Check the registration and refresh.'
  }
  return uncertain
}

async function submit(item, action, at) {
  const suffix = item.reg ? '?registration_id=' + item.reg : ''
  const response = await fetch(base + '/' + item.id + '/' + action + suffix, {
    method: 'POST', credentials: 'include', headers: { 'Content-Type': 'application/json' },
    body: action === 'extend' ? JSON.stringify({ hours: 24 }) : undefined,
  })
  if (!response.ok) return { error: await rejection(response) }
  const data = await response.json()
  if (action !== 'extend') {
    return data?.status === states[action] ? { message: messages[action] } : { error: uncertain }
  }
  const expiry = exactTime(data?.expires_at)
  const previous = exactTime(item.member?.expires_at) ?? exactTime(at)
  if (!expiry || expiry <= previous || expiry <= exactTime(at)) return { error: uncertain }
  return { message: 'Expiry extended by 24 hours.', expires: data.expires_at }
}

function verify(next, receipt) {
  if (!receipt?.message || !next.rows) return next
  const row = next.rows.find(item => item.id === receipt.id && item.reg === receipt.reg)
  const current = row?.member || row?.row
  if (current && !row.conflict) {
    if (receipt.expires && exactTime(current.expires_at) === exactTime(receipt.expires)) return next
    const state = current.discovery_status || current.status
    if (!receipt.expires && state === states[receipt.action]) return next
  }
  const message = 'Latest read differs from the receipt. Refresh and verify before acting again.'
  return { ...next, stale: true, error: [next.error, message].filter(Boolean).join(' ') }
}

// A receipt locks the prior selection before the next read. A cancelled read cannot
// replace a later selection, and closing the page never retries a write.
export function useDiscovery(id) {
  const [snapshot, setSnapshot] = useState(null)
  const [receipt, setReceipt] = useState(null)
  const [pending, setPending] = useState(false)
  const gate = useRef(false)
  const active = useRef(null)
  const reload = useCallback(async confirmed => {
    active.current?.abort()
    const controller = new AbortController()
    active.current = controller
    setSnapshot(null)
    const next = await read(id, controller.signal)
    if (!controller.signal.aborted) setSnapshot(verify(next, confirmed))
  }, [id])
  useEffect(() => {
    reload()
    return () => active.current?.abort()
  }, [reload])

  async function act(item, action) {
    if (gate.current || snapshot?.stale || receipt?.error) return
    if (!snapshot?.rows.includes(item) || !item.actions.includes(action)) return
    gate.current = true
    setPending(true)
    setReceipt(null)
    try {
      const result = await submit(item, action, snapshot.feed?.as_of)
      if (active.current?.signal.aborted) return
      const name = item.member?.name || item.row.dbname
      const confirmed = { ...result, name, action, id: item.id, reg: item.reg }
      setReceipt(confirmed)
      if (result.message) await reload(confirmed)
    } catch (error) {
      if (!(error instanceof Error)) throw error
      setReceipt({ error: uncertain })
    } finally {
      gate.current = false
      setPending(false)
    }
  }
  function refresh() {
    if (gate.current) return
    const prior = snapshot?.stale && receipt?.message ? receipt : null
    setReceipt(prior)
    reload(prior)
  }
  return { snapshot, pending, act, refresh, receipt }
}
