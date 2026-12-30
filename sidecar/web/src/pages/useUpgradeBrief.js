import { useEffect, useState } from 'react'
import { useAPI } from '../hooks/useAPI'
import { apiGet } from '../lib/api'
import { consistentSettings, consistentTables } from './UpgradeSettingsCheck'

export const defaults = { method: 'pg_upgrade', major: '', target: '' }

export async function readBrief(url, { signal }) {
  const controller = new AbortController()
  const abort = () => controller.abort()
  signal.addEventListener('abort', abort, { once: true })
  const timer = setTimeout(abort, 30000)
  try {
    return await apiGet(url, { signal: controller.signal, cache: 'no-store' })
  } catch (error) {
    if (!signal.aborted && controller.signal.aborted) {
      throw new Error('The check did not finish. Try again.')
    }
    throw error
  } finally {
    clearTimeout(timer)
    signal.removeEventListener('abort', abort)
  }
}

// A selected version must be one of the actual options. The current-version
// response names the source itself and does not offer a comparison.
function selectableVersions({ source, target, newest_major: newest }) {
  if (![source?.major, target?.major, newest].every(n => Number.isSafeInteger(n) && n > 0)) {
    return null
  }
  const count = newest - source.major
  if (count <= 0) return target.major === source.major ? [] : null
  const options = Array.from({ length: Math.min(count, 20) }, (_, i) => newest - i)
  return options.includes(target.major) ? options : null
}

function matches(b, versions, database, { method, major, target }) {
  if (!versions || b.requested_database !== database) return false
  if (!versions.length && (major || target)) return false
  const expected = major ? Number(major) : Math.max(b.newest_major, b.source.major)
  if (b.target.major !== expected) return false
  const peer = b.target_database === undefined ? '' : b.target_database
  if (peer !== target) return false
  // The server only fills in the current version when no upgrade plan exists.
  if (!versions.length && (b.method === '' || b.method === undefined)) return true
  if (b.method === undefined) return !target && !major && method === defaults.method
  return b.method === method
}

export function useUpgradeBrief(database, choices, history, inventoryStale) {
  const { method, major, target } = choices
  const params = new URLSearchParams({ method })
  if (major) params.set('target_major', major)
  if (target) params.set('target_database', target)
  const base = '/api/v1/databases/' + encodeURIComponent(database) + '/upgrade-brief'
  const url = history ? null : base + '?' + params
  const { data: b, loading, error, errorStatus, stale, refetch } = useAPI(url, 0, readBrief)
  // A recovered list proves membership only. Keep earlier evidence historical until
  // a fresh brief replaces it. A failed brief already offers a deliberate retry.
  const [previous, setPrevious] = useState()
  if (inventoryStale && previous !== b) setPrevious(b)
  if (!inventoryStale && previous !== undefined && previous !== b) setPrevious(undefined)
  const refreshing = !inventoryStale && !error && previous !== undefined && previous === b
  useEffect(() => {
    if (refreshing) refetch()
  }, [refreshing, refetch])
  if (history || loading || (error && !stale)) return { base, error, errorStatus, refetch }
  const versions = b && selectableVersions(b)
  if (!matches(b, versions, database, choices)) {
    return { error: error || 'The result did not match your database, method or version.' }
  }
  if (versions.length && !consistentTables(b)) {
    return { error: error || 'The publisher table check does not match this plan. Check again.' }
  }
  if (versions.length && !consistentSettings(b)) {
    return { error: error || 'The settings check does not match this plan. Check again.' }
  }
  return { result: b, error, refetch, refreshing, versions }
}
