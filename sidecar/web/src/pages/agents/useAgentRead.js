import { useCallback, useEffect, useRef, useState } from 'react'
import { freezeItems, listAgents, listFreezes, listUsers, sponsorOptions } from './agentsApi'
import { exactTime } from '../../lib/inboxActivity'

const principal = id => typeof id === 'string' && /^agp_[a-z2-7]{20}$/.test(id)
const text = s => typeof s === 'string' && s.trim().length > 0
const unique = (rows, field) => new Set(rows.map(field)).size === rows.length

export function isIdentity(a) {
  return principal(a?.id) && text(a.name) && /^[a-z][a-z0-9-]{1,62}$/.test(a.name) &&
    ['active', 'frozen', 'retired'].includes(a.status) && text(a.profile) && text(a.env_ceiling) &&
    typeof a.tainted === 'boolean' && (a.sponsor_user_id == null ||
      (Number.isSafeInteger(a.sponsor_user_id) && a.sponsor_user_id > 0))
}

export async function readAgents(signal, previous) {
  const page = await listAgents(previous?.next, signal)
  const rows = page?.items
  const next = page?.next_cursor
  if (!Array.isArray(rows) || rows.length > 200 || !rows.every(isIdentity) ||
    typeof next !== 'string' || (next && (!rows.length || !/^[a-z][a-z0-9-]{1,62}$/.test(next)
      || next === previous?.next))) throw new Error('Incomplete directory')
  const items = [...(previous?.items || []), ...rows]
  if (!unique(items, a => a.id) || !unique(items, a => a.name)) {
    throw new Error('Duplicate agent')
  }
  const profiles = page.profiles ?? previous?.profiles
  if (profiles && (!Array.isArray(profiles) || !profiles.every(p => text(p?.name) &&
    (p.env_ceiling == null || text(p.env_ceiling))))) throw new Error('Incomplete profiles')
  return { items, next, profiles, connection: page.connection ?? previous?.connection,
    retireGraceDays: Number.isInteger(page.retire_grace_days)
    ? page.retire_grace_days : previous?.retireGraceDays }
}

export async function readSponsors(signal) {
  const rows = await listUsers(signal)
  return sponsorOptions(rows.filter(u => Number.isSafeInteger(u?.id) && u.id > 0 &&
    !u.disabled && text(u.email)))
}

function validFreeze(f) {
  if (!text(f?.reason) || !text(f.set_by) || exactTime(f.set_at) === null ||
      typeof f.after_kill !== 'boolean') return false
  const pending = f.pending_release
  if (pending != null) {
    const requested = exactTime(pending.requested_at)
    const expires = exactTime(pending.expires_at)
    if (!Number.isSafeInteger(pending.request_id) || pending.request_id < 1 ||
      !text(pending.requested_by) || requested === null || expires === null ||
      expires <= requested) return false
  }
  switch (f.scope) {
    case 'fleet': return f.target === ''
    case 'database': return text(f.target)
    case 'principal': return principal(f.target)
    default: return false
  }
}

// A principal can be outside the first 200 open freezes. A narrow read must
// return exactly the row for this agent, including on older sidecars.
export async function readPrincipalFreeze(signal, id) {
  if (!principal(id)) throw new Error('Invalid agent identity')
  const page = await listFreezes(signal, id)
  const rows = page?.freezes
  if (page?.truncated !== false || !Array.isArray(rows) || rows.length !== 1 ||
      !validFreeze(rows[0]) || rows[0].scope !== 'principal' || rows[0].target !== id) {
    throw new Error('Could not verify the agent freeze')
  }
  return rows[0]
}

export async function readFreezes(signal) {
  const page = await listFreezes(signal)
  const rows = page?.freezes
  if (!Array.isArray(rows) || rows.length > 200 || typeof page.truncated !== 'boolean' ||
    !rows.every(validFreeze) || !unique(rows, f => f.scope + '/' + f.target)) {
    throw new Error('Incomplete freeze list')
  }
  return { items: freezeItems(page), truncated: page.truncated }
}

// An explicit absent switch differs from a failed open-freezes read. During
// a control store outage pg_sage can still attempt its direct emergency path.
function failure(err) {
  if (err?.status === 401 || err?.status === 403) return 'denied'
  if (err?.status === 404) return 'missing'
  if (err?.status === 503 && (err.reason === 'unavailable' ||
    err.message === 'agent store unavailable')) return 'unavailable'
  return 'unknown'
}

// No retries or writes. Responses that lose a race with refresh, unmount or the
// deadline must never revive an older release form or overwrite newer evidence.
export function useAgentRead(read, enabled = true) {
  const [state, set] = useState({ pending: enabled, data: null, error: null })
  const current = useRef(null)
  const reload = useCallback(async previous => {
    current.current?.abort()
    const controller = new AbortController()
    current.current = controller
    const { signal } = controller
    set(old => ({ ...old, pending: true, error: null }))
    const timer = setTimeout(() => {
      controller.abort()
      set(old => ({ ...old, pending: false, error: 'timeout' }))
    }, 12000)
    signal.addEventListener('abort', () => clearTimeout(timer), { once: true })
    try {
      const data = await read(signal, previous)
      if (!signal.aborted) set({ data, pending: false, error: null })
    } catch (err) {
      if (signal.aborted) return
      const error = failure(err)
      set(old => ({ data: error === 'unknown' ? old.data : null, pending: false, error }))
    } finally {
      clearTimeout(timer)
    }
  }, [read])
  useEffect(() => {
    if (enabled) reload()
    return () => current.current?.abort()
  }, [enabled, reload])
  return { ...state, fresh: !!state.data && !state.pending && !state.error,
    reload: () => reload(), more: () => reload(state.data) }
}
