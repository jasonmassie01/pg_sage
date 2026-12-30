import { useEffect, useState } from 'react'
import { useAPI } from '../hooks/useAPI'
import { apiGet } from '../lib/api'
import { publisherMatches } from './UpgradePublisherCheck'

async function readBrief(url, { signal }) {
  const controller = new AbortController()
  const abort = () => controller.abort()
  signal.addEventListener('abort', abort, { once: true })
  const timer = setTimeout(abort, 30000)
  try {
    return await apiGet(url, { signal: controller.signal })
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

export function useUpgradeBrief(database, major, target, inventoryStale) {
  const params = new URLSearchParams()
  if (major) params.set('target_major', major)
  if (target) params.set('target_database', target)
  const base = '/api/v1/databases/' + encodeURIComponent(database) + '/upgrade-brief'
  const url = params.size ? base + '?' + params : base
  const { data: b, loading, error, stale, refetch } = useAPI(url, 0, readBrief)
  // A recovered list proves membership only. Keep earlier evidence historical until
  // a fresh brief replaces it. A failed brief already offers a deliberate retry.
  const [previous, setPrevious] = useState()
  if (inventoryStale && previous !== b) setPrevious(b)
  if (!inventoryStale && previous !== undefined && previous !== b) setPrevious(undefined)
  const refreshing = !inventoryStale && !error && previous !== undefined && previous === b
  useEffect(() => {
    if (refreshing) refetch()
  }, [refreshing, refetch])
  if (loading || (error && !stale)) return { error, refetch }
  const versions = b && selectableVersions(b)
  if (!versions || b.requested_database !== database || (!versions.length && (major || target)) ||
    (major && b.target.major !== Number(major)) || (b.target_database || '') !== target) {
    return { error: error || 'The result did not match this database or version.', refetch }
  }
  if (versions.length && !publisherMatches(b)) {
    return { error: error || 'The publisher check does not match this plan. Check again.', refetch }
  }
  return { result: b, error, refetch, refreshing, versions }
}
