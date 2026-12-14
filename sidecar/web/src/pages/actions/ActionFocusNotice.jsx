function recordMessage(id, found, query) {
  if (found) return `Showing change record ${id} across all dates.`
  if (query.loading) return `Loading change record ${id}…`
  if (query.errorStatus === 403) return 'You do not have permission to read this change.'
  if (query.errorStatus === 404) return `Change record ${id} was not found on this database.`
  if (query.error) return `Change record ${id} could not be loaded.`
  return `Change record ${id} is not among the loaded records. Check the link and database.`
}

export function ActionFocusNotice({ id, found, query, allHref, onClear }) {
  return (
    <div data-testid="actions-action-focus" className="rounded border p-3 text-sm space-y-1"
      style={{ borderColor: 'var(--border)', background: 'var(--bg-card)' }}>
      <p role="status">{recordMessage(id, found, query)}</p>
      <a href={allHref} className="underline" style={{ color: 'var(--accent)' }}
        onClick={onClear}>Show all changes</a>
    </div>
  )
}
