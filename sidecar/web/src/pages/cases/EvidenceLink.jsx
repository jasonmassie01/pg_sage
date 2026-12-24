// EvidenceLink cites one evidence item of an investigation. It is a
// button, not an href="#evidence-<id>": the dashboard routes on the hash,
// so such a link would leave Issues for "Page not found" (web-product-01).
// onCite opens the item and brings it into view.

export function EvidenceLink({ id, onCite, className = 'underline' }) {
  return (
    <button type="button" data-testid={`evidence-link-${id}`} className={className}
      style={{ color: 'var(--accent)' }} onClick={() => onCite?.(id)}>
      evidence
    </button>
  )
}
