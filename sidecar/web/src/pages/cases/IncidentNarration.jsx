import { useAPI } from '../../hooks/useAPI'

// Render validated model prose as text. Incident evidence can refresh after
// the summary is written, so its citation IDs belong to the earlier snapshot.
export function IncidentNarration({ database, incidentID }) {
  const path = '/api/v1/incidents/' + encodeURIComponent(incidentID) +
    '?database=' + encodeURIComponent(database)
  const { data } = useAPI(path, 30000)
  const n = data?.narration
  if (n?.source !== 'llm' || typeof n.text !== 'string' || !n.text.trim() ||
      !Array.isArray(n.citations) || !n.citations.length ||
      !n.citations.every(id => typeof id === 'string' && /^[EPH]\d+$/.test(id))) {
    return null
  }
  return (
    <section className="mt-3 space-y-1 border-l-2 pl-3"
      style={{ borderColor: 'var(--border)', color: 'var(--text-secondary)' }}>
      <h4 className="font-medium" style={{ color: 'var(--text-primary)' }}>
        AI incident summary
      </h4>
      <p>{n.text}</p>
      <p>Original evidence references {n.citations.join(', ')}. Conditions may have changed.</p>
    </section>
  )
}
