import { useCallback, useEffect, useState } from 'react'

// rules-12b: the Cases page's finding source lives in the hash
// (#/cases?finding_source=<subsystem>), so a reload keeps it.

const PARAM = 'finding_source'

// SOURCE_LABELS names the subsystems of the server's finding registry
// (internal/findingcat Subsystems), which lists the accepted keys (W-20).
const SOURCE_LABELS = Object.freeze({
  advisor: 'Advisor', cloud: 'Cloud', custom: 'Custom checks', facts: 'Facts',
  forecaster: 'Forecasts', governance: 'Governance', incident: 'Incidents',
  migration: 'Migrations', optimizer: 'Index optimizer', query_tuning: 'Query tuning',
  rules: 'Rule checks', schema_lint: 'Schema lint', sre: 'Sage SRE', tuning: 'Tuning',
})

// findingSourceLabel names a finding source for people; a key this
// dashboard does not know (a newer server) is worded from the key.
export function findingSourceLabel(source) {
  if (Object.hasOwn(SOURCE_LABELS, source)) return SOURCE_LABELS[source]
  const words = String(source || '').replaceAll('_', ' ')
  return words.charAt(0).toUpperCase() + words.slice(1)
}

function splitHash(hash) {
  const text = String(hash || '')
  const at = text.indexOf('?')
  return at < 0 ? [text, ''] : [text.slice(0, at), text.slice(at + 1)]
}

// findingSourceFromHash is the hash's finding source, or '' for All.
export function findingSourceFromHash(hash = window.location.hash) {
  return new URLSearchParams(splitHash(hash)[1]).get(PARAM) || ''
}

// hashWithFindingSource is hash with its finding source set to source,
// or removed for All (''), keeping the path and the other parameters.
export function hashWithFindingSource(hash, source) {
  const [path, query] = splitHash(hash)
  const params = new URLSearchParams(query)
  if (source) params.set(PARAM, source)
  else params.delete(PARAM)
  const next = params.toString()
  return next ? `${path}?${next}` : path
}

// useFindingSource is [source, setSource]: the hash's finding source,
// following hash changes, and a setter that writes it to the hash.
export function useFindingSource() {
  const [source, setSource] = useState(() => findingSourceFromHash())
  useEffect(() => {
    const onHashChange = () => setSource(findingSourceFromHash())
    window.addEventListener('hashchange', onHashChange)
    return () => window.removeEventListener('hashchange', onHashChange)
  }, [])
  const choose = useCallback(next => {
    const hash = hashWithFindingSource(window.location.hash, next)
    if (hash !== window.location.hash) window.location.hash = hash
    setSource(next)
  }, [])
  return [source, choose]
}
