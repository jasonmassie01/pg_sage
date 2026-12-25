import { detectProvider } from './providers'

// The doctor returns short provider codes. A direct connection can be
// recognized from the host before any credentials leave the browser.
export function ComputeCost({ host, provider }) {
  const kind = detectProvider(host)
  const source = kind === 'unknown' ? String(provider ?? '').toLowerCase() : kind
  const neon = source === 'neon'
  if (!neon && source !== 'lb' && source !== 'lakebase') return null
  return (
    <p data-testid="compute-cost" role="note" className="rounded p-3 mb-3 text-sm"
      style={{ border: '1px solid var(--accent)' }}>
      <strong>Monitoring can increase compute costs.</strong>{' '}
      Regular checks can keep {neon ? 'Neon' : 'Lakebase'} awake even when your app is idle.
      Review your compute budget before continuing.
      {neon && ' A restart after sleeping can also clear slow query statistics.'}
    </p>
  )
}
